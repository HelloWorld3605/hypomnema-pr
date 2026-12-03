package clientapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Issue #1563: the credential that authenticated the request sets via.
// The credential still grants the same owner's turn as an unmarked message.
func TestChatViaFollowsTheCredentialThatAuthenticated(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: w.dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	const name, password = "owner", "a temporary test password"
	_, err = w.svc.Users().AddUser(ctx, name, password)
	require.NoError(t, err)
	session, err := w.svc.Users().SignIn(ctx, name, password)
	require.NoError(t, err)
	api, _ := w.token("cli", bearertoken.Owner)
	web := w.client("")

	for _, tc := range []struct {
		name   string
		client *openapi.ClientWithResponses
		cookie string
		via    string
	}{
		{"cookie", web, session.Secret, "web"},
		{"token", api, "", "api"},
		{"invalid cookie with token", api, "invalid", "api"},
		{"valid cookie with token", api, session.Secret, "web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			chat, err := w.svc.CreateChat(ctx, "", "")
			require.NoError(t, err)

			_, err = w.svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "unknown source")
			require.NoError(t, err)
			before := ownerTurnGiven(t, w.svc, chat.ID)
			require.True(t, before)

			editor := func(_ context.Context, req *http.Request) error {
				if tc.cookie != "" {
					req.Header.Set("Cookie", sessionCookie+"="+tc.cookie)
				}

				return nil
			}
			resp, err := tc.client.SendChatMessageWithResponse(ctx, chat.ID, openapi.NewChatMessage{Text: tc.name}, editor)
			require.NoError(t, err)
			require.Equal(t, http.StatusCreated, resp.StatusCode(), string(resp.Body))
			assert.NotContains(t, string(resp.Body), `"via"`)

			assert.Equal(t, before, ownerTurnGiven(t, w.svc, chat.ID))

			var via string
			require.NoError(t, db.QueryRowContext(ctx,
				"SELECT via FROM chat_messages WHERE chat_id = ? AND seq = ?", chat.ID, resp.JSON201.Seq).Scan(&via))
			assert.Equal(t, tc.via, via)
		})
	}
}

func TestChatViaCannotBeSentInTheRequestBody(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	api, _ := w.token("cli", bearertoken.Owner)
	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	resp, err := api.SendChatMessageWithBodyWithResponse(ctx, chat.ID, "application/json",
		strings.NewReader(`{"text":"hello","via":"web"}`))
	require.NoError(t, err)
	assert.Equal(t, openapi.ValidationFailed, errorCode(t, resp.Body, resp.StatusCode(), http.StatusBadRequest))

	msgs, err := w.svc.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	assert.Empty(t, msgs)
}

// Both a steer and the supervisor's drain keep the source after a fresh service opens the database.
func TestChatViaSurvivesBothQueueMovesAfterReopening(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	api, _ := w.token("cli", bearertoken.Owner)
	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	w.pi.working.Store(chat.ID)

	for _, body := range []string{"steer", "drain"} {
		resp, err := api.SendChatMessageWithResponse(ctx, chat.ID, openapi.NewChatMessage{Text: body})
		require.NoError(t, err)
		require.Equal(t, http.StatusAccepted, resp.StatusCode(), string(resp.Body))
		assert.NotContains(t, string(resp.Body), `"via"`)
	}

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: w.dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	reopened := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	queue, err := reopened.ChatQueue(ctx, chat.ID)
	require.NoError(t, err)
	require.Len(t, queue, 2)
	for _, q := range queue {
		var via string
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT via FROM chat_queue WHERE chat_id = ? AND id = ?", chat.ID, q.ID).Scan(&via))
		assert.Equal(t, "api", via)
	}

	_, err = reopened.SendQueuedNow(ctx, chat.ID, queue[0].ID)
	require.NoError(t, err)
	n, err := reopened.TakeChatQueue(ctx, chat.ID)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	msgs, err := reopened.ListChatMessages(ctx, chat.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	assert.Equal(t, "steer", msgs[0].Text)
	assert.Equal(t, "drain", msgs[1].Text)
	for _, m := range msgs {
		var via string
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT via FROM chat_messages WHERE chat_id = ? AND seq = ?", chat.ID, m.Seq).Scan(&via))
		assert.Equal(t, "api", via, m.Text)
	}
}

// ownerTurnGiven is whether the chat's turn is the owner's once pi was given what waits in it, as the coordinator
// records once pi read the prompt (MarkDeliveredSeqs): his message makes the turn his only once pi was given it
// (LastTurnInput).
func ownerTurnGiven(t *testing.T, svc *orchestration.Service, chatID string) bool {
	t.Helper()

	waiting, err := svc.Undelivered(t.Context(), chatID)
	require.NoError(t, err)

	if len(waiting) > 0 {
		require.NoError(t, svc.MarkDelivered(t.Context(), chatID, waiting[len(waiting)-1].Seq))
	}

	mine, err := svc.OwnerTurn(t.Context(), chatID)
	require.NoError(t, err)

	return mine
}
