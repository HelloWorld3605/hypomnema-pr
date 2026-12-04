package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1941): reattaching a Dispatch after a lost lease is a
// transport recovery, not semantic progress, so progress_at stays at the last
// real progress and stall detection is not masked across reconnects.
func TestReattachPreservesProgressAt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)
	initialProgress := w.dispatchOf(d.ID).ProgressAt
	require.NotNil(t, initialProgress)

	w.advance(10 * time.Minute)
	require.Equal(t, []string{d.ID}, w.reap().Unknown)

	acc, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.NoError(t, err)
	assert.Equal(t, 2, acc.Epoch)

	got := w.dispatchOf(d.ID)
	require.NotNil(t, got.ProgressAt)
	assert.Equal(t, *initialProgress, *got.ProgressAt, "reattach must not reset progress_at")

	c.Epoch = acc.Epoch
	for rem := StallAfter - 10*time.Minute; rem > 0; rem -= time.Minute {
		w.advance(time.Minute)
		w.heartbeat(c)
	}

	r := w.reap()
	assert.Contains(t, r.Escalations, Escalation{Kind: EscalationStalled, DispatchID: d.ID, NodeID: w.node.ID})
}

// Scenario (issue #1941): a Dispatch may reattach at most MaxReattaches times;
// a further disconnect refuses direct reattach and settles/releases it on
// NodeConnect instead of looping across epochs forever.
func TestNodeConnectSettlesAndReleasesAfterMaxReattaches(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	for i := range MaxReattaches {
		w.loseLease()
		disp := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch})
		require.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionReattach}}, disp, "reattach #%d", i+1)

		acc, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
		require.NoError(t, err)
		c.Epoch = acc.Epoch
	}

	require.Equal(t, 1+MaxReattaches, c.Epoch)
	w.loseLease()

	_, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.ErrorIs(t, err, ErrConflict, "direct reattach past MaxReattaches is refused")

	disp := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRelease}}, disp)

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchFailed, got.Status)
	assert.Equal(t, FailureLost, got.FailureClass)
	require.NotNil(t, got.Result)
	assert.Equal(t, summaryReattachLimit, got.Result.Summary)
	assert.Equal(t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Equal(t, 1, w.task(task.ID).FailureCount)
}

// Scenario (issue #1941): an unknown Dispatch whose last semantic progress is
// older than ZombieNoProgressAfter is refused reattach and released on
// NodeConnect.
func TestNodeConnectSettlesAndReleasesZombieNoProgress(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	for elapsed := time.Duration(0); elapsed < ZombieNoProgressAfter-LeaseDuration; elapsed += time.Minute {
		w.advance(time.Minute)
		w.heartbeat(c)
	}

	// Losing the lease now puts the Dispatch in unknown at >= ZombieNoProgressAfter since progress_at.
	w.advance(LeaseDuration)
	require.Equal(t, []string{d.ID}, w.reap().Unknown)

	_, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.ErrorIs(t, err, ErrConflict, "direct reattach of a no-progress zombie is refused")

	disp := w.connect([]string{d.ID}, Claim{DispatchID: d.ID, Epoch: c.Epoch})
	assert.Equal(t, []Disposition{{DispatchID: d.ID, Kind: DispositionRelease}}, disp)

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchFailed, got.Status)
	assert.Equal(t, FailureLost, got.FailureClass)
	require.NotNil(t, got.Result)
	assert.Equal(t, summaryZombieNoProgress, got.Result.Summary)
	assert.Equal(t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)
}

// Scenario (issue #1941): an unknown Dispatch whose node never recovers is
// reaped as lost once UnknownTimeout elapses.
func TestReapSettlesUnknownDispatchAfterUnknownTimeout(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, _ := w.start(task.ID)
	w.loseLease()

	w.advance(UnknownTimeout - time.Second)
	r := w.reap()
	assert.Empty(t, r.Lost)
	assert.Equal(t, DispatchUnknown, w.dispatchOf(d.ID).Status)

	w.advance(time.Second)
	r = w.reap()
	assert.Equal(t, []string{d.ID}, r.Lost)

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchFailed, got.Status)
	assert.Equal(t, FailureLost, got.FailureClass)
	require.NotNil(t, got.Result)
	assert.Equal(t, summaryUnknownTimeout, got.Result.Summary)
	assert.Equal(t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Equal(t, 1, w.task(task.ID).FailureCount)
}

// Scenario (issue #1941): a running Dispatch with zero semantic progress past
// ZombieNoProgressAfter is reaped as lost even while heartbeating, whereas a
// Dispatch waiting on an owner question or making periodic tool progress stays
// running.
func TestReapSettlesRunningZombieWithoutProgressButRespectsWaiting(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "wedged", Profile: "implementer", Spec: "wedged"},
		NewTask{Ref: "waiting", Profile: "implementer", Spec: "waiting"},
		NewTask{Ref: "active", Profile: "implementer", Spec: "active"},
	)

	wedged, cw := w.start(tasks[0].ID)
	waiting, cq := w.start(tasks[1].ID)
	active, ca := w.start(tasks[2].ID)

	w.ask(cq, libraryChoice(AddressOwner))

	half := ZombieNoProgressAfter / 2
	for elapsed := time.Duration(0); elapsed < ZombieNoProgressAfter; elapsed += time.Minute {
		w.advance(time.Minute)
		w.heartbeat(cw)
		w.heartbeat(cq)
		w.heartbeat(ca)

		if elapsed+time.Minute == half {
			w.tools(active, working("go test ./..."))
		}
	}

	r := w.reap()
	assert.Equal(t, []string{wedged.ID}, r.Lost)

	gotWedged := w.dispatchOf(wedged.ID)
	assert.Equal(t, DispatchFailed, gotWedged.Status)
	assert.Equal(t, FailureLost, gotWedged.FailureClass)
	require.NotNil(t, gotWedged.Result)
	assert.Equal(t, summaryZombieNoProgress, gotWedged.Result.Summary)
	assert.Equal(t, CloseInterrupted, w.conversation(wedged.ConversationID).CloseReason)

	assert.Equal(t, DispatchRunning, w.dispatchOf(waiting.ID).Status, "waiting on owner question is not a zombie")
	assert.Equal(t, DispatchRunning, w.dispatchOf(active.ID).Status, "worker with recent tool progress is not a zombie")
}
