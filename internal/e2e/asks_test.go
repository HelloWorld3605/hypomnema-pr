package e2e

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Questions queued around a reattach (issue #1553, Q1, Q2, Q4 and Q5 of the joint design for issues #1546, #1548
// and #1553): the control plane and a real daemon, with a fake Runner. A question is asked at most once, none is
// lost, and a withdrawn one is never sent.

// askedQuestion is a worker's question as these scenarios ask it.
func askedQuestion() nodeproto.Ask {
	return nodeproto.Ask{
		Text: "goth or hand-written OAuth?", Options: []nodeproto.Option{{Label: "goth"}, {Label: "hand-written"}},
		To: "owner",
	}
}

// questionReport is the report the daemon queues for bridge question seq of a Dispatch at epoch.
func questionReport(t *testing.T, dispatchID string, seq, epoch int) nodeproto.Report {
	t.Helper()

	return nodeproto.Report{
		ReportID: daemon.QuestionReportID(dispatchID, seq), Kind: nodeproto.ReportQuestion, DispatchID: dispatchID,
		Epoch: epoch, Payload: mustJSON(t, askedQuestion()),
	}
}

// keptOnce waits until the runner learns the question id of reportID, and checks that the control plane keeps that
// one question for the Task, and refused nothing.
func (w *world) keptOnce(r *refusals, taskID, reportID string) string {
	w.t.Helper()

	var questionID string

	require.Eventually(w.t, func() bool {
		questionID = r.snapshot().asked[reportID]

		return questionID != ""
	}, wait, 5*time.Millisecond, "the worker learns its question's id")

	qs := w.questions(taskID)
	require.Len(w.t, qs, 1, "the question is kept once")
	assert.Equal(w.t, questionID, qs[0].ID)
	assert.Equal(w.t, 0, r.count(), "no question is refused")

	return questionID
}

// Scenario (issue #1553, Q1 and Q2): the node was away when its lease ran out, and the worker asked meanwhile. The
// question waits in the outbox at epoch 1, queued before the reattach the next hello queues, or after a reattach
// queued before a restart. It waits behind the reattach, takes epoch 2 with the reattach's answer and keeps its
// report id; the control plane keeps it once and its answer reaches the worker.
func TestAQuestionQueuedAroundAReattachIsAskedAtTheNewEpoch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// reattachFirst puts a reattach in the outbox before the question, as a daemon that stopped before its
		// answer leaves it; without it the hello's reattach is queued after the question.
		reattachFirst bool
	}{
		{name: "queued before the reattach"},
		{name: "queued after the reattach", reattachFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			h, task := w.lapsed()

			question := questionReport(t, h.ID, 1, 1)
			if tc.reattachFirst {
				w.queueReattach(h, "rep_reattach")
			}

			w.queue(question)

			r := newRefusals()
			w.startNode(r, w.token)

			questionID := w.keptOnce(r, task.ID, question.ReportID)
			assert.Equal(t, 2, w.dispatch(h.ID).Epoch, "reattached")
			assert.Equal(t, orchestration.DispatchRunning, w.dispatch(h.ID).Status)
			heldAt(t, w.nodeDB(), h.ID, 2, "the node holds epoch 2 and its outbox is empty")

			goth := 0
			_, err := w.svc.AnswerQuestion(t.Context(), questionID, orchestration.AddressOwner,
				orchestration.Answer{Option: &goth})
			require.NoError(t, err)
			require.Eventually(t, func() bool {
				answers := r.snapshot().answers[h.ID]

				return len(answers) > 0 && answers[0].ID == questionID
			}, wait, 5*time.Millisecond, "the answer reaches the worker")
		})
	}
}

// Scenario (issue #1553, the Q3 link the reviewer asked for in the final design review): the worker's question was
// sent and kept at epoch 1, and the node stopped before it read the answer, so the question is still in its outbox.
// The lease runs out, the node comes back and reattaches at epoch 2, and sends the question again at epoch 2 under
// its report id. The control plane answers with the question it kept: the same id, one row.
func TestAQuestionKeptBeforeAReattachIsNotAskedTwice(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first, stop, worker, task := w.startedWorker()

	reportID, err := worker.Ask(t.Context(), 1, askedQuestion())
	require.NoError(t, err)
	require.Eventually(t, func() bool { return first.snapshot().asked[reportID] != "" }, wait, 5*time.Millisecond,
		"the control plane keeps the question")

	kept := first.snapshot().asked[reportID]
	require.NoError(t, stop())

	// The daemon stopped before it read the answer: the question is still queued, at epoch 1.
	w.queue(questionReport(t, worker.ID(), 1, 1))
	require.Equal(t, reportID, daemon.QuestionReportID(worker.ID(), 1))

	w.clock.advance(orchestration.LeaseDuration + time.Minute)
	reaped, err := w.svc.Reap(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{worker.ID()}, reaped.Unknown)

	second := newRefusals()
	w.startNode(second, w.token)

	assert.Equal(t, kept, w.keptOnce(second, task.ID, reportID), "the same question")
	assert.Equal(t, 2, w.dispatch(worker.ID()).Epoch)
	heldAt(t, w.nodeDB(), worker.ID(), 2, "the node holds epoch 2 and its outbox is empty")
}

// Scenario (issue #1553, Q5): the daemon stopped between queuing a question and marking it sent, and the relay asks
// it again: the same bridge question gives the same report, and the control plane keeps one question.
func TestAQuestionRelayedTwiceIsAskedOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	r := newRefusals()
	w.startNode(r, w.token)
	task := w.task()

	worker := r.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.eventually(task.ID, orchestration.TaskRunning)

	first, err := worker.Ask(t.Context(), 4, askedQuestion())
	require.NoError(t, err)
	again, err := worker.Ask(t.Context(), 4, askedQuestion())
	require.NoError(t, err)
	assert.Equal(t, first, again, "one bridge question, one report id")

	w.keptOnce(r, task.ID, first)
}

// Scenario (issue #1553, Q4): the worker asked while the node was away and withdrew the ask before the node came
// back. The question waits in the outbox; the new daemon never sends it and takes it out of the outbox.
func TestAWithdrawnQuestionIsNeverAsked(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()

	worker := first.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.startRecorded(worker.ID())
	require.NoError(t, stop())

	question := questionReport(t, worker.ID(), 1, 1)
	w.queue(question)

	second := newRefusals()
	second.withdraw(question.ReportID)
	w.startNode(second, w.token)

	view := w.nodeDB()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := view.Report(t.Context(), question.ReportID)
		assert.ErrorIs(c, err, statedb.ErrNotFound)
	}, wait, 5*time.Millisecond, "the withdrawn question is taken out of the outbox")

	// A later question goes through the same session, after the withdrawn one would have.
	later, err := second.worker(t).Ask(t.Context(), 2, nodeproto.Ask{Text: "a later question", To: "owner"})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return second.snapshot().asked[later] != "" }, wait, 5*time.Millisecond)

	qs := w.questions(task.ID)
	require.Len(t, qs, 1, "only the later question is asked")
	assert.Equal(t, "a later question", qs[0].Text)
	assert.NotContains(t, second.snapshot().asked, question.ReportID)
}
