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

// A script Routine's output delivered to chats outside Hypomnema on its own (issue #1890): the runner, the real store
// and the real service proxy, with WhatsApp and Zalo stood in for. Nothing is sent to any real chat, and every chat
// id here is made up.

const (
	group     = "120363000000000001@g.us"
	zaloGroup = "7000000000000000001"
)

// messenger stands in for the owner's WhatsApp and Zalo: it records what was sent, one line a message
// ("<integration>:<label>:<chat>|<text>|<file name>"), or fails as the test queued for that integration.
type messenger struct {
	mu            sync.Mutex
	sent          []string
	files         [][]byte
	next          map[string][]error
	beforeReceipt func()
}

func (f *messenger) send(_ context.Context, integration, label string, out messaging.Outgoing,
) (messaging.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if queued := f.next[integration]; len(queued) > 0 {
		err := queued[0]
		f.next[integration] = queued[1:]

		if err != nil {
			return messaging.Message{}, err
		}
	}

	line := integration + ":" + label + ":" + out.Chat + "|" + out.Text
	if out.FileName != "" {
		line += "|" + out.FileName
		f.files = append(f.files, out.File)
	}

	f.sent = append(f.sent, line)

	if f.beforeReceipt != nil {
		f.beforeReceipt()
	}

	return messaging.Message{ID: fmt.Sprintf("msg.%d", len(f.sent))}, nil
}

// fails queues the next send's error through an integration.
func (f *messenger) fails(integration string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.next == nil {
		f.next = map[string][]error{}
	}

	f.next[integration] = append(f.next[integration], err)
}

func (f *messenger) messages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.sent...)
}

// delivering is a world whose runner delivers through the owner's Connections whatsapp:main and zalo:main, each send
// judged by the service proxy. routines wraps what the runner keeps of the Routines, when a test changes it.
func delivering(t *testing.T, wrap ...func(*world, routines.Routines) routines.Routines) (*world, *messenger) {
	t.Helper()

	w := newWorld(t)

	for _, integration := range []string{"whatsapp", "zalo"} {
		_, err := w.svc.SaveServiceConnection(t.Context(), orchestration.Connection{
			Integration: integration, Label: "main", Account: "+84 900 000 001", Secret: "conn-" + integration + "-main",
		}, nil)
		require.NoError(t, err)
	}

	// A send that asked would wait this long and be refused: no test waits for an approval card.
	proxy, err := serviceproxy.New(serviceproxy.Config{
		Store: w.svc, Logger: slog.New(slog.DiscardHandler), Hold: 50 * time.Millisecond, RunHold: 50 * time.Millisecond,
	})
	require.NoError(t, err)

	var kept routines.Routines = w.svc.Routines()
	for _, f := range wrap {
		kept = f(w, kept)
	}

	m := &messenger{}
	w.runner = routines.New(w.svc, kept, routines.Config{
		Command: []string{"hypomnema-routine"}, Coordinator: w.pi, Owner: w.lark, Now: w.clock.Now, Exec: w.script.exec,
		Deliver: routines.Messaging{Judge: proxy, Send: m.send, Bots: w.svc},
	})

	return w, m
}

// to is the owner's list of destinations, as --deliver takes it.
func to(items ...string) *routinestore.Destinations {
	l, err := routinestore.ParseDestinations(items...)
	if err != nil {
		panic(err)
	}

	return &l
}

// stats is a daily script Routine whose output the owner has delivered to the destinations.
func (w *world) stats(chatID string, deliver *routinestore.Destinations) routinestore.Routine {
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

// leaves is a script run that leaves a file in its run's output directory: its launcher, with the run's key it was
// given, gives the file to the runner before it ends, and the script prints output.
func (w *world) leaves(routineID string, a routines.Attachment, output string) answer {
	return func(ctx context.Context) (string, int, error) {
		launch, err := w.svc.Routines().ClaimRoutineScript(ctx, routineID, orchestration.DefaultBotID)
		if err != nil {
			return "", 0, err
		}

		if err := w.runner.Attach(ctx, routineID, launch.Key, a); err != nil {
			return "", 0, err
		}

		return output, 0, nil
	}
}

func (w *world) approvals() []orchestration.Approval {
	w.t.Helper()

	all, err := w.svc.ListApprovals(w.t.Context(), orchestration.ApprovalFilter{})
	require.NoError(w.t, err)

	return all
}

// Scenario: the owner has a script Routine deliver what it prints to a WhatsApp group. Each run's output is sent
// there by itself, through the service proxy, with no approval card: the list he set is his approval. It is not
// told in the chat the Routine was made in too. An output with nothing in it sends nothing and is recorded so.
func TestAScriptRoutinesOutputIsDeliveredWithoutAsking(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	stats := w.stats(chat, to("whatsapp:main:"+group))
	assert.Equal(t, "whatsapp:main:"+group, stats.Deliver.String())
	assert.True(t, stats.DeliverApproved)

	w.script.then(exits("Hôm qua: 12 đơn\n", 0))
	run := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryDelivered, run.Delivery)
	assert.Equal(t, []routinestore.Delivery{{To: "whatsapp:main:" + group, Delivery: routinestore.DeliveryDelivered}},
		run.Deliveries)
	assert.Equal(t, []string{"whatsapp:main:" + group + "|Hôm qua: 12 đơn"}, m.messages(), "the trimmed output")
	assert.Empty(t, w.approvals(), "no approval card: the owner's list is his approval")

	w.script.then(exits(" \n", 0))
	empty := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryEmpty, empty.Delivery, "an empty output sends nothing")
	assert.Equal(t, routinestore.DeliveryEmpty, empty.Deliveries[0].Delivery)
	assert.Len(t, m.messages(), 1)

	// A send that fails is told in the chat: the one line there shows that what was delivered was told nowhere else.
	m.fails("whatsapp", errors.New("whatsapp: the session is not connected now; try again later"))
	w.run(stats.ID, 3)
	told := w.said(chat, 1)
	assert.Contains(t, told[0], "- whatsapp:main:"+group+": not delivered: whatsapp: the session is not connected")
	assert.Equal(t, 1, w.routine(stats.ID).Failures, "the failed delivery is the only failure")
}

// Scenario (row 6): the owner has the report go to a WhatsApp group and a Zalo group. Zalo fails: WhatsApp's message
// still goes, each destination's outcome is recorded on its own, and the run counts as a failure, told in the chat
// with which destination failed and why. The next run reaches both and counts as a recovery.
func TestEachDestinationIsDeliveredAndRecordedOnItsOwn(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))
	assert.Equal(t, []string{wa, za}, stats.Deliver.Strings())

	m.fails("zalo", errors.New("zalo: the session is not connected; try again when it is"))
	w.script.then(exits("Hôm qua: 12 đơn\n", 0))
	run := w.run(stats.ID, 1)

	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Delivery, "one destination not delivered fails the run")
	assert.Equal(t, []routinestore.Delivery{
		{To: wa, Delivery: routinestore.DeliveryDelivered},
		{To: za, Delivery: routinestore.DeliveryNotDelivered,
			Error: "zalo: the session is not connected; try again when it is"},
	}, run.Deliveries)
	assert.Equal(t, []string{wa + "|Hôm qua: 12 đơn"}, m.messages(), "WhatsApp's went all the same")
	assert.Equal(t, 1, w.routine(stats.ID).Failures)

	told := w.said(chat, 1)[0]
	assert.Contains(t, told, "- "+wa+": delivered")
	assert.Contains(t, told, "- "+za+": not delivered: zalo: the session is not connected")

	w.script.then(exits("Hôm qua: 13 đơn\n", 0))
	again := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryDelivered, again.Delivery)
	assert.Equal(t, []string{wa + "|Hôm qua: 12 đơn", wa + "|Hôm qua: 13 đơn", za + "|Hôm qua: 13 đơn"},
		m.messages())
	assert.Zero(t, w.routine(stats.ID).Failures, "a run delivered everywhere is a recovery")

	last, at, ds, err := w.svc.Routines().LastDeliveries(t.Context(), stats.ID)
	require.NoError(t, err)
	assert.Equal(t, again.ID, last, "each destination's last outcome is the newest run's")
	assert.Equal(t, again.StartedAt, at)
	assert.Equal(t, again.Deliveries, ds)
}

// addsADestination is what the runner keeps of the Routines, with the owner adding a destination to the list once,
// right after a run read it and before its sends begin.
type addsADestination struct {
	routines.Routines

	w     *world
	added string
	once  sync.Once
}

func (a *addsADestination) BeginDelivery(ctx context.Context, runID string, revision int,
	deliver routinestore.Destinations, result routinestore.RunResult,
) error {
	var err error

	a.once.Do(func() {
		var run routinestore.RoutineRun

		run, err = a.w.svc.Routines().GetRoutineRun(ctx, runID)
		if err != nil {
			return
		}

		var r routinestore.Routine

		r, err = a.w.svc.Routines().GetRoutine(ctx, run.RoutineID)
		if err != nil {
			return
		}

		_, err = a.w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
			Bot: r.Bot, Name: r.Name, Kind: r.Kind, Script: r.Script, ScriptText: r.ScriptText, Cron: r.Cron,
			Timezone: r.Timezone, ChatID: r.ChatID, Announce: r.Announce,
			Deliver: to(append(r.Deliver.Strings(), a.added)...),
		}, owner)
	})
	if err != nil {
		return err
	}

	return a.Routines.BeginDelivery(ctx, runID, revision, deliver, result)
}

// Scenario (row 6): the owner's approval is of exactly the list he set. A Bot cannot add a destination; and a list
// that changed after a run read it is not the one approved for that run: nothing of that run is sent, to the new
// destination or the old, and each is recorded not delivered with why. The next run reads the new list, which the
// owner set, and sends to both.
func TestADestinationAddedAfterTheApprovalIsNotSent(t *testing.T) {
	t.Parallel()

	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	w, m := delivering(t, func(w *world, kept routines.Routines) routines.Routines {
		return &addsADestination{Routines: kept, w: w, added: za}
	})
	chat := w.chat()
	stats := w.stats(chat, to(wa))

	_, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: stats.Bot, Name: stats.Name, Kind: stats.Kind, Script: stats.Script, ScriptText: stats.ScriptText,
		Cron: stats.Cron, Timezone: stats.Timezone, ChatID: chat, Announce: true, Deliver: to(wa, za),
	}, routinestore.RoutineAuthor{Bot: true})
	require.ErrorIs(t, err, orchestration.ErrInvalid, "a Bot adds no destination")

	w.script.then(exits("Hôm qua: 12 đơn\n", 0))
	run := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Delivery)
	require.Len(t, run.Deliveries, 1, "the run's own list, as it read it")
	assert.Contains(t, run.Deliveries[0].Error, "the destinations the owner approved, changed before delivery")
	assert.Empty(t, m.messages(), "nothing was sent")

	w.script.then(exits("Hôm qua: 13 đơn\n", 0))
	next := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryDelivered, next.Delivery)
	assert.Equal(t, []string{wa + "|Hôm qua: 13 đơn", za + "|Hôm qua: 13 đơn"}, m.messages())
}

// Scenario (row 8): the script leaves its report in the run's output directory and names it on a MEDIA: line.
// WhatsApp gets it as one message, the file with the text as its caption; Zalo, which sends a file and a text as two
// messages, gets the text first and then the file. The MEDIA: line is not part of the text.
func TestAFileIsDeliveredWithItsText(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))

	report := []byte("PK\x03\x04 a workbook")
	dir := "/home/coordinator/.hypomnema-coordinator/run/" + stats.ID + "/out"
	w.script.then(w.leaves(stats.ID, routines.Attachment{Dir: dir, Name: "report.xlsx", Data: report},
		"Hôm qua: 12 đơn\nMEDIA:"+dir+"/report.xlsx\n"))
	run := w.run(stats.ID, 1)

	assert.Equal(t, routinestore.DeliveryDelivered, run.Delivery, run.Deliveries)
	assert.Equal(t, []string{
		wa + "|Hôm qua: 12 đơn|report.xlsx",
		za + "|Hôm qua: 12 đơn",
		za + "||report.xlsx",
	}, m.messages())
	assert.Equal(t, [][]byte{report, report}, m.files)

	// A name relative to the directory names the same file.
	w.script.then(w.leaves(stats.ID, routines.Attachment{Dir: dir, Name: "report.xlsx", Data: report},
		"MEDIA: ./report.xlsx\n"))
	alone := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryDelivered, alone.Delivery, alone.Deliveries)
	assert.Equal(t, wa+"||report.xlsx", m.messages()[3], "a file with no text goes alone")
}

// Scenario (row 8): a file is delivered only when it is the run's own, at the top of its output directory, and
// within the channel's bound. A path outside the directory, a file the launcher did not find there, two files, a
// link out of the directory the launcher refused, and a file over the bound are each not delivered, with why; the
// text is not sent without its file, and nothing is cut.
func TestAFileThatIsNotTheRunsOwnOrTooLargeIsNotDelivered(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))
	dir := "/home/coordinator/.hypomnema-coordinator/run/" + stats.ID + "/out"
	report := routines.Attachment{Dir: dir, Name: "report.xlsx", Data: []byte("PK")}

	cases := []struct {
		name, output string
		left         *routines.Attachment
		why          string
	}{
		{"a path up and out", "Hôm qua\nMEDIA:../../.hypomnema/client.json\n", &report,
			"the file ../../.hypomnema/client.json is outside the run's output directory"},
		{"an absolute path elsewhere", "Hôm qua\nMEDIA:/etc/passwd\n", &report,
			"the file /etc/passwd is outside the run's output directory"},
		{"no file left", "Hôm qua\nMEDIA:report.xlsx\n", nil,
			"the file report.xlsx was not found in the run's output directory"},
		{"another file left", "Hôm qua\nMEDIA:other.xlsx\n", &report,
			"the file other.xlsx is not the one file in the run's output directory"},
		{"two files named", "Hôm qua\nMEDIA:report.xlsx\nMEDIA:other.xlsx\n", &report,
			"the output names 2 files; a run delivers one"},
		{"a link out, refused by the launcher", "Hôm qua\nMEDIA:report.xlsx\n", &routines.Attachment{
			Dir: dir, Name: "report.xlsx",
			Refusal: "the file report.xlsx is a link that leads outside the run's output directory, or to no file",
		}, "the file report.xlsx is a link that leads outside the run's output directory"},
		{"an empty file, refused by the launcher", "Hôm qua\nMEDIA:empty.csv\n", &routines.Attachment{
			Dir: dir, Name: "empty.csv", Refusal: "the file empty.csv is empty",
		}, "the file empty.csv is empty"},
		{"an empty file given without refusal", "Hôm qua\nMEDIA:empty.csv\n", &routines.Attachment{
			Dir: dir, Name: "empty.csv", Data: []byte{},
		}, "the file empty.csv is empty"},
	}

	for i, c := range cases {
		if c.left != nil {
			w.script.then(w.leaves(stats.ID, *c.left, c.output))
		} else {
			w.script.then(exits(c.output, 0))
		}

		run := w.run(stats.ID, i+1)
		assert.Equal(t, routinestore.DeliveryNotDelivered, run.Delivery, c.name)
		require.Len(t, run.Deliveries, 2, c.name)

		for _, d := range run.Deliveries {
			assert.Equal(t, routinestore.DeliveryNotDelivered, d.Delivery, c.name)
			assert.Contains(t, d.Error, c.why, c.name)
		}
	}

	// Over the channels' bound: refused for each, nothing sent, nothing cut.
	big := routines.Attachment{Dir: dir, Name: "big.xlsx", Data: make([]byte, routinestore.MaxAttachmentBytes+1)}
	w.script.then(w.leaves(stats.ID, big, "Hôm qua\nMEDIA:big.xlsx\n"))
	over := w.run(stats.ID, len(cases)+1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, over.Delivery)
	assert.Contains(t, over.Deliveries[0].Error, "whatsapp takes a file of at most 50 MiB")
	assert.Contains(t, over.Deliveries[1].Error, "zalo takes a file of at most 50 MiB")
	assert.Empty(t, m.messages(), "no text went without its file")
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

	stats := w.stats(chat, to("whatsapp:main:"+group, "zalo:main:"+zaloGroup))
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

	spec.Deliver, spec.Summary = nil, "the numbers for the team"
	changed, err := w.svc.Routines().PutRoutine(t.Context(), spec, byBot)
	require.NoError(t, err)
	assert.Equal(t, made.Deliver, changed.Deliver, "a Bot's change keeps the owner's list")
	assert.True(t, changed.DeliverApproved, "and his approval, since what runs did not change")
}

// Scenario: the owner's approval is of the Routine as he set it. A Bot changes its script: the next run is not
// delivered to any destination and says how to approve it again, and nothing is sent, until the owner sets the list
// again. A change of the list is his alone and approves the new one; --deliver none stops delivering and the output
// is told in the Routine's chat again, as before.
func TestAChangedRoutineDeliversNothingUntilTheOwnerSetsItAgain(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))

	changed, err := w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: stats.Name, Kind: routinestore.RoutineScript, Script: "stats.sh",
		ScriptText: "#!/bin/sh\necho 'Hôm qua: 13 đơn'\n", Cron: "0 8 * * *", Timezone: "Asia/Ho_Chi_Minh",
		ChatID: chat, Announce: true,
	}, routinestore.RoutineAuthor{Bot: true})
	require.NoError(t, err)
	assert.Equal(t, stats.Deliver, changed.Deliver, "the list stays")
	assert.False(t, changed.DeliverApproved, "its approval does not carry over")

	stale := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, stale.Delivery)
	require.Len(t, stale.Deliveries, 2)

	for _, d := range stale.Deliveries {
		assert.Equal(t, routinestore.DeliveryNotDelivered, d.Delivery)
		assert.Contains(t, d.Error, "the routine changed since the owner set where it delivers")
		assert.Contains(t, d.Error, "--deliver "+wa+","+za, "how to approve it again")
	}

	assert.Empty(t, m.messages(), "nothing was sent")
	assert.Contains(t, w.said(chat, 1)[0], "was not delivered")

	// He sets another list: setting it is his approval of the Routine as it is now, and of exactly that list.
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
	assert.Equal(t, []string{"whatsapp:main:120363000000000002@g.us|Hôm qua: 13 đơn"}, m.messages(),
		"to the new chat, never the old ones")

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
	assert.Empty(t, plain.Deliveries)
	assert.Len(t, m.messages(), 1)
	assert.Contains(t, w.said(chat, 2)[1], "Hôm qua: 14 đơn", "its output is told in its chat, as before")
}

// Scenario: the owner set WhatsApp's "Send a message as you" to never. The Routine's send there is refused by the
// service proxy, nothing is sent there, and the run records why; its Zalo destination, which he did not refuse,
// still gets it. Zalo's never refuses Zalo's the same way.
func TestTheOwnersNeverStopsADelivery(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))
	require.NoError(t, w.svc.SetActionPolicy(t.Context(), "whatsapp", "main", "whatsapp.send",
		orchestration.PolicyNever))

	run := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Delivery)
	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Deliveries[0].Delivery)
	assert.Contains(t, run.Deliveries[0].Error, "to never for whatsapp:main")
	assert.Equal(t, routinestore.DeliveryDelivered, run.Deliveries[1].Delivery)
	assert.Equal(t, []string{za + "|3 rows written"}, m.messages())

	require.NoError(t, w.svc.SetActionPolicy(t.Context(), "zalo", "main", "zalo.send", orchestration.PolicyNever))

	refused := w.run(stats.ID, 2)
	assert.Contains(t, refused.Deliveries[1].Error, "to never for zalo:main")
	assert.Len(t, m.messages(), 1)
	assert.Empty(t, w.approvals())
}

// Scenario: each delivery is recorded. A send that fails is not delivered, with its error, and counts as a failure;
// one whose answer was lost (WhatsApp's or Zalo's) is unknown, neither a failure nor a recovery, and the owner is
// told to look before sending again; repeated failures pause the Routine as failed runs do, and he is told.
func TestDeliveriesAreRecordedAndRepeatedFailuresPauseTheRoutine(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))

	m.fails("whatsapp", errors.New("whatsapp: the session is not connected now; try again later"))
	failed := w.run(stats.ID, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, failed.Delivery)
	assert.Equal(t, "whatsapp: the session is not connected now; try again later", failed.Deliveries[0].Error)
	assert.Equal(t, 1, w.routine(stats.ID).Failures)
	told := w.said(chat, 1)
	assert.Contains(t, told[0], `Routine "daily-stats" ran (`+failed.ID+"), but what it printed was not delivered")
	assert.Contains(t, told[0], "the session is not connected")

	m.fails("zalo", fmt.Errorf("zalo: sending in %s: %w: %w", zaloGroup, messaging.ErrMaybeSent,
		context.DeadlineExceeded))
	unknown := w.run(stats.ID, 2)
	assert.Equal(t, routinestore.DeliveryUnknown, unknown.Delivery)
	assert.Equal(t, routinestore.DeliveryDelivered, unknown.Deliveries[0].Delivery)
	assert.Equal(t, routinestore.DeliveryUnknown, unknown.Deliveries[1].Delivery)
	assert.Contains(t, unknown.Deliveries[1].Error, "deadline exceeded")
	assert.Equal(t, 1, w.routine(stats.ID).Failures, "unknown is neither a failure nor a recovery")
	assert.Contains(t, w.said(chat, 2)[1], "Look in that chat before sending it again")

	for i := 3; i <= routinestore.RoutinePauseAfter+1; i++ {
		m.fails("whatsapp", errors.New("whatsapp: the session is not connected now; try again later"))
		w.run(stats.ID, i)
	}

	require.Eventually(t, func() bool {
		heard := w.lark.heard()

		return len(heard) > 0 && strings.Contains(heard[len(heard)-1], "|A routine was paused|")
	}, eventual, every)

	paused := w.routine(stats.ID)
	assert.Equal(t, routinestore.RoutinePaused, paused.State)
	assert.Contains(t, paused.PausedReason, "paused after 10 failed runs in a row; the last: "+wa+
		": whatsapp: the session")
}

// Scenario: the control plane restarts while a run's sends go on. The send whose outcome was recorded keeps it; the
// one that had none is unknown, since it may have reached its chat, and the run is not caught up, which would send
// it again.
func TestRestartLeavesAnUnconfirmedDeliveryUnknownWithoutCatchUp(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))
	accepted, receipt := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(receipt) })
	t.Cleanup(release)

	sends := 0
	m.beforeReceipt = func() {
		// WhatsApp's answer comes; Zalo's is held.
		if sends++; sends < 2 {
			return
		}

		close(accepted)
		<-receipt
	}

	w.script.then(exits("Hôm qua: 12 đơn\n", 0))
	started, err := w.runner.RunNow(t.Context(), stats.ID)
	require.NoError(t, err)
	select {
	case <-accepted:
	case <-time.After(eventual):
		t.Fatal("the stand-in Zalo did not accept the output")
	}

	// On restart the sender is gone and Zalo's outcome was never recorded.
	w.runner.Interrupted(t.Context())
	release()

	run, err := w.svc.Routines().GetRoutineRun(t.Context(), started.ID)
	require.NoError(t, err)
	assert.Equal(t, routinestore.RunSucceeded, run.State)
	assert.Equal(t, routinestore.DeliveryUnknown, run.Delivery)
	assert.Equal(t, []routinestore.Delivery{
		{To: wa, Delivery: routinestore.DeliveryDelivered},
		{To: za, Delivery: routinestore.DeliveryUnknown,
			Error: "the control plane restarted before the delivery outcome was recorded"},
	}, run.Deliveries)
	assert.Contains(t, run.Output, "Hôm qua: 12 đơn")
	assert.Empty(t, w.routine(stats.ID).ResumeRunID, "an ambiguous send must not be replayed by catch-up")
	assert.Contains(t, w.said(chat, 1)[0], "Look in that chat before sending it again")
}

// Scenario (review of #1890): the owner clears the list (--deliver none) while the run's first send waits for its
// answer. The destination not yet started is not sent: the approval is checked again before each one, and it is
// recorded not delivered with why.
func TestReviewClearingDeliveryStopsUnstartedTarget(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	wa, za := "whatsapp:main:"+group, "zalo:main:"+zaloGroup
	stats := w.stats(chat, to(wa, za))

	var (
		once    sync.Once
		cleared error
		emptied bool
	)

	// The send runs on the runner's goroutine: what it saw is checked once the run ended.
	m.beforeReceipt = func() {
		once.Do(func() {
			_, cleared = w.svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
				Bot: stats.Bot, Name: stats.Name, Kind: stats.Kind, Script: stats.Script, ScriptText: stats.ScriptText,
				Cron: stats.Cron, Timezone: stats.Timezone, ChatID: chat, Announce: true, Deliver: to("none"),
			}, owner)
			r, err := w.svc.Routines().GetRoutine(t.Context(), stats.ID)
			emptied = err == nil && r.Deliver.None()
		})
	}

	w.script.then(exits("Hôm qua: 12 đơn\n", 0))
	run := w.run(stats.ID, 1)
	require.NoError(t, cleared)
	assert.True(t, emptied, "the list was empty before WhatsApp answered")

	assert.Equal(t, []string{wa + "|Hôm qua: 12 đơn"}, m.messages(), "Zalo, not started, got nothing")
	require.Len(t, run.Deliveries, 2)
	assert.Equal(t, routinestore.DeliveryDelivered, run.Deliveries[0].Delivery)
	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Deliveries[1].Delivery)
	assert.Contains(t, run.Deliveries[1].Error, "the destinations the owner approved changed")
	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Delivery)
}

// Scenario (review of #1890): Zalo takes the text and the file as two sends. The owner sets zalo.send to never once
// the text has gone and before the file does: the file is judged on its own and not sent, and the run records that
// the text went but not the file, with the proxy's reason.
func TestReviewNeverStopsUnstartedFileSend(t *testing.T) {
	t.Parallel()

	w, m := delivering(t)
	chat := w.chat()
	za := "zalo:main:" + zaloGroup
	stats := w.stats(chat, to(za))

	var (
		once  sync.Once
		never error
	)

	m.beforeReceipt = func() {
		once.Do(func() {
			never = w.svc.SetActionPolicy(t.Context(), "zalo", "main", "zalo.send", orchestration.PolicyNever)
		})
	}

	dir := "/home/coordinator/.hypomnema-coordinator/run/" + stats.ID + "/out"
	w.script.then(w.leaves(stats.ID, routines.Attachment{Dir: dir, Name: "report.csv", Data: []byte("day,orders\n")},
		"Hôm qua: 12 đơn\nMEDIA:report.csv\n"))
	run := w.run(stats.ID, 1)
	require.NoError(t, never)

	assert.Equal(t, []string{za + "|Hôm qua: 12 đơn"}, m.messages(), "the file was not sent")
	require.Len(t, run.Deliveries, 1)
	assert.Equal(t, routinestore.DeliveryNotDelivered, run.Deliveries[0].Delivery)
	assert.Contains(t, run.Deliveries[0].Error, "the text was sent, but not the file")
	assert.Contains(t, run.Deliveries[0].Error, "to never for zalo:main")
	assert.Empty(t, w.approvals())
}
