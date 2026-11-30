package clientcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
)

// Scenario: issue #1410. An item the secretary read in the owner's Telegram is listed by its source and shown with
// it, its chat and the words it came from, as a WhatsApp item is.
func TestATelegramItemIsListedAndShownFromTheCLI(t *testing.T) {
	t.Parallel()

	w, _ := inboxCLI(t)
	ctx := t.Context()

	_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "telegram", Label: "main", Secret: "conn-telegram-main",
	}, nil)
	require.NoError(t, err)

	td, err := w.svc.Inbox().Create(ctx, inboxstore.Actor{Kind: inboxstore.Bot, ID: orchestration.DefaultBotID},
		inboxstore.NewTodo{Title: "Send Mira the venue list", State: inboxstore.Proposed,
			Assignee: inboxstore.Assignee{Kind: inboxstore.Me},
			Source: inboxstore.Source{Kind: inboxstore.FromTelegram, ID: "user:5550001", Account: "main",
				Quote: "Can you send me the venue list?",
				Ref:   &inboxstore.Link{Kind: inboxstore.LinkTelegramMessage, Ref: "42"}}})
	require.NoError(t, err)

	out, err := w.cmd(t, "inbox", "list", "--source", "telegram")
	require.NoError(t, err)
	assert.Contains(t, out, "Send Mira the venue list")
	assert.NotContains(t, out, "Send Linh the contract", "only the Telegram item")

	out, err = w.cmd(t, "inbox", "show", td.ID)
	require.NoError(t, err)
	assert.Contains(t, out, "From: telegram user:5550001")
	assert.Contains(t, out, `"Can you send me the venue list?"`)
}
