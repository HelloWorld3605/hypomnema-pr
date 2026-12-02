package orchestration

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// When a node may let a worker go (issues #1546, #1548 stop_unknown, #1553 item 1): a reattach repeated after its
// answer was lost gets the same answer, a claim one epoch behind a taken reattach is told to reattach, a stop that
// was not confirmed stays the node's and is asked again, and an ask repeated after a reattach finds its question.

// reattachedEvents counts the events that say d was reattached.
func (w *world) reattachedEvents(d Dispatch) int {
	w.t.Helper()

	page, err := w.s.ListEvents(w.t.Context(), 0, EventFilter{TaskID: d.TaskID}, EventPageMax)
	require.NoError(w.t, err)

	n := 0

	for _, e := range page.Events {
		var p map[string]any
		require.NoError(w.t, json.Unmarshal(e.Payload, &p))

		if e.DispatchID == d.ID && p["reattached"] == true {
			n++
		}
	}

	return n
}

// lease is when the lease of d runs out; the zero time when it has none.
func (w *world) lease(d Dispatch) time.Time {
	w.t.Helper()

	if at := w.dispatchOf(d.ID).LeaseExpiresAt; at != nil {
		return *at
	}

	return time.Time{}
}

// trimReceipts drops every receipt the count trim may drop, as if ReceiptKeep newer calls had come since.
func (w *world) trimReceipts() {
	w.t.Helper()

	_, err := store.New(w.db).TrimReceipts(w.t.Context(), 0)
	require.NoError(w.t, err)
}

// lostReattach runs a Dispatch for each Task, lets their leases run out, and has the node's reattach of each taken:
// the control plane holds them running at epoch 2, and the node, which never read the answers, still holds epoch 1.
// It returns the Dispatches and the node's reattaches as they were sent.
func (w *world) lostReattach(taskIDs ...string) ([]Dispatch, []NodeCall) {
	w.t.Helper()

	ds := make([]Dispatch, 0, len(taskIDs))
	calls := make([]NodeCall, 0, len(taskIDs))

	for _, id := range taskIDs {
		d, c := w.start(id)
		ds, calls = append(ds, d), append(calls, w.again(c))
	}

	w.loseLease()

	for _, c := range calls {
		acc, err := w.s.ReattachDispatch(w.t.Context(), c, "pid:42@1")
		require.NoError(w.t, err)
		require.Equal(w.t, 2, acc.Epoch)
	}

	return ds, calls
}

// Scenario (issue #1546, D1): the node's reattach was taken and its answer lost. The same reattach sent again gets
// the same answer, with its receipt, under a new request id, and after its receipt was trimmed; the epoch moves once
// and one event says so. Another process is refused, and so is any reattach once the Dispatch settled.
func TestARepeatedReattachGetsTheSameAnswer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	ds, calls := w.lostReattach(task.ID)
	d, reattach := ds[0], calls[0]

	again, err := w.s.ReattachDispatch(t.Context(), reattach, "pid:42@1")
	require.NoError(t, err)
	assert.Equal(t, 2, again.Epoch, "with its receipt")

	w.advance(time.Minute)

	renamed, err := w.s.ReattachDispatch(t.Context(), w.again(reattach), "pid:42@1")
	require.NoError(t, err, "under a new request id")
	assert.Equal(t, 2, renamed.Epoch)
	assert.Equal(t, "sess_1", renamed.CLISessionRef)
	assert.Equal(t, w.clock.now.Add(LeaseDuration), w.lease(d), "the lease is renewed")

	w.trimReceipts()

	trimmed, err := w.s.ReattachDispatch(t.Context(), reattach, "pid:42@1")
	require.NoError(t, err, "after its receipt was trimmed")
	assert.Equal(t, 2, trimmed.Epoch)

	_, err = w.s.ReattachDispatch(t.Context(), w.again(reattach), "pid:99@7")
	require.ErrorIs(t, err, ErrConflict, "another process is never taken for this one")

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchRunning, got.Status)
	assert.Equal(t, 2, got.Epoch, "the epoch moved once")
	assert.Equal(t, 1, w.reattachedEvents(d), "one reattach is told")

	c := reattach
	c.Epoch = 2
	require.NoError(t, w.finish(c, success("done")))

	_, err = w.s.ReattachDispatch(t.Context(), w.again(reattach), "pid:42@1")
	require.ErrorIs(t, err, ErrConflict, "a settled Dispatch is not reattached")
}

// Scenario (issue #1546, D1): a node of a release before #1498 queued two reattaches, and both are sent at once. The
// epoch moves once, both get it, and one event says so.
func TestTwoConcurrentReattachesRaiseTheEpochOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)
	w.loseLease()

	calls := []NodeCall{w.again(c), w.again(c)}
	epochs := make([]int, len(calls))
	errs := make([]error, len(calls))

	var wg sync.WaitGroup
	for i, call := range calls {
		wg.Go(func() {
			acc, err := w.s.ReattachDispatch(t.Context(), call, "pid:42@1")
			epochs[i], errs[i] = acc.Epoch, err
		})
	}
	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}

	assert.Equal(t, []int{2, 2}, epochs)
	assert.Equal(t, 2, w.dispatchOf(d.ID).Epoch)
	assert.Equal(t, 1, w.reattachedEvents(d))
}

// Scenario (issue #1546, D2): the node restarted before it read its reattach's answer, so it claims the epoch before
// the one taken. It is told to reattach, with its lease renewed, whether the Dispatch runs or is being stopped; a
// claim two epochs behind or one ahead is released.
func TestAClaimOneEpochBehindATakenReattachIsToldToReattach(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(specs(2)...)
	ds, _ := w.lostReattach(tasks[0].ID, tasks[1].ID)
	running, stopping := ds[0], ds[1]
	require.NoError(t, w.s.CancelTask(t.Context(), tasks[1].ID))
	require.Equal(t, DispatchStopping, w.dispatchOf(stopping.ID).Status)

	w.advance(time.Minute)

	got := w.connect([]string{running.ID, stopping.ID},
		Claim{DispatchID: running.ID, Epoch: 1}, Claim{DispatchID: stopping.ID, Epoch: 1})
	assert.Equal(t, []Disposition{
		{DispatchID: running.ID, Kind: DispositionReattach},
		{DispatchID: stopping.ID, Kind: DispositionReattach},
	}, got)
	assert.Equal(t, w.clock.now.Add(LeaseDuration), w.lease(running), "the lease is renewed")
	assert.Equal(t, DispatchRunning, w.dispatchOf(running.ID).Status)
	assert.Equal(t, DispatchStopping, w.dispatchOf(stopping.ID).Status)

	got = w.connect([]string{running.ID}, Claim{DispatchID: running.ID, Epoch: 0}, Claim{DispatchID: running.ID, Epoch: 3})
	assert.Equal(t, []Disposition{
		{DispatchID: running.ID, Kind: DispositionRelease},
		{DispatchID: running.ID, Kind: DispositionRelease},
	}, got, "two behind or ahead")
}

// stopUnknown is a running Dispatch whose stop the node acknowledged and never confirmed.
func (w *world) stopUnknown(taskID string) (Dispatch, NodeCall) {
	w.t.Helper()

	d, c := w.start(taskID)
	require.NoError(w.t, w.s.CancelTask(w.t.Context(), taskID))
	require.True(w.t, w.heartbeat(c).StopRequested)

	w.advance(StopTimeout)
	require.Equal(w.t, []string{d.ID}, w.reap().StopUnknown)

	return d, c
}

// Scenario (issue #1548, D3′): a stop was not confirmed in time while the node stayed connected. Its next heartbeat
// is refused, so the node says hello again; it is told to retain the Dispatch at the same epoch, never to release it,
// and each heartbeat after renews the lease and asks for the stop again. A lease that runs out leaves it as it is,
// and the node's stop confirmation, at the same epoch, cancels the Task.
func TestAnUnconfirmedStopStaysTheNodesAndIsAskedAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.stopUnknown(task.ID)

	_, err := w.s.Heartbeat(t.Context(), w.again(c))
	require.ErrorIs(t, err, ErrConflict, "the first heartbeat after the flip is refused")

	got := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: 1})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRetain}}, got)

	w.advance(LeaseDuration / 2)
	b := w.heartbeat(c)
	assert.True(t, b.StopRequested, "the stop is asked again")
	assert.Equal(t, w.clock.now.Add(LeaseDuration), b.LeaseExpiresAt)

	w.advance(2 * LeaseDuration)
	r := w.reap()
	assert.Empty(t, r.Unknown)
	assert.Empty(t, r.StopUnknown)

	got = w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: 1})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRetain}}, got)

	stale := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: 0})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRelease}}, stale, "another epoch")

	got1 := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchStopUnknown, got1.Status)
	assert.Equal(t, 1, got1.Epoch, "no epoch change")
	assert.Equal(t, TaskBlocked, w.task(task.ID).Status)

	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	assert.Equal(t, DispatchCanceled, w.dispatchOf(d.ID).Status)
	assert.Equal(t, TaskCanceled, w.task(task.ID).Status)
}

// Scenario (issue #1548, D3′): the node was away when its stop's lease ran out. When it comes back the Dispatch is
// retained, not reattached, and the node's exit report, which is not proof the worker stopped, settles nothing; its
// stop confirmation cancels the Task.
func TestAStopWhoseLeaseRanOutIsRetained(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)
	require.NoError(t, w.s.CancelTask(t.Context(), task.ID))

	r := w.loseLease()
	require.Equal(t, []string{d.ID}, r.StopUnknown)
	assert.Equal(t, UnknownLeaseLost, w.dispatchOf(d.ID).UnknownCause)

	got := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: 1})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRetain}}, got)
	assert.True(t, w.heartbeat(c).StopRequested)

	_, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.ErrorIs(t, err, ErrConflict, "a stop is never turned back into a run")

	require.ErrorIs(t, w.s.ReportExited(t.Context(), w.again(c)), ErrConflict,
		"an exit from a node that does not confirm its exits is not a confirmed stop")
	assert.Equal(t, DispatchStopUnknown, w.dispatchOf(d.ID).Status)

	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	assert.Equal(t, TaskCanceled, w.task(task.ID).Status)
}

// Scenario (issue #1548, D2 row 2): a stop whose worker never started becomes stop_unknown. There is no process to
// keep, so the node is told to release it, the Dispatch ends start_failed and the cancel asked for cancels the Task.
func TestAnUnconfirmedStopWithoutAProcessIsReleased(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d := w.dispatch(task.ID)
	w.accept(d)
	require.NoError(t, w.s.CancelTask(t.Context(), task.ID))
	require.Equal(t, []string{d.ID}, w.loseLease().StopUnknown)

	got := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: 1})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRelease}}, got)
	assert.Equal(t, DispatchFailed, w.dispatchOf(d.ID).Status)
	assert.Equal(t, FailureStartFailed, w.dispatchOf(d.ID).FailureClass)
	assert.Equal(t, TaskCanceled, w.task(task.ID).Status)
}

// Scenario (issue #1553 item 1, Q3): the worker's question was kept at epoch 1, the node lost its answer, and the
// reattach moved the Dispatch on. The node sends the same ask, with the same report id, at the new epoch: it gets the
// question kept, and no second one is opened.
func TestAnAskRepeatedAfterAReattachFindsItsQuestion(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	ask := w.again(c)
	kept, err := w.s.AskQuestion(t.Context(), ask, libraryChoice(AddressOwner))
	require.NoError(t, err)

	w.loseLease()
	acc, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.NoError(t, err)

	ask.Epoch = acc.Epoch
	again, err := w.s.AskQuestion(t.Context(), ask, libraryChoice(AddressOwner))
	require.NoError(t, err)
	assert.Equal(t, kept, again)

	_, err = w.s.AskQuestion(t.Context(), ask, libraryChoice(AddressCoordinator))
	require.ErrorIs(t, err, ErrConflict, "another question under the same report id")

	open, err := w.s.ListQuestions(t.Context(), QuestionFilter{DispatchID: d.ID})
	require.NoError(t, err)
	assert.Len(t, open, 1)
}

// Scenario (issue #1553 item 1, Q3): once the Dispatch settled, the ask's report is refused, even repeated as it was.
func TestAnAskRepeatedAfterItsDispatchSettledIsRefused(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	_, c := w.start(task.ID)

	ask := w.again(c)
	_, err := w.s.AskQuestion(t.Context(), ask, libraryChoice(AddressOwner))
	require.NoError(t, err)

	require.NoError(t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: "gave up"}}))

	_, err = w.s.AskQuestion(t.Context(), ask, libraryChoice(AddressOwner))
	require.ErrorIs(t, err, ErrConflict)
}

// Scenario (issue #1553 item 1, Q3): an ask's receipt outlives the count trim, which drops every other receipt, so
// the ask repeated after it still finds its question.
func TestAnAskReceiptSurvivesTheCountTrim(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	_, c := w.start(task.ID)

	ask := w.again(c)
	kept, err := w.s.AskQuestion(t.Context(), ask, libraryChoice(AddressOwner))
	require.NoError(t, err)
	w.heartbeat(c)

	w.trimReceipts()

	again, err := w.s.AskQuestion(t.Context(), ask, libraryChoice(AddressOwner))
	require.NoError(t, err)
	assert.Equal(t, kept, again)
}

// Scenario (issue #1548, the owner's command): a stop that cannot be confirmed keeps its Task blocked until the
// owner ends it. Ending it cancels the Dispatch and the Task, whether the owner's cancel or the loop guard asked for
// the stop, and the Task is never tried again: no failure is counted, and no second worker is placed. The node's
// claim is released after, and its late confirmation is harmless. A Dispatch in any other status is not ended this
// way.
func TestTheOwnerEndsAnUnconfirmedStopAsCanceled(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(specs(3)...)

	canceled, c := w.stopUnknown(tasks[0].ID)

	looping, _ := w.start(tasks[1].ID)
	w.tools(looping, failing("make test", "no rule"), failing("make test", "no rule"), failing("make test", "no rule"))
	require.Equal(t, DispatchStopping, w.dispatchOf(looping.ID).Status)
	w.advance(LeaseDuration)
	require.Equal(t, []string{looping.ID}, w.reap().StopUnknown)

	running, _ := w.start(tasks[2].ID)
	require.ErrorIs(t, w.s.EndUnconfirmedStop(t.Context(), tasks[2].ID), ErrConflict, "a running worker")
	require.NoError(t, w.s.CancelTask(t.Context(), tasks[2].ID))
	require.ErrorIs(t, w.s.EndUnconfirmedStop(t.Context(), tasks[2].ID), ErrConflict, "a stop still in time")
	w.loseLease()
	require.Equal(t, DispatchStopUnknown, w.dispatchOf(running.ID).Status)

	for _, d := range []Dispatch{canceled, looping} {
		require.NoError(t, w.s.EndUnconfirmedStop(t.Context(), d.TaskID))

		ended := w.dispatchOf(d.ID)
		assert.Equal(t, DispatchCanceled, ended.Status)
		require.NotNil(t, ended.Result)
		assert.Equal(t, summaryStopEnded, ended.Result.Summary)
		assert.Equal(t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)

		task := w.task(d.TaskID)
		assert.Equal(t, TaskCanceled, task.Status)
		assert.Equal(t, 0, task.FailureCount, "not counted, so never retried")
	}

	require.ErrorIs(t, w.s.EndUnconfirmedStop(t.Context(), tasks[0].ID), ErrConflict, "already ended")
	require.ErrorIs(t, w.s.EndUnconfirmedStop(t.Context(), "tsk_gone"), ErrNotFound)

	w.advance(BackoffMax)
	s, err := w.s.Schedule(t.Context())
	require.NoError(t, err)
	assert.Empty(t, s.Created, "no second worker is placed")

	got := w.connect([]string{canceled.ID, running.ID},
		Claim{DispatchID: canceled.ID, Epoch: 1}, Claim{DispatchID: running.ID, Epoch: 1})
	assert.Equal(t, []Disposition{
		{DispatchID: canceled.ID, Kind: DispositionRelease},
		{DispatchID: running.ID, Kind: DispositionRetain},
	}, got)
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)), "a late confirmation is harmless")
	assert.Equal(t, DispatchStopUnknown, w.dispatchOf(running.ID).Status, "only the owner's word ends a stop")
}

// Scenario (issue #1546, D1; review round 1 of PR #1708): the node's reattach raised the epoch from 1 to 2, its answer
// was lost, and the node stayed away past another lease, so the reaper made the Dispatch unknown at epoch 2. The node
// then sends the same reattach again, with its receipt or under the same report id after the receipt expired. The
// answer it gets is true: the Dispatch runs again at epoch 2 with a lease before it is told so, its Task runs, and a
// question asked right after is taken. Another process is still refused, and so is the repeat once the Dispatch
// settled.
func TestARepeatedReattachAfterAnotherLostLeaseRestoresTheDispatch(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		receipt bool
	}{
		{name: "with its receipt", receipt: true},
		{name: "the same report id after its receipt expired", receipt: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
			ds, calls := w.lostReattach(task.ID)
			d, reattach := ds[0], calls[0]

			w.advance(time.Minute)
			require.Equal(t, []string{d.ID}, w.loseLease().Unknown, "the node stays away past the lease")
			require.Equal(t, DispatchUnknown, w.dispatchOf(d.ID).Status)

			if !tc.receipt {
				_, err := store.New(w.db).DeleteReceiptsBefore(t.Context(), w.clock.now.UnixMilli()+1)
				require.NoError(t, err)
			}

			_, err := w.s.ReattachDispatch(t.Context(), w.again(reattach), "pid:99@7")
			require.ErrorIs(t, err, ErrConflict, "another process is never taken for this one")

			acc, err := w.s.ReattachDispatch(t.Context(), reattach, "pid:42@1")
			require.NoError(t, err)
			assert.Equal(t, 2, acc.Epoch)

			got := w.dispatchOf(d.ID)
			assert.Equal(t, DispatchRunning, got.Status, "the answer is true when it is given")
			assert.Equal(t, 2, got.Epoch)
			assert.Equal(t, w.clock.now.Add(LeaseDuration), w.lease(d))
			assert.Equal(t, TaskRunning, w.task(task.ID).Status)

			c := reattach
			c.Epoch = acc.Epoch
			w.ask(c, libraryChoice(AddressOwner))
			w.heartbeat(c)

			require.NoError(t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: "gave up"}}))
			_, err = w.s.ReattachDispatch(t.Context(), reattach, "pid:42@1")
			require.ErrorIs(t, err, ErrConflict, "a settled Dispatch is not reattached, receipt or not")
		})
	}
}
