package inbox

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// Scenario: issue #1410. The owner's Send of a Telegram item's draft goes through the Connection the item names to
// its chat, as a reply to the item's message when the server keeps it and without one when it does not, and the
// message sent is the evidence, a telegram_sent. A name after "@" stays text: this step tags nobody (#1184 left
// mentions out), and so no member is read.
func TestATelegramItemIsAnsweredInItsOwnChat(t *testing.T) {
	t.Parallel()

	var (
		sent      []messaging.Outgoing
		sentLabel string
	)

	s := Sender{
		send: func(_ context.Context, integration, label string, out messaging.Outgoing) (messaging.Message, error) {
			require.Equal(t, "telegram", integration)
			sentLabel = label
			sent = append(sent, out)

			return messaging.Message{ID: "45", Chat: out.Chat, FromMe: true}, nil
		},
		messages: func(_ context.Context, integration, label string, q messaging.Query) ([]messaging.Message, error) {
			require.Equal(t, "telegram", integration)
			require.Equal(t, "main", label)
			require.NotEmpty(t, q.ID, "only the item's message is read, never the chat's senders")

			if q.ID != "42" {
				return []messaging.Message{}, nil
			}

			return []messaging.Message{{ID: "42", Chat: q.Chat, Sender: "user:5550001"}}, nil
		},
		members: func(context.Context, string, string, string) (messaging.Members, error) {
			t.Fatal("no member is read for a Telegram reply")

			return messaging.Members{}, nil
		},
	}

	item := func(ref string) inboxstore.Todo {
		return inboxstore.Todo{Source: inboxstore.Source{Kind: inboxstore.FromTelegram, ID: "channel:7770001",
			Account: "main", Ref: &inboxstore.Link{Kind: inboxstore.LinkTelegramMessage, Ref: ref}}}
	}

	got, err := s.SendAsOwner(t.Context(), item("42"), "@Mira here is the venue list")
	require.NoError(t, err)
	assert.Equal(t, "main", sentLabel)
	assert.Equal(t, inboxstore.Link{Kind: inboxstore.LinkTelegramSent, Ref: "45", Account: "main",
		Chat: "channel:7770001", Label: "Sent from the Inbox"}, got)

	_, err = s.SendAsOwner(t.Context(), item("41"), "Here it is")
	require.NoError(t, err)

	assert.Equal(t, []messaging.Outgoing{
		{Chat: "channel:7770001", Text: "@Mira here is the venue list", ReplyTo: "42"},
		{Chat: "channel:7770001", Text: "Here it is"},
	}, sent, "a reply to the kept message, none to one the server lacks; no tag")
}

// Scenario: issue #1410. A Telegram message given as evidence is read from what the server keeps of that account, as
// a WhatsApp one is: the owner's own, or a person's with its sender. One that is not kept is not found; who is in a
// chat is not read, since Telegram's account lists no members.
func TestATelegramMessageIsReadFromWhatTheServerKeeps(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)
	sent := Sent{
		messages: func(_ context.Context, integration, label string, q messaging.Query) ([]messaging.Message, error) {
			if integration != "telegram" || label != "main" || q.Chat != "user:5550001" {
				return []messaging.Message{}, nil
			}

			switch q.ID {
			case "7":
				return []messaging.Message{{ID: "7", Chat: q.Chat, At: at, FromMe: true, Sender: "user:5550009"}}, nil
			case "8":
				return []messaging.Message{{ID: "8", Chat: q.Chat, At: at, Sender: "user:5550001"}}, nil
			}

			return []messaging.Message{}, nil
		},
		members: func(context.Context, string, string, string) (messaging.Members, error) {
			t.Fatal("Telegram lists no members")

			return messaging.Members{}, nil
		},
	}
	ctx := t.Context()

	got, err := sent.SentMessage(ctx, inboxstore.FromTelegram, "main", "user:5550001", "7")
	require.NoError(t, err)
	assert.Equal(t, inboxstore.SentMessage{Chat: "user:5550001", At: at, FromMe: true}, got)

	got, err = sent.SentMessage(ctx, inboxstore.FromTelegram, "main", "user:5550001", "8")
	require.NoError(t, err)
	assert.Equal(t, inboxstore.SentMessage{Chat: "user:5550001", At: at, Sender: "user:5550001"}, got)

	_, err = sent.SentMessage(ctx, inboxstore.FromTelegram, "work", "user:5550001", "8")
	require.ErrorIs(t, err, storeerr.ErrNotFound, "another account")

	asker, err := sent.Asker(ctx, inboxstore.FromTelegram, "main", "user:5550001", "8")
	require.NoError(t, err)
	assert.Equal(t, []string{"user:5550001"}, asker, "the sender of a person's message asked")

	_, err = sent.Members(ctx, inboxstore.FromTelegram, "main", "channel:7770001")
	require.ErrorIs(t, err, storeerr.ErrInvalid)
}
