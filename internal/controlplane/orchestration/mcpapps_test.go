package orchestration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newApp(chat Chat, html string) NewMCPApp {
	return NewMCPApp{
		ChatID: chat.ID, Bot: chat.Bot, Label: "docs", Tool: "chart", ResourceURI: "ui://docs/chart", HTML: html,
		ToolInput: json.RawMessage(`{}`), ToolResult: json.RawMessage(`{"content":[]}`),
	}
}

// Scenario (#1772, decision 19): an app is kept in its Bot's chat with a message that shows it, its page once by
// its hash; one larger than 6 MiB, of another Bot's chat, at an address that is not ui:// or with data that is not
// JSON is refused. Deleting the chat deletes its apps, and a page no app shows any more.
func TestAnAppIsKeptAsLongAsItsChat(t *testing.T) {
	t.Parallel()

	s, db, _ := newTestService(t)
	ctx := t.Context()

	chat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	first, err := s.KeepMCPApp(ctx, newApp(chat, "<p>chart</p>"))
	require.NoError(t, err)
	second, err := s.KeepMCPApp(ctx, newApp(chat, "<p>chart</p>"))
	require.NoError(t, err)
	assert.Equal(t, "chart", first.Title, "a tool without a title is shown by its name")
	assert.NotEqual(t, first.MessageSeq, second.MessageSeq)

	messages, err := s.ListChatMessages(ctx, chat.ID, 0, 10)
	require.NoError(t, err)

	var cards []MCPAppCard

	for _, m := range messages {
		if m.Kind == ChatMCPApp {
			require.NotNil(t, m.MCPApp)
			assert.Equal(t, ChatSystem, m.Role)
			cards = append(cards, *m.MCPApp)
		}
	}

	assert.Equal(t, []MCPAppCard{first.MCPAppCard, second.MCPAppCard}, cards)

	var pages int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM mcp_app_pages`).Scan(&pages))
	assert.Equal(t, 1, pages, "one page kept once")

	other := newApp(chat, "<p>x</p>")
	other.Bot = "another-bot"
	_, err = s.KeepMCPApp(ctx, other)
	require.ErrorIs(t, err, ErrForbidden)

	big := newApp(chat, strings.Repeat("a", MaxMCPAppBytes))
	_, err = s.KeepMCPApp(ctx, big)
	require.ErrorIs(t, err, ErrInvalid)

	web := newApp(chat, "<p>x</p>")
	web.ResourceURI = "https://docs.example.test/chart"
	_, err = s.KeepMCPApp(ctx, web)
	require.ErrorIs(t, err, ErrInvalid)

	broken := newApp(chat, "<p>x</p>")
	broken.ToolResult = json.RawMessage(`{`)
	_, err = s.KeepMCPApp(ctx, broken)
	require.ErrorIs(t, err, ErrInvalid)

	_, err = s.DeleteChat(ctx, chat.ID)
	require.NoError(t, err)

	_, err = s.GetMCPApp(ctx, first.ID)
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM mcp_app_pages`).Scan(&pages))
	assert.Zero(t, pages)
}

// Scenario (issue #1994): a chat caps its kept MCP Apps at MaxMCPAppsPerChat (32) and MaxMCPAppChatBytes (64 MiB),
// counting unique pages once by SHA-256 plus each app's tool input and result.
func TestAChatCapsItsKeptMCPApps(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)
	ctx := t.Context()

	countChat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	for range MaxMCPAppsPerChat {
		_, err := s.KeepMCPApp(ctx, newApp(countChat, "<p>chart</p>"))
		require.NoError(t, err)
	}

	_, err = s.KeepMCPApp(ctx, newApp(countChat, "<p>chart</p>"))
	require.ErrorIs(t, err, ErrInvalid, "33rd app in one chat is refused")

	byteChat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	// 16 distinct ~4 MiB pages fill ~64 MiB; reusing an existing page does not double-count its HTML,
	// whereas one more distinct 4 MiB page exceeds MaxMCPAppChatBytes.
	chunk := strings.Repeat("x", (4<<20)-64)
	for i := range 16 {
		html := strings.Repeat("a", i+1) + chunk
		_, err := s.KeepMCPApp(ctx, newApp(byteChat, html))
		require.NoError(t, err)
	}

	_, err = s.KeepMCPApp(ctx, newApp(byteChat, "a"+chunk))
	require.NoError(t, err, "deduplicated page HTML is not double-counted against the byte cap")

	_, err = s.KeepMCPApp(ctx, newApp(byteChat, strings.Repeat("b", 20)+chunk))
	require.ErrorIs(t, err, ErrInvalid, "exceeding MaxMCPAppChatBytes is refused")
}

// Scenario (#1772): the migration that keeps apps takes a chat message of kind mcp_app and keeps every message as it
// was; going back removes the apps and their messages and leaves the others, and the kind is refused again.
func TestTheMCPAppsMigrationGoesUpAndDown(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_mcp_apps.sql")
	db, p := databaseAt(t, version-1)
	exec := func(stmt string) error {
		_, err := db.ExecContext(ctx, stmt)

		return err
	}
	appMessage := `INSERT INTO chat_messages (chat_id, role, kind, text, created_at)
		VALUES ('cht_app', 'system', 'mcp_app', 'Weekly downloads', 3)`

	require.NoError(t, exec(`INSERT INTO chats (id, title, bot_id, created_at, updated_at)
		VALUES ('cht_app', '', 'coordinator', 1, 1)`))
	require.NoError(t, exec(`INSERT INTO chat_messages (chat_id, role, kind, text, created_at)
		VALUES ('cht_app', 'system', 'artifact', 'Sales', 2)`))
	require.ErrorContains(t, exec(appMessage), "CHECK constraint failed")

	_, err := p.UpTo(ctx, version)
	require.NoError(t, err)
	require.NoError(t, exec(appMessage))

	kinds := func() []string {
		rows, err := db.QueryContext(ctx, `SELECT kind FROM chat_messages WHERE chat_id = 'cht_app' ORDER BY seq`)
		require.NoError(t, err)

		defer func() { _ = rows.Close() }()

		var out []string

		for rows.Next() {
			var k string
			require.NoError(t, rows.Scan(&k))
			out = append(out, k)
		}

		require.NoError(t, rows.Err())

		return out
	}
	assert.Equal(t, []string{"artifact", "mcp_app"}, kinds())

	_, err = p.DownTo(ctx, version-1)
	require.NoError(t, err)
	assert.Equal(t, []string{"artifact"}, kinds())
	require.ErrorContains(t, exec(appMessage), "CHECK constraint failed")
	require.Error(t, exec(`SELECT 1 FROM mcp_apps`), "its tables are gone")
}
