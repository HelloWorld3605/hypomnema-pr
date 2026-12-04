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
