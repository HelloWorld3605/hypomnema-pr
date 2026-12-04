package e2e

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// When a node may let a worker go (issues #1546, #1548 stop_unknown): the control plane and a real daemon, with a
// fake Runner, across the restarts and lost answers that once made the node kill a worker the control plane held.

// heldEpoch is the epoch the node's state file holds the Dispatch at; 0 when it no longer holds it or the file
// cannot be read now. It fails no test, as require.Eventually may call it after the test ended.
func (w *world) heldEpoch(id string) int {
	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	if err != nil {
		return 0
	}

	defer func() { _ = db.Close() }()

	h, err := db.Get(w.t.Context(), id)
	if err != nil {
		return 0
	}

	return h.Epoch
}

// queue puts reports in the node's outbox while no daemon runs, as a daemon that stopped before their answers came
// leaves them.
func (w *world) queue(reports ...nodeproto.Report) {
	w.t.Helper()

	db, err := statedb.Open(w.t.Context(), w.state, time.Now)
	require.NoError(w.t, err)

	defer func() { _ = db.Close() }()

	for _, r := range reports {
		require.NoError(w.t, db.Enqueue(w.t.Context(), r))
	}
}

// startedWorker starts a node that renews its leases every 200 ms and has it run a Task's worker up to running; it
// returns the node's runner, its stop, the worker and the Task.
func (w *world) startedWorker() (*fakeRunner, func() error, daemon.Reporter, orchestration.Task) {
	w.t.Helper()

	w.leaseEvery = 200 * time.Millisecond
	r := newFakeRunner()
	stop := w.startNode(r, w.token)
	task := w.task()

	worker := r.worker(w.t)
	require.NoError(w.t, worker.Started(w.t.Context(), "pid:42@1", "sess_1", nil))
	require.Eventually(w.t, func() bool {
		return w.dispatch(worker.ID()).Status == orchestration.DispatchRunning
	}, wait, 5*time.Millisecond, "the worker's start is recorded")

	return r, stop, worker, task
}

// Scenario (issue #1546): the control plane took the node's reattach, epoch 1 to 2, and the node restarted before it
// read the answer. The new daemon claims epoch 1 and is told to reattach; its queued reattach gets the answer it
// lost, whether the control plane still has its receipt, has none for it, or the node queued two. The worker is kept
// at epoch 2, the node's state file and the control plane agree, and its final report settles the Task.
func TestAReattachAnswerLostBeforeARestartKeepsTheWorker(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// queued is how many reattaches the node's outbox holds; taken is the request id the control plane took.
		queued int
		taken  string
	}{
		{name: "with its receipt", queued: 1, taken: "rep_reattach_1"},
		{name: "without its receipt", queued: 1, taken: "rep_reattach_elsewhere"},
		{name: "two queued reattaches", queued: 2, taken: "rep_reattach_1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			_, stop, worker, task := w.startedWorker()
			require.NoError(t, stop())

			w.clock.advance(orchestration.LeaseDuration + time.Minute)
			reaped, err := w.svc.Reap(t.Context())
			require.NoError(t, err)
			require.Equal(t, []string{worker.ID()}, reaped.Unknown)

			d := w.dispatch(worker.ID())
			reattaches := make([]nodeproto.Report, 0, tc.queued)

			for i := range tc.queued {
				reattaches = append(reattaches, nodeproto.Report{
					ReportID: fmt.Sprintf("rep_reattach_%d", i+1), Kind: nodeproto.ReportReattach,
					DispatchID: d.ID, Epoch: 1, Payload: mustJSON(t, nodeproto.Reattach{ProcessRef: "pid:42@1"}),
				})
			}

			w.queue(reattaches...)

			acc, err := w.svc.ReattachDispatch(t.Context(), orchestration.NodeCall{
				NodeID: d.NodeID, DispatchID: d.ID, Epoch: 1, RequestID: tc.taken,
			}, "pid:42@1")
			require.NoError(t, err, "the control plane takes the reattach; its answer never reaches the node")
			require.Equal(t, 2, acc.Epoch)

			second := newFakeRunner()
			w.startNode(second, w.token)

			require.Eventually(t, func() bool { return w.heldEpoch(d.ID) == 2 }, wait, 10*time.Millisecond,
				"the node takes the epoch the control plane holds")

			got := w.dispatch(d.ID)
			assert.Equal(t, orchestration.DispatchRunning, got.Status)
			assert.Equal(t, 2, got.Epoch)
			assert.Equal(t, []string{d.ID}, second.snapshot().adopted)
			assert.Empty(t, second.snapshot().released, "the worker is never released")
			// Issue #1705, rollout check 8b: nothing asks the runner to stop the worker either, so no scope of it is
			// killed and it stays alive.
			assert.Empty(t, second.snapshot().stops, "the worker is never stopped")

			adopted := second.worker(t)
			require.NoError(t, adopted.Finished(t.Context(), success()))
			w.eventually(task.ID, orchestration.TaskSucceeded)
		})
	}
}

// Scenario (issue #1548): the owner cancels, the node is told to stop the worker, and the stop is never confirmed:
// the node was away when the lease ran out, or stayed connected past the stop's timeout. The Dispatch is
// stop_unknown. The node is told to retain it, never to release it, and the stop is asked again; the worker's stop
// confirmation then cancels the Task.
func TestAnUnconfirmedStopIsAskedAgainAndNeverReleased(t *testing.T) {
	t.Parallel()

	t.Run("after a lost lease", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		first, stop, worker, task := w.startedWorker()

		require.NoError(t, w.svc.CancelTask(t.Context(), task.ID))
		require.Eventually(t, func() bool { return len(first.snapshot().stops) > 0 }, wait, 5*time.Millisecond)
		require.NoError(t, stop())

		w.clock.advance(orchestration.LeaseDuration + time.Minute)
		reaped, err := w.svc.Reap(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{worker.ID()}, reaped.StopUnknown)

		second := newFakeRunner()
		w.startNode(second, w.token)
		require.Eventually(t, func() bool { return len(second.snapshot().stops) > 0 }, wait, 5*time.Millisecond,
			"the stop is asked again")

		assert.Equal(t, []string{worker.ID()}, second.snapshot().adopted)
		assert.Empty(t, second.snapshot().released, "the worker is never released")
		assert.Equal(t, orchestration.DispatchStopUnknown, w.dispatch(worker.ID()).Status)

		require.NoError(t, second.worker(t).Stopped(t.Context(), nil))
		w.eventually(task.ID, orchestration.TaskCanceled)
	})

	t.Run("after the stop's timeout while connected", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		r, _, worker, task := w.startedWorker()

		require.NoError(t, w.svc.CancelTask(t.Context(), task.ID))
		require.Eventually(t, func() bool {
			// A lease renewed at or after the stop request is the heartbeat that acknowledged it.
			d := w.dispatch(worker.ID())

			return d.LeaseExpiresAt != nil && d.StopRequestedAt != nil &&
				!d.LeaseExpiresAt.Before(d.StopRequestedAt.Add(orchestration.LeaseDuration))
		}, wait, 5*time.Millisecond, "the node acknowledges the stop")

		asked := len(r.snapshot().stops)

		w.clock.advance(orchestration.StopTimeout + time.Second)
		reaped, err := w.svc.Reap(t.Context())
		require.NoError(t, err)
		require.Equal(t, []string{worker.ID()}, reaped.StopUnknown)

		require.Eventually(t, func() bool {
			d := w.dispatch(worker.ID())

			return d.LeaseExpiresAt != nil && len(r.snapshot().stops) > asked
		}, wait, 5*time.Millisecond, "the node says hello again, keeps the Dispatch and is asked to stop again")

		assert.Empty(t, r.snapshot().released, "the worker is never released")
		assert.Equal(t, orchestration.DispatchStopUnknown, w.dispatch(worker.ID()).Status)
		assert.Equal(t, 1, w.heldEpoch(worker.ID()))

		require.NoError(t, worker.Stopped(t.Context(), nil))
		w.eventually(task.ID, orchestration.TaskCanceled)
	})
}

// Scenario (issue #1548): the loop guard stops a worker that repeats the same error, and the stop is not confirmed
// before the lease runs out. Once the node comes back and confirms it, the Dispatch ends failed with the loop guard's
// reason, and the Task is retried as after any failure.
func TestALoopGuardStopThatWasNotConfirmedKeepsItsReason(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first, stop, worker, task := w.startedWorker()
	d := w.dispatch(worker.ID())

	items := make([]orchestration.Item, 0, 6)
	for i := range 3 {
		call := fmt.Sprintf("call_%d", i)
		items = append(items,
			orchestration.Item{
				Seq: int64(2*i + 1), Kind: orchestration.ItemToolCall, CallID: call, Tool: "Bash",
				Input: json.RawMessage(`{"command":"make test"}`),
			},
			orchestration.Item{
				Seq: int64(2*i + 2), Kind: orchestration.ItemToolResult, CallID: call, Text: "no rule to make target",
				Failed: true,
			})
	}

	_, err := w.svc.AddItems(t.Context(), d.NodeID, d.ID, items)
	require.NoError(t, err)

	reason := w.dispatch(d.ID).StalledReason
	require.NotEmpty(t, reason, "the loop guard stops the worker")
	require.Eventually(t, func() bool { return len(first.snapshot().stops) > 0 }, wait, 5*time.Millisecond)
	require.NoError(t, stop())

	w.clock.advance(orchestration.LeaseDuration + time.Minute)
	reaped, err := w.svc.Reap(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{d.ID}, reaped.StopUnknown)

	second := newFakeRunner()
	w.startNode(second, w.token)
	require.Eventually(t, func() bool { return len(second.snapshot().stops) > 0 }, wait, 5*time.Millisecond)
	assert.Empty(t, second.snapshot().released)

	require.NoError(t, second.worker(t).Stopped(t.Context(), nil))
	w.eventually(task.ID, orchestration.TaskReady)

	ended := w.dispatch(d.ID)
	assert.Equal(t, orchestration.DispatchFailed, ended.Status)
	assert.Equal(t, orchestration.FailureWorkerError, ended.FailureClass)
	require.NotNil(t, ended.Result)
	assert.Equal(t, reason, ended.Result.Summary)
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()

	raw, err := json.Marshal(v)
	require.NoError(t, err)

	return raw
}
