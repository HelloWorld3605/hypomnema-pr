package e2e

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The paths issue #1464's model check found (draft PR #1499's replays, on the real control plane and daemon), each
// asserting the rule "When the worker has reported finished, its result is saved, or the Task runs again with a
// clear reason": issues #1496, #1497 and #1498.

// nodeDB opens the node's state file beside a running daemon.
func (w *world) nodeDB() *statedb.DB {
	w.t.Helper()

	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	require.NoError(w.t, err)
	w.t.Cleanup(func() { _ = db.Close() })

	return db
}

// heldBy says whether the node still holds the Dispatch.
func heldBy(t *testing.T, db *statedb.DB, id string) bool {
	t.Helper()

	_, err := db.Get(t.Context(), id)
	if err != nil {
		require.ErrorIs(t, err, statedb.ErrNotFound)

		return false
	}

	return true
}

// startRecorded waits until the control plane has the worker's start and the node its answer: the Task is running
// from the Dispatch's creation on, so its status does not say it.
func (w *world) startRecorded(id string) {
	w.t.Helper()

	require.Eventually(w.t, func() bool {
		return w.dispatch(id).Status == orchestration.DispatchRunning
	}, wait, 5*time.Millisecond, "the worker's start is recorded")

	db := w.nodeDB()
	require.EventuallyWithT(w.t, func(c *assert.CollectT) {
		starting, err := db.StartPending(w.t.Context(), id)
		require.NoError(c, err)
		assert.False(c, starting)
	}, wait, 5*time.Millisecond, "the node has the start's answer")
}

// heldAt waits until the node holds the Dispatch accepted at epoch with nothing left in its outbox: an answer is
// applied, then its report removed, so both are waited for.
func heldAt(t *testing.T, db *statedb.DB, id string, epoch int, msg string) {
	t.Helper()

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		held, err := db.Get(t.Context(), id)
		require.NoError(c, err)
		assert.Equal(c, epoch, held.Epoch)
		assert.Equal(c, statedb.StateAccepted, held.State)

		pending, err := db.Pending(t.Context())
		require.NoError(c, err)
		assert.Empty(c, pending)
	}, wait, 5*time.Millisecond, msg)
}

// leaseRunsOut moves the clock past a lease and runs the reaper.
func (w *world) leaseRunsOut() orchestration.Reaped {
	w.t.Helper()

	w.clock.advance(orchestration.LeaseDuration + time.Minute)

	reaped, err := w.svc.Reap(w.t.Context())
	require.NoError(w.t, err)

	return reaped
}

// lapsed runs a worker whose start is recorded, stops its node, and lets its lease lapse: the Dispatch is unknown
// (lease_lost) at epoch 1 while the node still holds it, the case of issue #833.
func (w *world) lapsed() (statedb.Dispatch, orchestration.Task) {
	w.t.Helper()

	first := newFakeRunner()
	stop := w.startNode(first, w.token)
	task := w.task()

	worker := first.worker(w.t)
	require.NoError(w.t, worker.Started(w.t.Context(), "pid:42@1", "sess_1", nil))
	w.startRecorded(worker.ID())
	require.NoError(w.t, stop())

	reaped := w.leaseRunsOut()
	require.Equal(w.t, []string{worker.ID()}, reaped.Unknown)

	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	require.NoError(w.t, err)

	defer func() { require.NoError(w.t, db.Close()) }()

	h, err := db.Get(w.t.Context(), worker.ID())
	require.NoError(w.t, err)
	require.Equal(w.t, 1, h.Epoch)

	return h, task
}

// queueReattach writes into the node's outbox, while its daemon is away, the reattach its hello's answer queues.
func (w *world) queueReattach(h statedb.Dispatch, id string) {
	w.t.Helper()

	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	require.NoError(w.t, err)

	defer func() { require.NoError(w.t, db.Close()) }()

	require.NoError(w.t, db.Enqueue(w.t.Context(), nodeproto.Report{
		ReportID: id, Kind: nodeproto.ReportReattach, DispatchID: h.ID, Epoch: h.Epoch,
		Payload: mustMarshal(w.t, nodeproto.Reattach{ProcessRef: h.ProcessRef}),
	}))
}

// Scenario: issue #1497 (#1464's finding 2). The node is told to reattach and queues the reattach; the worker
// finishes before the reattach is answered, so its final report is queued at the old epoch. The reattach moves the
// Dispatch to epoch 2, and the node sends the final report again at epoch 2: the result is saved.
//
// The window is one round trip, so the outbox is written as it stands then (the reattach, then the final report,
// both at epoch 1) while the daemon is away, as TestRestartDeliversAFinalReportQueuedWhileAway does; the daemon
// sends it in that order.
func TestAFinishQueuedBeforeAReattachsAnswerIsSavedAtTheNewEpoch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	h, task := w.lapsed()
	w.queueReattach(h, "rep_reattach")

	db, err := statedb.Open(t.Context(), w.state, time.Now)
	require.NoError(t, err)
	final, err := db.End(t.Context(), h.ID, nodeproto.Report{
		ReportID: "rep_finished", Kind: nodeproto.ReportFinished, DispatchID: h.ID,
		Payload: mustMarshal(t, success()),
	})
	require.NoError(t, err)
	require.Equal(t, 1, final.Epoch, "the final report carries the epoch the node holds")
	require.NoError(t, db.Close())

	w.startNode(newFakeRunner(), w.token)
	w.eventually(task.ID, orchestration.TaskSucceeded)

	d := w.dispatch(h.ID)
	assert.Equal(t, orchestration.DispatchSucceeded, d.Status)
	assert.Equal(t, 2, d.Epoch, "reattached, then reported at the new epoch")
	require.NotNil(t, d.Result)
	assert.Equal(t, success().Summary, d.Result.Summary, "the worker's result is saved")

	view := w.nodeDB()
	require.Eventually(t, func() bool { return !heldBy(t, view, h.ID) }, wait, 5*time.Millisecond,
		"the node forgets the Dispatch once its final report is taken")
}

// loops sends StalledErrors identical failing tool calls, as a worker that repeats one error does.
func (w *world) loops(d orchestration.Dispatch) {
	w.t.Helper()

	items := make([]orchestration.Item, 0, 2*orchestration.StalledErrors)
	for i := range orchestration.StalledErrors {
		id := fmt.Sprintf("call_%d", i)
		items = append(items,
			orchestration.Item{Seq: int64(2*i + 1), Kind: orchestration.ItemToolCall, CallID: id, Tool: "Bash",
				Input: json.RawMessage(`{"command":"make test"}`)},
			orchestration.Item{Seq: int64(2*i + 2), Kind: orchestration.ItemToolResult, CallID: id,
				Text: "no rule to make target", Failed: true})
	}

	_, err := w.svc.AddItems(w.t.Context(), d.NodeID, d.ID, items)
	require.NoError(w.t, err)
}

// Scenario: issue #1496 (#1464's finding 1), the loop guard's stop. The worker's last tool calls failed alike, so
// the control plane stops it, and the worker calls finish before the node hears of the stop. The final report
// confirms the stop: the Dispatch fails with the loop guard's reason, and the Task runs again after its back-off,
// by the breaker's rules, never blocked waiting for an abandon.
func TestAFinishDuringALoopStopConfirmsTheStopAndTheTaskRunsAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	r := newFakeRunner()
	w.leaseEvery = 200 * time.Millisecond
	w.startNode(r, w.token)
	task := w.task()
	worker := r.worker(t)
	require.NoError(t, worker.Started(t.Context(), "pid:42@1", "sess_1", nil))
	w.startRecorded(worker.ID())

	w.loops(w.dispatch(worker.ID()))
	require.Equal(t, orchestration.DispatchStopping, w.dispatch(worker.ID()).Status)

	require.NoError(t, worker.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskReady)

	d := w.dispatch(worker.ID())
	assert.Equal(t, orchestration.DispatchFailed, d.Status, "the final report confirmed the stop")
	assert.Equal(t, orchestration.FailureWorkerError, d.FailureClass)
	require.NotNil(t, d.Result)
	assert.NotEmpty(t, d.Result.Summary, "the loop guard's reason is the clear reason")
	assert.Equal(t, d.StalledReason, d.Result.Summary)

	view := w.nodeDB()
	require.Eventually(t, func() bool { return !heldBy(t, view, worker.ID()) }, wait, 5*time.Millisecond,
		"the node forgets the Dispatch once its final report is taken")

	// The Task really runs again: after the back-off the scheduler places it, and the node starts a new worker.
	// One failure: a back-off of BackoffBase at most +BackoffJitter. The node, which holds no Dispatch now, is seen
	// again at its next heartbeat after the clock's jump, so the scheduler is asked until it places the Task.
	w.clock.advance(time.Duration(float64(orchestration.BackoffBase)*(1+orchestration.BackoffJitter)) + time.Second)

	var s orchestration.Scheduled

	require.Eventually(t, func() bool {
		var err error
		s, err = w.svc.Schedule(t.Context())
		require.NoError(t, err)

		return len(s.Created) == 1
	}, 2*nodeproto.HeartbeatEvery, 10*time.Millisecond, "the Task is placed again")
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()

		_, ok := r.workers[s.Created[0]]

		return ok
	}, wait, 5*time.Millisecond, "the node starts the second Dispatch's worker")
	assert.NotEqual(t, worker.ID(), s.Created[0])
}

// Scenario: issue #1496 with the owner's cancel. The owner cancels a running Task and the worker calls finish before
// the node hears of the stop: the final report confirms the stop and the Task ends canceled, never blocked.
func TestAFinishDuringACancelEndsTheTaskCanceled(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	worker, task := w.running()

	require.NoError(t, w.svc.CancelTask(t.Context(), task.ID))
	require.Equal(t, orchestration.DispatchStopping, w.dispatch(worker.ID()).Status)

	require.NoError(t, worker.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskCanceled)
	assert.Equal(t, orchestration.DispatchCanceled, w.dispatch(worker.ID()).Status)

	// Nothing is left for a sweep to block.
	_ = w.leaseRunsOut()
	assert.Equal(t, orchestration.TaskCanceled, w.status(task.ID))
}

// Scenario: issue #1498 (#1464's finding 3). The node restarts after it queued a reattach and before the reattach
// was answered; its next hello is told to reattach again. The node sends the reattach it queued, not a second one,
// so the worker it adopts keeps running at the new epoch, and its finish is saved.
func TestAReattachQueuedBeforeARestartIsNotSentTwice(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	h, task := w.lapsed()
	w.queueReattach(h, "rep_reattach_1")

	second := newFakeRunner()
	w.startNode(second, w.token)
	adopted := second.worker(t)

	// A second reattach would be queued before the first is sent, so an empty outbox means none was.
	heldAt(t, w.nodeDB(), h.ID, 2, "the node holds the Dispatch at the reattach's epoch, with no reattach left queued")

	d := w.dispatch(h.ID)
	assert.Equal(t, orchestration.DispatchRunning, d.Status, "reattached")
	assert.Equal(t, 2, d.Epoch)
	assert.Equal(t, []string{h.ID}, second.snapshot().adopted)
	assert.Empty(t, second.snapshot().released, "the running worker is never released")

	require.NoError(t, adopted.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)
	require.NotNil(t, w.dispatch(h.ID).Result)
	assert.Equal(t, success().Summary, w.dispatch(h.ID).Result.Summary, "the worker's result is saved")
}

// reattached runs the case of issue #1548: a lapsed Dispatch is reattached at epoch 2, then the node stops with the
// answered reattach (epoch 1) back in its outbox, as a kill between the answer's db.Accept and its db.Done leaves
// it.
func (w *world) reattached() (statedb.Dispatch, orchestration.Task) {
	w.t.Helper()

	h, task := w.lapsed()

	stop := w.startNode(newFakeRunner(), w.token)
	heldAt(w.t, w.nodeDB(), h.ID, 2, "the node holds the Dispatch at the reattach's epoch")
	require.Equal(w.t, orchestration.DispatchRunning, w.dispatch(h.ID).Status)
	require.NoError(w.t, stop())

	w.queueReattach(h, "rep_reattach_answered")

	return h, task
}

// Scenario: issue #1548, first item. The node was killed after it applied a reattach's answer and before it removed
// the reattach from its outbox. At its next connect the Dispatch still runs at the new epoch: the node does not
// send the stale reattach, whose refusal would release the worker the control plane thinks runs, and the worker it
// adopts finishes with its result saved.
func TestAnAnsweredReattachLeftInTheOutboxIsNotReplayed(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	h, task := w.reattached()

	third := newFakeRunner()
	w.startNode(third, w.token)
	adopted := third.worker(t)

	heldAt(t, w.nodeDB(), h.ID, 2, "the node still holds the Dispatch at epoch 2, the stale reattach gone")
	assert.Empty(t, third.snapshot().released, "the running worker is never released")
	assert.Equal(t, orchestration.DispatchRunning, w.dispatch(h.ID).Status)

	require.NoError(t, adopted.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)

	d := w.dispatch(h.ID)
	assert.Equal(t, 2, d.Epoch)
	require.NotNil(t, d.Result)
	assert.Equal(t, success().Summary, d.Result.Summary, "the worker's result is saved")
}

// Scenario: issue #1548, first item, with the Dispatch unknown again. The stale reattach is in the outbox and the
// lease lapses again at epoch 2, so the hello says reattach: the node sends a fresh reattach at epoch 2, not the
// stale one, and the worker keeps running at epoch 3.
func TestAStaleReattachDoesNotHoldBackAFreshOne(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	h, task := w.reattached()

	reaped := w.leaseRunsOut()
	require.Equal(t, []string{h.ID}, reaped.Unknown)

	third := newFakeRunner()
	w.startNode(third, w.token)
	adopted := third.worker(t)

	heldAt(t, w.nodeDB(), h.ID, 3, "the node holds the Dispatch at the fresh reattach's epoch")
	assert.Empty(t, third.snapshot().released, "the running worker is never released")

	d := w.dispatch(h.ID)
	assert.Equal(t, orchestration.DispatchRunning, d.Status, "reattached")
	assert.Equal(t, 3, d.Epoch)

	require.NoError(t, adopted.Finished(t.Context(), success()))
	w.eventually(task.ID, orchestration.TaskSucceeded)
	require.NotNil(t, w.dispatch(h.ID).Result)
	assert.Equal(t, success().Summary, w.dispatch(h.ID).Result.Summary, "the worker's result is saved")
}

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()

	b, err := json.Marshal(v)
	require.NoError(t, err)

	return b
}
