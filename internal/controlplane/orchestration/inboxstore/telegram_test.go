package inboxstore_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// The made-up people of a Telegram group of the owner's account main (issue #1410): Mira asks, Tomas is his team.
const (
	miraTG  = "user:5550001"
	tomasTG = "user:5550002"
	groupTG = "channel:7770001"
)

// telegramAsk is an item kai found in that group, from Mira's message 42: open, asked_directly; or proposed.
func (w *world) telegramAsk(t *testing.T, state string) inboxstore.Todo {
	t.Helper()

	n := inboxstore.NewTodo{
		Title: "Send the venue list", State: state, Assignee: me,
		Source: inboxstore.Source{Kind: inboxstore.FromTelegram, ID: groupTG, Account: "main",
			Quote: "Can you send the venue list?", Ref: &inboxstore.Link{Kind: inboxstore.LinkTelegramMessage, Ref: "42"}},
	}
	if state == inboxstore.Open {
		n.WhyOpen = inboxstore.AskedDirectly
	}

	td, err := w.inbox.Create(t.Context(), bot(w.kai), n)
	require.NoError(t, err)

	return td
}

// telegramMessages is what the server keeps of the owner's Telegram account main: Mira asked in the group; later
// Tomas sends the list there, the owner answers there, and Tomas's message of another account and of WhatsApp.
func telegramMessages() sentMessages {
	later, earlier := t0.Add(time.Minute), t0.Add(-time.Minute)
	tg := inboxstore.FromTelegram + "/main/" + groupTG + "/"

	return sentMessages{
		tg + "42": {Chat: groupTG, At: earlier, Sender: miraTG},
		tg + "43": {Chat: groupTG, At: later, Sender: tomasTG},
		tg + "44": {Chat: groupTG, At: later, FromMe: true},
		tg + "40": {Chat: groupTG, At: earlier, Sender: tomasTG},
		inboxstore.FromTelegram + "/work/" + groupTG + "/43": {Chat: groupTG, At: later, Sender: tomasTG},
		inboxstore.FromWhatsApp + "/main/" + groupTG + "/43": {Chat: groupTG, At: later, Sender: tomasTG},
	}
}

func telegramLink(kind, account, chat, id string) []inboxstore.Link {
	return []inboxstore.Link{{Kind: kind, Ref: id, Account: account, Chat: chat}}
}

// Scenario: issue #1410. A Telegram chat is a source of an Inbox item as a WhatsApp one is: keyed by account and chat,
// with a telegram_message. The owner's own message there (telegram_sent) closes it as his; a person's later message
// there (telegram_message) as theirs, a proposal too (#1164). A message of another account, chat or service, the
// owner's own given as a person's, a person's given as his, or one from before the item is refused.
func TestATelegramItemClosesOnItsOwnMessages(t *testing.T) {
	t.Parallel()

	for _, state := range []string{inboxstore.Open, inboxstore.Proposed} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			w := newWorld(t)
			w.inbox.WithSent(telegramMessages())

			mine := func(evidence []inboxstore.Link) inboxstore.Closing {
				return inboxstore.Closing{DoneBy: me, How: inboxstore.ClosedByBot, Evidence: evidence}
			}
			byTomas := func(evidence []inboxstore.Link) inboxstore.Closing {
				return inboxstore.Closing{DoneBy: inboxstore.Assignee{Kind: inboxstore.Person, Name: "Tomas"},
					How: inboxstore.ClosedByBot, Reason: "Tomas sent the list", Evidence: evidence}
			}
			sent, message := inboxstore.LinkTelegramSent, inboxstore.LinkTelegramMessage

			item := w.telegramAsk(t, state)
			for name, cl := range map[string]inboxstore.Closing{
				"his message of another account":    mine(telegramLink(sent, "work", groupTG, "44")),
				"his message in another chat":       mine(telegramLink(sent, "main", miraTG, "44")),
				"a person's message as his":         mine(telegramLink(sent, "main", groupTG, "43")),
				"a whatsapp message":                mine(telegramLink(inboxstore.LinkWhatsAppSent, "main", groupTG, "44")),
				"a person's message of another one": byTomas(telegramLink(message, "work", groupTG, "43")),
				"his own message as a person's":     byTomas(telegramLink(message, "main", groupTG, "44")),
				"a person's message from before":    byTomas(telegramLink(message, "main", groupTG, "40")),
				"a person's whatsapp message":       byTomas(telegramLink(inboxstore.LinkWhatsAppMessage, "main", groupTG, "43")),
				"a message the server lacks":        byTomas(telegramLink(message, "main", groupTG, "99")),
			} {
				_, err := w.inbox.Done(ctx, by(bot(w.kai), item), cl)
				require.ErrorIs(t, err, storeerr.ErrInvalid, name)
			}

			w.unchanged(t, item)

			done, err := w.inbox.Done(ctx, by(bot(w.kai), item), mine(telegramLink(sent, "main", groupTG, "44")))
			require.NoError(t, err)
			assert.Equal(t, inboxstore.Done, done.State)
			assert.Equal(t, &me, done.DoneBy)

			theirs := w.telegramAsk(t, state)
			done, err = w.inbox.Done(ctx, by(bot(w.kai), theirs), byTomas(telegramLink(message, "main", groupTG, "43")))
			require.NoError(t, err)
			assert.Equal(t, inboxstore.Done, done.State)
			assert.Equal(t, &inboxstore.Assignee{Kind: inboxstore.Person, Name: "Tomas"}, done.DoneBy)
		})
	}
}

// Scenario: issue #1410. A Telegram chat teaches its department as any chat of the owner's accounts does (#1206).
func TestATelegramChatTeachesItsDepartment(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)
	events := w.project(t, "Events")

	item := w.askIn(t, inboxstore.FromTelegram, "main", groupTG, "")
	_, err := w.inbox.Edit(ctx, by(owner, item), inboxstore.Edit{Project: &events.ID})
	require.NoError(t, err)

	assert.Equal(t, events.ID, w.askIn(t, inboxstore.FromTelegram, "main", groupTG, "").Project,
		"the next item of the chat takes its department")
	assert.Empty(t, w.askIn(t, inboxstore.FromWhatsApp, "main", groupTG, "").Project, "another service")
}
