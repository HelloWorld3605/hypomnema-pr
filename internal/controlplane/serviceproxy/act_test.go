package serviceproxy_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// Scenario (issue #645): a Bot asks to send a WhatsApp message as the owner. It is not a request to a service, but
// it is decided as one: it waits for his approval and is told so; once he approves it, the same act asked again
// runs once, and sending it again asks again; and when he sets the action to never it is refused without asking.
func TestSendingAsTheOwnerWaitsForHisApproval(t *testing.T) {
	t.Parallel()

	w := newWorld(t, 50*time.Millisecond)
	ctx := t.Context()

	_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "whatsapp", Label: "me", Account: "+999 66 1 0001", Secret: "conn-whatsapp-me",
	}, nil)
	require.NoError(t, err)

	send := func(text string) error {
		return w.proxy.Judge(ctx, serviceproxy.Act{
			Caller:      serviceproxy.Caller{Name: "bot b1 in chat " + w.chat, Coordinator: true, ChatID: w.chat},
			Integration: serviceproxy.WhatsAppID, Label: "me", ChatID: w.chat, Action: "whatsapp.send",
			Subject: "PMO", Fields: []orchestration.Field{{Label: "Text", Value: text}}, Hash: "h-" + text,
		})
	}
	refused := func(err error) string {
		t.Helper()

		var r *serviceproxy.RefusedError
		require.ErrorAs(t, err, &r)

		return r.Message
	}

	assert.Contains(t, refused(send("Gửi báo giá nhé")), "Waiting for the owner's approval")

	asked := w.pending()
	assert.Equal(t, "Send a message as you: PMO", asked.Title)
	assert.Equal(t, "whatsapp.send", asked.Action)
	assert.Equal(t, []orchestration.Field{{Label: "Text", Value: "Gửi báo giá nhé"}}, asked.Payload)

	_, err = w.proxy.Decide(ctx, asked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	require.NoError(t, send("Gửi báo giá nhé"), "the approved message is sent")
	assert.Contains(t, refused(send("Gửi báo giá nhé")), "Waiting", "an approval sends once: the same again asks again")

	require.NoError(t, w.svc.SetActionPolicy(ctx, "whatsapp", "me", "whatsapp.send", orchestration.PolicyNever))
	assert.Contains(t, refused(send("Third")), "never")
	assert.Len(t, w.approvals(orchestration.ApprovalPending), 1, "never asks nobody: only the second send waits")
}

// Scenario (issue #1184): sending a Telegram message as the owner is decided as a WhatsApp one is: it waits for his
// approval, named as a send in his name.
func TestSendingInTheOwnersTelegramWaitsForHisApproval(t *testing.T) {
	t.Parallel()

	w := newWorld(t, 50*time.Millisecond)
	ctx := t.Context()

	_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "telegram", Label: "me", Account: "+999 66 1 2345", Secret: "conn-telegram-me",
	}, nil)
	require.NoError(t, err)

	err = w.proxy.Judge(ctx, serviceproxy.Act{
		Caller:      serviceproxy.Caller{Name: "bot b1 in chat " + w.chat, Coordinator: true, ChatID: w.chat},
		Integration: serviceproxy.TelegramID, Label: "me", ChatID: w.chat, Action: "telegram.send",
		Subject: "Minh Anh", Fields: []orchestration.Field{{Label: "Text", Value: "Dạ vâng ạ"}}, Hash: "h-1",
	})

	var refused *serviceproxy.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Message, "Waiting for the owner's approval")

	asked := w.pending()
	assert.Equal(t, "Send a message as you: Minh Anh", asked.Title)
	assert.Equal(t, "telegram.send", asked.Action)
}

// Review of #1333 (issue #1184): telegram.send is decided exactly as whatsapp.send. Each send waits for the owner,
// unless he answered one with "Approve for this chat" (ScopeSession): then the chat's next sends, another text
// included, run without asking again, for both services alike. Telegram is never stricter or looser than WhatsApp.
func TestTelegramSendsAreApprovedAsWhatsAppSendsAre(t *testing.T) {
	t.Parallel()

	for _, integration := range []string{serviceproxy.WhatsAppID, serviceproxy.TelegramID} {
		t.Run(integration, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, 50*time.Millisecond)
			ctx := t.Context()

			_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
				Integration: integration, Label: "me", Account: "+999 66 1 0001", Secret: "conn-" + integration + "-me",
			}, nil)
			require.NoError(t, err)

			send := func(text string) error {
				return w.proxy.Judge(ctx, serviceproxy.Act{
					Caller:      serviceproxy.Caller{Name: "bot b1 in chat " + w.chat, Coordinator: true, ChatID: w.chat},
					Integration: integration, Label: "me", ChatID: w.chat, Action: integration + ".send",
					Subject: "PMO", Fields: []orchestration.Field{{Label: "Text", Value: text}}, Hash: "h-" + text,
				})
			}

			var refused *serviceproxy.RefusedError
			require.ErrorAs(t, send("first"), &refused)
			assert.Contains(t, refused.Message, "Waiting for the owner's approval", "the first send waits")

			_, err = w.proxy.Decide(ctx, w.pending().ID, true, orchestration.ScopeSession)
			require.NoError(t, err)

			require.NoError(t, send("first"))
			require.NoError(t, send("another text"), "approved for this chat: the chat's next send runs")
			assert.Empty(t, w.approvals(orchestration.ApprovalPending), "nothing more was asked")
		})
	}
}

// Scenario (issue #1890): a send the owner approved standing, a Routine's delivery to the destination he set, runs
// without asking where the action asks; where he set it to never it is still refused, and nothing waits for him.
func TestAPreapprovedSendSkipsAskingButNotNever(t *testing.T) {
	t.Parallel()

	w := newWorld(t, 50*time.Millisecond)
	ctx := t.Context()

	_, err := w.svc.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: "whatsapp", Label: "main", Account: "+999 66 1 0001", Secret: "conn-whatsapp-main",
	}, nil)
	require.NoError(t, err)

	send := func() error {
		return w.proxy.Judge(ctx, serviceproxy.Act{
			Caller:      serviceproxy.Caller{Name: "routine rtn_1 of bot b1", Bot: "b1"},
			Integration: serviceproxy.WhatsAppID, Label: "main", Action: "whatsapp.send", Subject: "120363000000000001@g.us",
			Fields: []orchestration.Field{{Label: "Text", Value: "12 đơn"}}, Hash: "h-stats", Preapproved: true,
		})
	}

	require.NoError(t, send(), "whatsapp.send asks by default; the owner's standing approval answers it")
	assert.Empty(t, w.approvals(orchestration.ApprovalPending))

	require.NoError(t, w.svc.SetActionPolicy(ctx, "whatsapp", "main", "whatsapp.send", orchestration.PolicyNever))

	var refused *serviceproxy.RefusedError
	require.ErrorAs(t, send(), &refused)
	assert.Contains(t, refused.Message, `the owner set "Send a message as you" to never for whatsapp:main`)
	assert.Empty(t, w.approvals(orchestration.ApprovalPending))
}
