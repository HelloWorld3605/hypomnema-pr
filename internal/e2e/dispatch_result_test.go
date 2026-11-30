package e2e

import (
	"encoding/json"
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
	require.Eventually(w.t, func() bool {
		starting, err := db.StartPending(w.t.Context(), id)
		require.NoError(w.t, err)

		return !starting
	}, wait, 5*time.Millisecond, "the node has the start's answer")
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
	require.NoError(w.t, worker.Started(w.t.Context(), "pid:42@1", "sess_1"))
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

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()

	b, err := json.Marshal(v)
	require.NoError(t, err)

	return b
}
