package agentapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario (issue #1412): the owner connects his Lark app "work", switching it on while connecting, and signs in to
// Lark as himself as "me", making no choice: his own account starts on for chats. That widens only what a Bot with no
// limit on its Connections does on his turn: a Bot whose list leaves "me" out still never gets it, nor does a worker
// given it, the coordinator's token or a plain Routine's script.
func TestTheOwnersNewOwnAccountStartsOnOnlyForHisTurn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	on := true

	//nolint:gosec // G101: the names of vault secrets, not credentials
	_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "lark", Label: "work", Account: "Hypomnema", Secret: "conn-lark-work", AppID: "cli_work",
	}, &on)
	require.NoError(t, err)

	me, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "lark", Label: "me", Account: "Sam Carter", Secret: "conn-lark-me", AppID: "cli_work",
		AppLabel: "work",
	}, nil)
	require.NoError(t, err)
	assert.True(t, me.Chats, "the owner's own account starts on")

	labels := func(key string) []string {
		t.Helper()

		status, body := w.call(http.MethodGet, agenttool.PathConnections+"?integration=lark", key, nil)
		require.Equal(t, http.StatusOK, status)

		var out agenttool.ConnectionList
		require.NoError(t, json.Unmarshal(body, &out))

		names := []string{}
		for _, c := range out.Data {
			names = append(names, c.Label)
		}

		return names
	}

	_, coordinator, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	assert.Equal(t, []string{"work"}, labels(coordinator))

	worker, err := w.svc.AddAgentSession(ctx, "dsp_1", []string{"lark:work", "lark:me"})
	require.NoError(t, err)
	assert.Equal(t, []string{"work"}, labels(worker), "a worker never gets the owner's own account")

	ask := func(bot string) string {
		t.Helper()

		chat, err := w.svc.CreateChat(ctx, bot, "")
		require.NoError(t, err)
		key, err := w.svc.AddBotToken(ctx, "pi", chat.ID, bot)
		require.NoError(t, err)
		_, err = w.svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "what is new in the team group?")
		require.NoError(t, err)
		givenToPi(ctx, t, w.svc, chat.ID)

		return key
	}

	assert.ElementsMatch(t, []string{"work", "me"}, labels(ask(orchestration.DefaultBotID)),
		"the main Bot, with no limit, gets it on the owner's turn without a switch")

	limited, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "report", Connections: orchestration.AllowList{Limited: true, Names: []string{"lark:work"}},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"work"}, labels(ask(limited.ID)), "a limited Bot needs it on its own list")

	routine, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "sync", Kind: routinestore.RoutineScript, Script: "sync.sh",
		ScriptText: "#!/bin/sh\n", EveryMinutes: 60,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)
	_, err = w.svc.RunRoutineNow(ctx, routine.ID)
	require.NoError(t, err)
	script, err := w.svc.AddRoutineToken(ctx, "pi", routine.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"work"}, labels(script), "a plain Routine never gets the owner's own account")
}
