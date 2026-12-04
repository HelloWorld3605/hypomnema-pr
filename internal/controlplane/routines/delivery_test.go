package routines_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// A script Routine's output delivered to a WhatsApp chat on its own (issue #1890): the runner, the real store and the
// real service proxy, with WhatsApp stood in for. Nothing is sent to any real chat.

const group = "120363000000000001@g.us"

// whatsapp stands in for the owner's WhatsApp: it records what was sent, or fails as the test queued.
type whatsapp struct {
	mu            sync.Mutex
	sent          []string
	next          []error
	beforeReceipt func()
}

func (f *whatsapp) send(_ context.Context, integration, label string, out messaging.Outgoing,
) (messaging.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if len(f.next) > 0 {
		err := f.next[0]
		f.next = f.next[1:]

		if err != nil {
			return messaging.Message{}, err
		}
	}

	f.sent = append(f.sent, integration+":"+label+":"+out.Chat+"|"+out.Text)

	if f.beforeReceipt != nil {
		f.beforeReceipt()
	}

	return messaging.Message{ID: fmt.Sprintf("wamid.%d", len(f.sent))}, nil
}

func (f *whatsapp) fails(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.next = append(f.next, err)
}

func (f *whatsapp) messages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.sent...)
}

// delivering is a world whose runner delivers through the owner's WhatsApp Connection whatsapp:main, each send
// judged by the service proxy.
func delivering(t *testing.T) (*world, *whatsapp) {
	t.Helper()

	w := newWorld(t)

	_, err := w.svc.SaveServiceConnection(t.Context(), orchestration.Connection{
		Integration: "whatsapp", Label: "main", Account: "+84 900 000 001", Secret: "conn-whatsapp-main",
	}, nil)
	require.NoError(t, err)

	// A send that asked would wait this long and be refused: no test waits for an approval card.
	proxy, err := serviceproxy.New(serviceproxy.Config{
		Store: w.svc, Logger: slog.New(slog.DiscardHandler), Hold: 50 * time.Millisecond, RunHold: 50 * time.Millisecond,
	})
	require.NoError(t, err)

	wa := &whatsapp{}
	w.runner = routines.New(w.svc, w.svc.Routines(), routines.Config{
		Command: []string{"hypomnema-routine"}, Coordinator: w.pi, Owner: w.lark, Now: w.clock.Now, Exec: w.script.exec,
		Deliver: routines.Messaging{Judge: proxy, Send: wa.send, Bots: w.svc},
	})

	return w, wa
}

func to(s string) *routinestore.Destination {
	d, err := routinestore.ParseDestination(s)
	if err != nil {
		panic(err)
	}

	return &d
}

// stats is a daily script Routine whose output the owner has delivered to the group.
func (w *world) stats(chatID string, deliver *routinestore.Destination) routinestore.Routine {
	w.t.Helper()

	r, err := w.svc.Routines().PutRoutine(w.t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "daily-stats", Kind: routinestore.RoutineScript, Script: "stats.sh",
		ScriptText: "#!/bin/sh\necho 'Hôm qua: 12 đơn'\n", Cron: "0 8 * * *", Timezone: "Asia/Ho_Chi_Minh",
		ChatID: chatID, Announce: true, Deliver: deliver,
	}, owner)
	require.NoError(w.t, err)

	return r
}

func (w *world) run(routineID string, n int) routinestore.RoutineRun {
	w.t.Helper()

	_, err := w.runner.RunNow(w.t.Context(), routineID)
	require.NoError(w.t, err)

	return w.ended(routineID, n, routinestore.RunSucceeded)
}

func (w *world) approvals() []orchestration.Approval {
	w.t.Helper()

	all, err := w.svc.ListApprovals(w.t.Context(), orchestration.ApprovalFilter{})
	require.NoError(w.t, err)

	return all
}

// Scenario: the owner has a script Routine deliver what it prints to a WhatsApp group. Each run's output is sent
// there by itself, through the service proxy, with no approval card: the destination he set is his approval. It is
// not told in the chat the Routine was made in too. An output with nothing in it sends nothing and is recorded so.
func TestAScriptRoutinesOutputIsDeliveredWithoutAsking(t *testing.T) {
	t.Parallel()

	w, wa := delivering(t)
	chat := w.chat()
	stats := w.stats(chat, to("whatsapp:main:"+group))
	assert.Equal(t, "whatsapp:main:"+group, stats.Deliver.String())
	assert.True(t, stats.DeliverApproved)

	w.script.then(exits("Hôm qua: 12 đơn\n", 0))
	run := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryDelivered, run.Delivery)
	assert.Equal(t, "whatsapp:main:"+group, run.DeliveryTo)
	assert.Empty(t, run.DeliveryError)
	assert.Equal(t, []string{"whatsapp:main:" + group + "|Hôm qua: 12 đơn"}, wa.messages(), "the trimmed output")
	assert.Empty(t, w.approvals(), "no approval card: the owner's destination is his approval")

	w.script.then(exits(" \n", 0))
	empty := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryEmpty, empty.Delivery, "an empty output sends nothing")
	assert.Len(t, wa.messages(), 1)

	// A send that fails is told in the chat: the one line there shows that what was delivered was told nowhere else.
	wa.fails(errors.New("whatsapp: the session is not connected now; try again later"))
	w.run(stats.ID, 3)
	told := w.said(chat, 1)
	assert.Contains(t, told[0], "was not delivered to whatsapp:main:"+group)
	assert.Equal(t, 1, w.routine(stats.ID).Failures, "the failed delivery is the only failure")
}

// Scenario: a Routine whose model writes the words is never delivered outside, nor is one whose check wakes a model:
// a destination on one is refused, and a script Routine that has one becomes a prompt only once it is none.
func TestAModelsRoutineIsNeverDelivered(t *testing.T) {
	t.Parallel()

	w, _ := delivering(t)
	chat := w.chat()

	_, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "brief", Kind: routinestore.RoutinePrompt, Prompt: "Write the numbers.",
		EveryMinutes: 1440, ChatID: chat, Announce: true, Deliver: to("whatsapp:main:" + group),
	}, owner)
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.Contains(t, err.Error(), "only a script routine's output is delivered")

	stats := w.stats(chat, to("whatsapp:main:"+group))
	_, err = w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: stats.Name, Kind: routinestore.RoutinePrompt, Prompt: "Write the numbers.",
		Script: "stats.sh", ScriptText: "#!/bin/sh\necho go\n", EveryMinutes: 1440, ChatID: chat, Announce: true,
	}, routinestore.RoutineAuthor{Bot: true})
	require.ErrorIs(t, err, orchestration.ErrInvalid, "a Bot cannot make it a model's while it delivers")
}

// Scenario: only the owner sets or changes where a Routine delivers. A Bot's change of its Routine that names a
// destination is refused, and one that does not keeps the owner's.
func TestOnlyTheOwnerSetsWhereARoutineDelivers(t *testing.T) {
	t.Parallel()

	w, _ := delivering(t)
	chat := w.chat()
	byBot := routinestore.RoutineAuthor{Bot: true}
	spec := routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "daily-stats", Kind: routinestore.RoutineScript, Script: "stats.sh",
		ScriptText: "#!/bin/sh\necho 1\n", EveryMinutes: 1440, ChatID: chat, Announce: true,
		Deliver: to("whatsapp:main:" + group),
	}

	_, err := w.svc.Routines().PutRoutine(t.Context(), spec, byBot)
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.Contains(t, err.Error(), "only the owner sets where a routine delivers")

	made, err := w.svc.Routines().PutRoutine(t.Context(), spec, owner)
	require.NoError(t, err)

	spec.Deliver = to("whatsapp:main:120363000000000999@g.us")
	_, err = w.svc.Routines().PutRoutine(t.Context(), spec, byBot)
	require.ErrorIs(t, err, orchestration.ErrInvalid, "nor change it")

	spec.Deliver, spec.Summary = nil, "the numbers for Laura"
	changed, err := w.svc.Routines().PutRoutine(t.Context(), spec, byBot)
	require.NoError(t, err)
	assert.Equal(t, made.Deliver, changed.Deliver, "a Bot's change keeps the owner's destination")
	assert.True(t, changed.DeliverApproved, "and his approval, since what runs did not change")
}

// Scenario: the owner's approval is of the Routine as he set it. A Bot changes its script: the next run is not
// delivered and says why, and nothing is sent, until the owner sets the destination again. A change of the
// destination is his alone and approves the new one; --deliver none stops delivering and the output is told in the
// Routine's chat again, as before.
func TestAChangedRoutineDeliversNothingUntilTheOwnerSetsItAgain(t *testing.T) {
	t.Parallel()

	w, wa := delivering(t)
	chat := w.chat()
	stats := w.stats(chat, to("whatsapp:main:"+group))

	changed, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: stats.Name, Kind: routinestore.RoutineScript, Script: "stats.sh",
		ScriptText: "#!/bin/sh\necho 'Hôm qua: 13 đơn'\n", Cron: "0 8 * * *", Timezone: "Asia/Ho_Chi_Minh",
		ChatID: chat, Announce: true,
	}, routinestore.RoutineAuthor{Bot: true})
	require.NoError(t, err)
	assert.Equal(t, stats.Deliver, changed.Deliver, "the destination stays")
	assert.False(t, changed.DeliverApproved, "its approval does not carry over")

	stale := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, stale.Delivery)
	assert.Contains(t, stale.DeliveryError, "the routine changed since the owner set where it delivers")
	assert.Empty(t, wa.messages(), "nothing was sent")
	assert.Contains(t, w.said(chat, 1)[0], "was not delivered")

	// He changes the destination: setting it is his approval of the Routine as it is now.
	again, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: stats.Name, Kind: routinestore.RoutineScript, Script: "stats.sh",
		ScriptText: changed.ScriptText, Cron: "0 8 * * *", Timezone: "Asia/Ho_Chi_Minh", ChatID: chat, Announce: true,
		Deliver: to("whatsapp:main:120363000000000002@g.us"),
	}, owner)
	require.NoError(t, err)
	assert.True(t, again.DeliverApproved)

	w.script.then(exits("Hôm qua: 13 đơn\n", 0))
	delivered := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryDelivered, delivered.Delivery)
	assert.Equal(t, []string{"whatsapp:main:120363000000000002@g.us|Hôm qua: 13 đơn"}, wa.messages(),
		"to the new chat, never the old")

	none, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: stats.Name, Kind: routinestore.RoutineScript, Script: "stats.sh",
		ScriptText: changed.ScriptText, Cron: "0 8 * * *", Timezone: "Asia/Ho_Chi_Minh", ChatID: chat, Announce: true,
		Deliver: to(routinestore.DeliverNone),
	}, owner)
	require.NoError(t, err)
	assert.True(t, none.Deliver.None())

	w.script.then(exits("Hôm qua: 14 đơn\n", 0))
	plain := w.run(stats.ID, 3)
	assert.Empty(t, plain.Delivery, "a Routine that delivers nowhere records no delivery")
	assert.Len(t, wa.messages(), 1)
	assert.Contains(t, w.said(chat, 2)[1], "Hôm qua: 14 đơn", "its output is told in its chat, as before")
}

// Scenario: the owner set WhatsApp's "Send a message as you" to never. The Routine's send is refused by the service
// proxy, nothing is sent, and the run records why.
func TestTheOwnersNeverStopsADelivery(t *testing.T) {
	t.Parallel()

	w, wa := delivering(t)
	chat := w.chat()
	stats := w.stats(chat, to("whatsapp:main:"+group))
	require.NoError(t, w.svc.SetActionPolicy(t.Context(), "whatsapp", "main", "whatsapp.send",
		orchestration.PolicyNever))

	run := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Delivery)
	assert.Contains(t, run.DeliveryError, "to never for whatsapp:main")
	assert.Empty(t, wa.messages())
	assert.Empty(t, w.approvals())
}

// Scenario: each delivery is recorded. A send that fails is not delivered, with its error, and counts as a failure;
// one whose answer was lost is unknown, neither a failure nor a recovery, and the owner is told to look before
// sending again; repeated failures pause the Routine as failed runs do, and he is told.
func TestDeliveriesAreRecordedAndRepeatedFailuresPauseTheRoutine(t *testing.T) {
	t.Parallel()

	w, wa := delivering(t)
	chat := w.chat()
	stats := w.stats(chat, to("whatsapp:main:"+group))

	wa.fails(errors.New("whatsapp: the session is not connected now; try again later"))
	failed := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, failed.Delivery)
	assert.Equal(t, "whatsapp: the session is not connected now; try again later", failed.DeliveryError)
	assert.Equal(t, 1, w.routine(stats.ID).Failures)
	told := w.said(chat, 1)
	assert.Contains(t, told[0], `Routine "daily-stats" ran (`+failed.ID+"), but what it printed was not delivered")
	assert.Contains(t, told[0], "the session is not connected")

	wa.fails(fmt.Errorf("whatsapp: sending: %w: timed out waiting for message send response", messaging.ErrMaybeSent))
	unknown := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryUnknown, unknown.Delivery)
	assert.Contains(t, unknown.DeliveryError, "timed out")
	assert.Equal(t, 1, w.routine(stats.ID).Failures, "unknown is neither a failure nor a recovery")
	assert.Contains(t, w.said(chat, 2)[1], "Look in that chat before sending it again")

	for i := 3; i <= routinestore.RoutinePauseAfter+1; i++ {
		wa.fails(errors.New("whatsapp: the session is not connected now; try again later"))
		w.run(stats.ID, i)
	}

	require.Eventually(t, func() bool {
		heard := w.lark.heard()

		return len(heard) > 0 && strings.Contains(heard[len(heard)-1], "|A routine was paused|")
	}, eventual, every)

	paused := w.routine(stats.ID)
	assert.Equal(t, routinestore.RoutinePaused, paused.State)
	assert.Contains(t, paused.PausedReason, "paused after 10 failed runs in a row; the last: whatsapp: the session")
	assert.Empty(t, wa.messages())
}

func TestRestartLeavesAnUnconfirmedDeliveryUnknownWithoutCatchUp(t *testing.T) {
	t.Parallel()

	w, wa := delivering(t)
	chat := w.chat()
	stats := w.stats(chat, to("whatsapp:main:"+group))
	accepted, receipt := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(receipt) })
	t.Cleanup(release)
	wa.beforeReceipt = func() {
		close(accepted)
		<-receipt
	}

	w.script.then(exits("Hôm qua: 12 đơn\n", 0))
	started, err := w.runner.RunNow(t.Context(), stats.ID)
	require.NoError(t, err)
	select {
	case <-accepted:
	case <-time.After(eventual):
		t.Fatal("the fake WhatsApp sender did not accept the output")
	}

	// On restart the sender is gone and the receipt was never recorded.
	w.runner.Interrupted(t.Context())
	release()

	run, err := w.svc.Routines().GetRoutineRun(t.Context(), started.ID)
	require.NoError(t, err)
	assert.Equal(t, routinestore.RunSucceeded, run.State)
	assert.Equal(t, routinestore.DeliveryUnknown, run.Delivery)
	assert.Equal(t, "whatsapp:main:"+group, run.DeliveryTo)
	assert.Contains(t, run.DeliveryError, "restarted")
	assert.Contains(t, run.Output, "Hôm qua: 12 đơn")
	assert.Empty(t, w.routine(stats.ID).ResumeRunID, "an ambiguous send must not be replayed by catch-up")
	assert.Contains(t, w.said(chat, 1)[0], "Look in that chat before sending it again")
}
