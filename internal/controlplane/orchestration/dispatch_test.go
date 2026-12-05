package orchestration

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The Dispatch tests are a table of scenarios in the style of Omnigent's
// docs/network-resilience.md: each one names a failure of the node, the
// network or the worker and what must follow. They run on real SQLite with a
// fake clock.

// world is one database, one Run and the calls of one node, which has Claude
// Code; the implementer runs it through the model gateway, as every Claude
// Code worker does (issue #381).
type world struct {
	t     *testing.T
	s     *Service
	db    *sql.DB
	clock *fakeClock
	run   Run
	reqs  int
	node  Node
	// held is the account node_a holds, in a world from newAccountWorld.
	held Account
}

// worldGateway is the world's model gateway: the seeded provider, offering
// only the Claude models its scenarios name.
const worldGateway = "name: model-gateway\nkind: model_gateway\nmodels: [claude-opus-5-5, claude-sonnet-5-5]\n"

func newWorld(t *testing.T) *world {
	t.Helper()

	w := newSeedWorld(t)

	_, err := w.s.Profiles().ApplyProvider(t.Context(), "", worldGateway)
	require.NoError(t, err)

	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: claude\nmodel: {provider: model-gateway}\n")
	require.NoError(t, err)

	return w
}

// newSeedWorld is a world whose providers and profiles are the starting set
// as the migrations seed it, the model gateway's included (issue #462).
func newSeedWorld(t *testing.T) *world {
	t.Helper()

	s, db, clock := newTestService(t)
	w := &world{t: t, s: s, db: db, clock: clock}
	// The node says no size, so its cap of 4 is what limits it (issue #731), the number the older scenarios meet.
	w.node = w.addNode("node_a", 4, "claude")

	w.run = newRun(t, s)

	return w
}

// addNode registers a node that has connected with the given CLIs.
func (w *world) addNode(name string, limit int, runtimes ...string) Node {
	w.t.Helper()

	n, _, err := w.s.AddNode(w.t.Context(), name, limit)
	require.NoError(w.t, err)

	infos := make([]RuntimeInfo, 0, len(runtimes))
	for _, r := range runtimes {
		infos = append(infos, RuntimeInfo{Runtime: r, Path: "/usr/local/bin/" + r, Version: "1.0.0"})
	}

	require.NoError(w.t, w.s.NodeHello(w.t.Context(), n.ID, Hello{WorktreeRoot: "/srv/wt", Runtimes: infos}))

	return n
}

func (w *world) addAccount(runtime, label string) Account {
	w.t.Helper()

	a, err := w.s.AddAccount(w.t.Context(), runtime, label)
	require.NoError(w.t, err)

	return a
}

// gatewayAccount is an account of the runtime logged in on the control plane, for the gateway to serve a
// subscription under (issue #549).
func (w *world) gatewayAccount(runtime string) {
	w.t.Helper()

	require.NoError(w.t, store.New(w.db).InsertLoginAccount(w.t.Context(), store.InsertLoginAccountParams{
		ID: "acc_gateway_" + runtime, Runtime: runtime, Label: runtime + " on the control plane",
		SecretRef: sql.NullString{String: "vault:" + runtime, Valid: true}, Now: 1,
	}))
}

// alive is a node heartbeat at the current time.
func (w *world) alive(n Node) { require.NoError(w.t, w.s.NodeHeartbeat(w.t.Context(), n.ID)) }

// create is CreateDispatch while the world's node is connected.
func (w *world) create(taskID string, spec DispatchSpec) (Dispatch, error) {
	w.alive(w.node)

	return w.s.CreateDispatch(w.t.Context(), taskID, spec)
}

func (w *world) tasks(nts ...NewTask) []Task {
	w.t.Helper()

	tasks, err := w.s.CreateTasks(w.t.Context(), w.run.ID, nts)
	require.NoError(w.t, err)

	return tasks
}

func (w *world) statuses() map[string]string { return statuses(w.t, w.s, w.run.ID) }

func (w *world) task(id string) Task {
	w.t.Helper()

	task, err := w.s.GetTask(w.t.Context(), id)
	require.NoError(w.t, err)

	return task
}

func (w *world) dispatchOf(id string) Dispatch {
	w.t.Helper()

	d, err := w.s.GetDispatch(w.t.Context(), id)
	require.NoError(w.t, err)

	return d
}

func (w *world) conversation(id string) Conversation {
	w.t.Helper()

	c, err := w.s.GetConversation(w.t.Context(), id)
	require.NoError(w.t, err)

	return c
}

func (w *world) spec() DispatchSpec {
	if w.held.ID != "" {
		return DispatchSpec{NodeID: w.node.ID, Worktree: "/srv/wt/a", Runtime: "codex", AccountRef: w.held.ID}
	}

	return DispatchSpec{NodeID: w.node.ID, Worktree: "/srv/wt/a", Runtime: "claude",
		AccountRef: profilestore.GatewayAccountRef}
}

func (w *world) advance(d time.Duration) { w.clock.now = w.clock.now.Add(d) }

// call is a node call about d at the given epoch, with a fresh request id.
func (w *world) call(d Dispatch, epoch int) NodeCall {
	w.reqs++

	return NodeCall{NodeID: d.NodeID, DispatchID: d.ID, Epoch: epoch, RequestID: fmt.Sprintf("req_%d", w.reqs)}
}

// again is the same call with a fresh request id.
func (w *world) again(c NodeCall) NodeCall {
	w.reqs++
	c.RequestID = fmt.Sprintf("req_%d", w.reqs)

	return c
}

func (w *world) dispatch(taskID string) Dispatch {
	w.t.Helper()

	d, err := w.create(taskID, w.spec())
	require.NoError(w.t, err)

	return d
}

func (w *world) accept(d Dispatch) NodeCall {
	w.t.Helper()

	c := w.call(d, 0)
	acc, err := w.s.AcceptDispatch(w.t.Context(), c)
	require.NoError(w.t, err)
	c.Epoch = acc.Epoch

	return c
}

// start creates a Dispatch for the Task and runs it up to running.
func (w *world) start(taskID string) (Dispatch, NodeCall) {
	w.t.Helper()

	d := w.dispatch(taskID)
	c := w.accept(d)
	require.NoError(w.t, w.s.ReportStarted(w.t.Context(), w.again(c), "pid:42@1", "sess_1"))

	return d, c
}

func (w *world) heartbeat(c NodeCall) Beat {
	w.t.Helper()

	b, err := w.s.Heartbeat(w.t.Context(), w.again(c))
	require.NoError(w.t, err)

	return b
}

func (w *world) finish(c NodeCall, o Outcome) error {
	return w.s.ReportFinished(w.t.Context(), w.again(c), o)
}

func (w *world) succeed(taskID, summary string) {
	w.t.Helper()

	_, c := w.start(taskID)
	require.NoError(w.t, w.finish(c, success(summary)))
}

func (w *world) failOnce(taskID string, class FailureClass) Dispatch {
	w.t.Helper()

	d, c := w.start(taskID)
	require.NoError(w.t, w.finish(c, Outcome{Class: class, Result: Result{Summary: "tests failed"}}))

	return d
}

// failForGood fails a Task through the breaker.
func (w *world) failForGood(taskID string) {
	w.t.Helper()

	for range BreakerFailures {
		w.failOnce(taskID, FailureWorkerError)
		w.advance(BackoffMax)
	}
}

// loseLease lets the lease of d run out and runs the reaper.
func (w *world) loseLease() Reaped {
	w.t.Helper()
	w.advance(LeaseDuration)

	return w.reap()
}

func (w *world) reap() Reaped {
	w.t.Helper()

	r, err := w.s.Reap(w.t.Context())
	require.NoError(w.t, err)

	return r
}

func success(summary string) Outcome {
	code := 0

	return Outcome{Result: Result{
		Summary:  summary,
		Evidence: []Evidence{{Kind: "pull_request", Ref: "kl3inIT/second-bite#7"}},
		Exit:     Exit{Kind: "exited", Code: &code},
		Usage:    &Usage{Input: 1200, Output: 300, CacheRead: 9000},
	}}
}

// The Dispatch transition table restated pair by pair; every move that goes
// through a guarded UPDATE built from it accepts exactly the allowed pairs.
func TestEveryDispatchTransitionPair(t *testing.T) {
	t.Parallel()

	allowed := map[[2]DispatchStatus]bool{}
	for _, p := range [][2]DispatchStatus{
		{DispatchQueued, DispatchStarting}, {DispatchQueued, DispatchExpired}, {DispatchQueued, DispatchCanceled},
		{DispatchStarting, DispatchRunning}, {DispatchStarting, DispatchFailed},
		{DispatchStarting, DispatchStopping}, {DispatchStarting, DispatchUnknown},
		{DispatchRunning, DispatchSucceeded}, {DispatchRunning, DispatchFailed},
		{DispatchRunning, DispatchStopping}, {DispatchRunning, DispatchUnknown}, {DispatchRunning, DispatchGated},
		{DispatchStopping, DispatchCanceled}, {DispatchStopping, DispatchFailed},
		{DispatchStopping, DispatchStopUnknown},
		{DispatchUnknown, DispatchRunning}, {DispatchUnknown, DispatchSucceeded}, {DispatchUnknown, DispatchFailed},
		{DispatchUnknown, DispatchCanceled}, {DispatchUnknown, DispatchAbandoned}, {DispatchUnknown, DispatchGated},
		{DispatchStopUnknown, DispatchSucceeded}, {DispatchStopUnknown, DispatchFailed},
		{DispatchStopUnknown, DispatchCanceled}, {DispatchStopUnknown, DispatchAbandoned},
		{DispatchStopUnknown, DispatchGated},
	} {
		allowed[p] = true
	}

	w := newWorld(t)
	guarded := map[DispatchStatus]bool{
		DispatchSucceeded: true, DispatchFailed: true, DispatchCanceled: true, DispatchExpired: true,
		DispatchAbandoned: true, DispatchUnknown: true, DispatchStopUnknown: true, DispatchGated: true,
	}

	for _, from := range dispatchOrder {
		for _, to := range dispatchOrder {
			assert.Equal(t, allowed[[2]DispatchStatus{from, to}], canDispatch(from, to), "%s to %s", from, to)

			if !guarded[to] {
				continue
			}

			task := w.tasks(NewTask{Ref: "x", Profile: "implementer", Spec: fmt.Sprintf("%s-%s", from, to)})[0]
			d := w.dispatch(task.ID)

			unknown := from == DispatchUnknown || from == DispatchStopUnknown
			_, err := w.db.ExecContext(t.Context(),
				"UPDATE dispatches SET status = ?, failure_class = ?, unknown_cause = ? WHERE id = ?", string(from),
				sql.NullString{String: "worker_error", Valid: from == DispatchFailed},
				sql.NullString{String: "lease_lost", Valid: unknown}, d.ID)
			require.NoError(t, err)

			var n int64

			require.NoError(t, w.s.write(t.Context(), func(q *store.Queries, now int64) error {
				if to == DispatchUnknown || to == DispatchStopUnknown {
					n, err = q.MarkUnknown(t.Context(), store.MarkUnknownParams{
						ToStatus: string(to), UnknownCause: nullString("lease_lost"), Now: now, ID: d.ID,
						FromStatuses: dispatchFrom(to),
					})

					return err
				}

				n, err = q.SettleDispatch(t.Context(), store.SettleDispatchParams{
					ToStatus: string(to), FailureClass: nullString(map[bool]string{true: "worker_error"}[to == DispatchFailed]),
					Now: now, ID: d.ID, FromStatuses: dispatchFrom(to),
				})

				return err
			}))
			assert.Equal(t, allowed[[2]DispatchStatus{from, to}], n == 1, "%s to %s", from, to)

			// Free the slot a refused move left held, so the next pair is admitted.
			_, err = w.db.ExecContext(t.Context(),
				"UPDATE dispatches SET status = 'expired', failure_class = NULL, unknown_cause = NULL WHERE id = ?", d.ID)
			require.NoError(t, err)
		}
	}
}

// Scenario: everything works. The node accepts, starts the CLI, renews its
// lease and reports success; the Task succeeds and its dependent is ready.
func TestDispatchRunsToSuccess(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "api", Profile: "implementer", Spec: "api"},
		NewTask{Ref: "review", Profile: "reviewer", Spec: "review", DependsOn: []string{"api"}},
	)

	d := w.dispatch(tasks[0].ID)
	assert.Equal(t, DispatchQueued, d.Status)
	assert.Equal(t, 0, d.Epoch)
	assert.Equal(t, TaskRunning, w.task(tasks[0].ID).Status)

	c := w.accept(d)
	assert.Equal(t, 1, c.Epoch)
	assert.Equal(t, DispatchStarting, w.dispatchOf(d.ID).Status)
	assert.Equal(t, t0.Add(LeaseDuration), *w.dispatchOf(d.ID).LeaseExpiresAt)

	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c), "pid:42@1", "sess_1"))
	assert.Equal(t, DispatchRunning, w.dispatchOf(d.ID).Status)
	assert.Equal(t, "sess_1", w.conversation(d.ConversationID).CLISessionRef)

	w.advance(30 * time.Second)
	beat := w.heartbeat(c)
	assert.Equal(t, t0.Add(30*time.Second+LeaseDuration), beat.LeaseExpiresAt)
	assert.False(t, beat.StopRequested)

	require.NoError(t, w.finish(c, success("added the login endpoint")))

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchSucceeded, got.Status)
	require.NotNil(t, got.Result)
	assert.Equal(t, success("added the login endpoint").Result, *got.Result)
	assert.Nil(t, got.LeaseExpiresAt)
	assert.Equal(t, map[string]string{"api": "succeeded:", "review": "ready:"}, w.statuses())
	assert.Equal(t, "added the login endpoint", w.task(tasks[0].ID).Result)
	assert.Equal(t, ConversationOpen, w.conversation(d.ConversationID).Status)
}

// Scenario: no node takes the Dispatch. An accept one millisecond before the
// queue timeout wins; at the timeout the expiry wins. An expiry does not count
// as a failure, and a Conversation that never started is closed.
func TestAcceptLosesToExpiryAtTheSameInstant(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"})
	late := w.dispatch(tasks[0].ID)
	early := w.dispatch(tasks[1].ID)

	w.advance(QueueTimeout - time.Millisecond)
	w.accept(early)

	w.advance(time.Millisecond)
	_, err := w.s.AcceptDispatch(t.Context(), w.call(late, 0))
	require.ErrorIs(t, err, ErrConflict)

	r := w.reap()
	assert.Equal(t, []string{late.ID}, r.Expired)
	assert.Equal(t, DispatchExpired, w.dispatchOf(late.ID).Status)
	assert.Equal(t, TaskReady, w.task(tasks[0].ID).Status)
	assert.Zero(t, w.task(tasks[0].ID).FailureCount)
	assert.Equal(t, CloseNeverStarted, w.conversation(late.ConversationID).CloseReason)
}

// Scenario: the node goes silent. A heartbeat after the lease ran out renews
// nothing, an old epoch is refused, and the reaper makes the outcome unknown:
// the Task is blocked and no replacement can start.
func TestLostLeaseMakesTheOutcomeUnknown(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	stale := c
	stale.Epoch = 0
	_, err := w.s.Heartbeat(t.Context(), w.again(stale))
	require.ErrorIs(t, err, ErrConflict)

	w.advance(LeaseDuration)
	_, err = w.s.Heartbeat(t.Context(), w.again(c))
	require.ErrorIs(t, err, ErrConflict)
	assert.Equal(t, t0.Add(LeaseDuration), *w.dispatchOf(d.ID).LeaseExpiresAt)

	r := w.reap()
	assert.Equal(t, []string{d.ID}, r.Unknown)

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchUnknown, got.Status)
	assert.Equal(t, UnknownLeaseLost, got.UnknownCause)
	assert.Equal(t, "blocked:dispatch_unknown", w.statuses()["a"])

	_, err = w.create(task.ID, w.spec())
	require.ErrorIs(t, err, ErrConflict)
}

// Scenario: the network drops but the worker finishes. Its report, from the
// epoch it was given, settles the unknown Dispatch first-hand: the Task
// succeeds and the Conversation stays open.
func TestSameEpochReportSettlesAnUnknownDispatch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)
	w.loseLease()

	stale := c
	stale.Epoch = 0
	require.ErrorIs(t, w.finish(stale, success("done")), ErrConflict)

	require.NoError(t, w.finish(c, success("done")))
	assert.Equal(t, DispatchSucceeded, w.dispatchOf(d.ID).Status)
	assert.Equal(t, TaskSucceeded, w.task(task.ID).Status)
	assert.Equal(t, ConversationOpen, w.conversation(d.ConversationID).Status)
}

// Scenario: a laptop sleeps and wakes. The same node, proving the same
// process and the epoch it held, reattaches and gets a new epoch; the old
// epoch is dead from then on.
func TestReattachRecoversASleepingNode(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)
	w.loseLease()

	_, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:99@7")
	require.ErrorIs(t, err, ErrConflict, "another process")

	other := w.again(c)
	other.NodeID = "nod_other"
	_, err = w.s.ReattachDispatch(t.Context(), other, "pid:42@1")
	require.ErrorIs(t, err, ErrConflict, "another node")

	acc, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.NoError(t, err)
	assert.Equal(t, 2, acc.Epoch)
	assert.Equal(t, "sess_1", acc.CLISessionRef)
	assert.Equal(t, DispatchRunning, w.dispatchOf(d.ID).Status)
	assert.Equal(t, TaskRunning, w.task(task.ID).Status)

	_, err = w.s.Heartbeat(t.Context(), w.again(c))
	require.ErrorIs(t, err, ErrConflict, "the old epoch")

	c.Epoch = acc.Epoch
	w.heartbeat(c)
}

// Scenario: the node came back without the unknown Dispatch, which is settled
// as lost. A later reattach is refused, the Conversation is closed, and the
// next Dispatch opens a new one with the recovery note.
func TestReattachIsRefusedOnceTheOutcomeIsSettled(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)
	w.loseLease()

	w.connect(nil)
	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchFailed, got.Status)
	assert.Equal(t, FailureLost, got.FailureClass)
	assert.Equal(t, CloseInterrupted, w.conversation(d.ConversationID).CloseReason)

	after := w.task(task.ID)
	assert.Equal(t, TaskReady, after.Status)
	assert.Equal(t, 1, after.FailureCount)
	assert.Equal(t, w.clock.now.Add(BackoffBase), *after.NotBefore)

	_, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.ErrorIs(t, err, ErrConflict)

	w.advance(BackoffBase)
	_, err = w.create(task.ID, DispatchSpec{Continue: true})
	require.ErrorIs(t, err, ErrConflict, "a closed conversation is not continued")

	next := w.dispatch(task.ID)
	assert.True(t, next.Recovery)
	assert.NotEqual(t, d.ConversationID, next.ConversationID)
	require.NoError(t, w.s.DeclineLowDisk(t.Context(), w.call(next, 0), w.diskSample(0)))
	conv := next.ConversationID
	assert.Equal(t, ConversationOpen, w.conversation(conv).Status)
	require.NoError(t, w.s.NodeDisk(t.Context(), w.node.ID, w.diskSample(testDiskFloor)))
	next, err = w.create(task.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	assert.Equal(t, conv, next.ConversationID, "the declined recovery keeps the replacement Conversation")

	acc, err := w.s.AcceptDispatch(t.Context(), w.call(next, 0))
	require.NoError(t, err)
	assert.True(t, acc.Recovery)
	assert.Empty(t, acc.CLISessionRef)
}

// Scenario: the worker process dies without a word. That is unknown, never a
// success, and a process that is gone cannot be reattached.
func TestProcessThatExitsWithoutAReportIsUnknown(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	require.NoError(t, w.s.ReportExited(t.Context(), w.again(c)))
	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchUnknown, got.Status)
	assert.Equal(t, UnknownExitedUnreported, got.UnknownCause)
	assert.Equal(t, "blocked:dispatch_unknown", w.statuses()["a"])

	_, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.ErrorIs(t, err, ErrConflict)
}

// Scenario: the owner cancels while the worker runs. The Task stays running
// until the node confirms the stop; the confirmation cancels the Task and
// blocks its dependents.
func TestCancelWaitsForTheConfirmedStop(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "reviewer", Spec: "b", DependsOn: []string{"a"}},
	)
	d, c := w.start(tasks[0].ID)

	require.NoError(t, w.s.CancelTask(t.Context(), tasks[0].ID))
	assert.Equal(t, TaskRunning, w.task(tasks[0].ID).Status)
	assert.NotNil(t, w.task(tasks[0].ID).CancelRequestedAt)
	assert.Equal(t, DispatchStopping, w.dispatchOf(d.ID).Status)
	_, err := w.create(tasks[0].ID, w.spec())
	require.ErrorIs(t, err, ErrConflict, "no second worker while the first may push")

	assert.True(t, w.heartbeat(c).StopRequested)

	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	assert.Equal(t, DispatchCanceled, w.dispatchOf(d.ID).Status)
	assert.Equal(t, map[string]string{"a": "canceled:", "b": "blocked:dependency_failed"}, w.statuses())
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)), "a repeat is harmless")
}

// Scenario: the worker exits while it is being stopped. The exit is the
// confirmation of the stop.
func TestExitDuringAStopConfirmsIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "reviewer", Spec: "b", DependsOn: []string{"a"}},
	)
	_, c := w.start(tasks[0].ID)

	require.NoError(t, w.s.CancelTask(t.Context(), tasks[0].ID))
	require.NoError(t, w.s.ReportExited(t.Context(), w.again(c)), "an exit during a stop confirms it")
	assert.Equal(t, map[string]string{"a": "canceled:", "b": "blocked:dependency_failed"}, w.statuses())
}

// Scenario: issue #1496. The worker finishes before the node hears of the
// owner's cancel: the final report, which says the worker ended, confirms the
// stop as an exit does, and the Task ends canceled; the worker's own outcome
// is muted (Orca's workerReportRefusal during a stop). The node's stop
// confirmation that may follow is a harmless repeat.
func TestAFinishDuringAStopConfirmsIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "reviewer", Spec: "b", DependsOn: []string{"a"}},
	)
	d, c := w.start(tasks[0].ID)

	require.NoError(t, w.s.CancelTask(t.Context(), tasks[0].ID))
	require.NoError(t, w.finish(c, success("done anyway")), "a finish during a stop confirms it")

	got := w.dispatchOf(d.ID)
	assert.Equal(t, DispatchCanceled, got.Status)
	assert.Nil(t, got.Result, "a stop in flight mutes the worker's outcome")
	assert.Equal(t, map[string]string{"a": "canceled:", "b": "blocked:dependency_failed"}, w.statuses())
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)), "a later stop confirmation is harmless")
}

// Scenario: the stop is never confirmed, because the worker ignores it or the
// node goes silent. The Dispatch becomes stop_unknown and the Task stays
// blocked; a late confirmation still cancels it.
func TestUnconfirmedStopBecomesStopUnknown(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"})
	ignored, c := w.start(tasks[0].ID)
	silent, _ := w.start(tasks[1].ID)

	require.NoError(t, w.s.CancelRun(t.Context(), w.run.ID))
	w.heartbeat(c)

	w.advance(StopTimeout)
	r := w.reap()
	assert.Equal(t, []string{ignored.ID}, r.StopUnknown)
	assert.Equal(t, UnknownStopTimeout, w.dispatchOf(ignored.ID).UnknownCause)

	w.advance(LeaseDuration)
	r = w.reap()
	assert.Equal(t, []string{silent.ID}, r.StopUnknown)
	assert.Equal(t, UnknownLeaseLost, w.dispatchOf(silent.ID).UnknownCause)
	assert.Equal(t, map[string]string{"a": "blocked:dispatch_unknown", "b": "blocked:dispatch_unknown"}, w.statuses())

	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	assert.Equal(t, TaskCanceled, w.task(tasks[0].ID).Status)
}

// Scenario: a cancel before any node took the Dispatch is immediate.
func TestCancelOfAQueuedDispatchIsImmediate(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d := w.dispatch(task.ID)

	require.NoError(t, w.s.CancelTask(t.Context(), task.ID))
	assert.Equal(t, DispatchCanceled, w.dispatchOf(d.ID).Status)
	assert.Equal(t, TaskCanceled, w.task(task.ID).Status)

	_, err := w.s.AcceptDispatch(t.Context(), w.call(d, 0))
	require.ErrorIs(t, err, ErrConflict)
}

// Scenario: canceling a Run asks every running worker to stop, and cancels
// at once what has no worker.
func TestCancelRunStopsEveryRunningDispatch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "implementer", Spec: "b"},
		NewTask{Ref: "c", Profile: "reviewer", Spec: "c", DependsOn: []string{"a"}},
	)
	da, ca := w.start(tasks[0].ID)
	db, cb := w.start(tasks[1].ID)

	require.NoError(t, w.s.CancelRun(t.Context(), w.run.ID))
	assert.Equal(t, map[string]string{"a": "running:", "b": "running:", "c": "canceled:"}, w.statuses())
	assert.Equal(t, DispatchStopping, w.dispatchOf(da.ID).Status)
	assert.Equal(t, DispatchStopping, w.dispatchOf(db.ID).Status)

	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(ca)))
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(cb)))
	assert.Equal(t, map[string]string{"a": "canceled:", "b": "canceled:", "c": "canceled:"}, w.statuses())
}

// Scenario: the work keeps failing. Each counted failure waits longer before
// the retry; the third fails the Task and blocks its dependents; the owner
// reopens it and the count starts again. A launch that failed never ran.
func TestThirdCountedFailureTripsTheBreaker(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "reviewer", Spec: "b", DependsOn: []string{"a"}},
	)
	a := tasks[0].ID

	w.failOnce(a, FailureWorkerError)
	assert.Equal(t, 1, w.task(a).FailureCount)
	assert.Equal(t, w.clock.now.Add(BackoffBase), *w.task(a).NotBefore)
	_, err := w.create(a, w.spec())
	require.ErrorIs(t, err, ErrConflict, "too early")

	w.advance(BackoffBase)
	d := w.dispatch(a)
	c := w.accept(d)
	require.ErrorIs(t, w.finish(c, success("never ran")), ErrConflict, "nothing ran yet")
	require.NoError(t, w.finish(c, Outcome{Class: FailureStartFailed, Result: Result{Summary: "claude not found"}}))
	assert.Equal(t, 2, w.task(a).FailureCount)
	assert.Equal(t, w.clock.now.Add(2*BackoffBase), *w.task(a).NotBefore)

	w.advance(2 * BackoffBase)
	w.failOnce(a, FailureWorkerError)
	assert.Equal(t, map[string]string{"a": "failed:", "b": "blocked:dependency_failed"}, w.statuses())
	assert.Equal(t, "3 failed attempts; the last: worker_error", w.task(a).Result)

	require.NoError(t, w.s.ReopenTask(t.Context(), a, false))
	assert.Equal(t, map[string]string{"a": "ready:", "b": "pending:"}, w.statuses())
	assert.Zero(t, w.task(a).FailureCount)
	assert.Nil(t, w.task(a).NotBefore)
	assert.Nil(t, w.task(a).FinishedAt)
}

// Scenario: the account hits a rate limit. It is not counted; the Task waits
// for the reset, and the account takes no other Dispatch until then while
// another account still can.
func TestRateLimitIsNotCountedAndCoolsTheAccount(t *testing.T) {
	t.Parallel()

	w, _ := newAccountWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "implementer", Spec: "b"},
		NewTask{Ref: "c", Profile: "implementer", Spec: "c"},
	)
	resets := t0.Add(10 * time.Minute)

	d, c := w.start(tasks[0].ID)
	require.NoError(t, w.finish(c, Outcome{Class: FailureRateLimited, ResetsAt: &resets}))
	assert.Equal(t, FailureRateLimited, w.dispatchOf(d.ID).FailureClass)
	assert.Zero(t, w.task(tasks[0].ID).FailureCount)
	assert.Equal(t, resets, *w.task(tasks[0].ID).NotBefore)

	_, err := w.create(tasks[1].ID, w.spec())
	require.ErrorIs(t, err, ErrCoolingDown)

	other := w.spec()
	other.AccountRef = w.addAccount("codex", "acct_2").ID
	_, err = w.create(tasks[2].ID, other)
	require.NoError(t, err)

	w.clock.now = resets
	w.dispatch(tasks[1].ID)
	w.dispatch(tasks[0].ID)
}

func TestRecentExpiriesMakeTheNodeUnavailableWithARunningClaim(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(specs(2)...)
	task := tasks[0]

	for range ExpiriesBeforeUnavailable - 1 {
		queued := w.dispatch(task.ID)
		w.advance(QueueTimeout)
		reaped := w.reap()
		assert.Equal(t, []string{queued.ID}, reaped.Expired)
		assert.Empty(t, reaped.Escalations)
	}

	running, call := w.start(tasks[1].ID)
	queued := w.dispatch(task.ID)
	for range QueueTimeout / time.Minute {
		w.advance(time.Minute)
		w.heartbeat(call)
	}

	reaped := w.reap()
	assert.Equal(t, []string{queued.ID}, reaped.Expired)
	assert.Equal(t, []Escalation{{Kind: EscalationNodeUnavailable, NodeID: w.node.ID}}, reaped.Escalations)
	node, err := w.s.GetNode(t.Context(), w.node.ID)
	require.NoError(t, err)
	assert.NotNil(t, node.UnavailableAt)
	assert.Equal(t, DispatchRunning, w.dispatchOf(running.ID).Status)
	assert.Zero(t, w.task(task.ID).FailureCount)
}

func TestExpiriesOutsideTheWindowDoNotMakeTheNodeUnavailable(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(specs(1)...)[0]

	for attempt := range ExpiriesBeforeUnavailable {
		queued := w.dispatch(task.ID)
		w.advance(QueueTimeout)
		reaped := w.reap()
		assert.Equal(t, []string{queued.ID}, reaped.Expired)
		assert.Empty(t, reaped.Escalations)
		if attempt == 0 {
			w.advance(NodeExpiryWindow - 2*QueueTimeout + time.Millisecond)
		}
	}

	node, err := w.s.GetNode(t.Context(), w.node.ID)
	require.NoError(t, err)
	assert.Nil(t, node.UnavailableAt)
}

// Scenario: the account needs a login. The Task is blocked and never retried
// on its own; the owner logs in and reopens it.
func TestNeedsAuthIsNeverRetried(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]

	w.failOnce(task.ID, FailureNeedsAuth)
	assert.Equal(t, "blocked:needs_auth", w.statuses()["a"])

	w.advance(24 * time.Hour)
	_, err := w.create(task.ID, w.spec())
	require.ErrorIs(t, err, ErrConflict)

	require.NoError(t, w.s.ReopenTask(t.Context(), task.ID, false))
	w.dispatch(task.ID)
}

// Scenario: the network repeats a call. The same request id returns the
// stored response; the same id with another call is refused; a settled
// Dispatch accepts only an identical final report.
func TestRepeatedCallsReturnTheSameReceipt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d := w.dispatch(task.ID)

	first := w.call(d, 0)
	acc1, err := w.s.AcceptDispatch(t.Context(), first)
	require.NoError(t, err)
	acc2, err := w.s.AcceptDispatch(t.Context(), first)
	require.NoError(t, err)
	assert.Equal(t, acc1, acc2)
	assert.Equal(t, 1, w.dispatchOf(d.ID).Epoch, "accepted once")

	_, err = w.s.Heartbeat(t.Context(), first)
	require.ErrorIs(t, err, ErrConflict, "the id was used for another call")

	c := first
	c.Epoch = acc1.Epoch
	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c), "pid:42@1", "sess_1"))

	report := w.again(c)
	require.NoError(t, w.s.ReportFinished(t.Context(), report, success("done")))
	require.NoError(t, w.s.ReportFinished(t.Context(), report, success("done")))
	require.ErrorIs(t, w.s.ReportFinished(t.Context(), report, success("other")), ErrConflict)
	require.NoError(t, w.finish(c, success("done")), "an identical report under a new id")
	require.ErrorIs(t, w.finish(c, Outcome{Class: FailureWorkerError}), ErrConflict)
}

// Scenario: a retry continues the worker's CLI session. Only an open
// Conversation whose last Dispatch ended first-hand is continued, on its own
// node; opening a new one supersedes it.
func TestContinuingAConversation(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"})
	first := w.failOnce(tasks[0].ID, FailureWorkerError)
	w.advance(BackoffBase)

	_, err := w.create(tasks[0].ID, DispatchSpec{Continue: true, NodeID: "nod_other"})
	require.ErrorIs(t, err, ErrInvalid, "a conversation stays on its node")

	next, err := w.create(tasks[0].ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	assert.Equal(t, first.ConversationID, next.ConversationID)
	assert.False(t, next.Recovery)

	acc, err := w.s.AcceptDispatch(t.Context(), w.call(next, 0))
	require.NoError(t, err)
	assert.Equal(t, "sess_1", acc.CLISessionRef)

	old := w.failOnce(tasks[1].ID, FailureWorkerError)
	w.advance(BackoffBase)
	fresh := w.dispatch(tasks[1].ID)
	assert.NotEqual(t, old.ConversationID, fresh.ConversationID)
	assert.Equal(t, CloseSuperseded, w.conversation(old.ConversationID).CloseReason)
	assert.False(t, fresh.Recovery)
}

// Scenario: the worker is alive but gets nothing done, or runs very long. Both
// are escalated once, and nothing is killed.
func TestStallAndOverrunAreEscalatedNotKilled(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	keepAlive := func(total time.Duration) {
		for step := time.Minute; total > 0; total -= step {
			w.advance(step)
			w.heartbeat(c)
		}
	}

	keepAlive(StallAfter - time.Minute)
	w.tools(d, working("go build ./..."))
	keepAlive(StallAfter - time.Minute)
	assert.Empty(t, w.reap().Escalations)

	keepAlive(time.Minute)
	assert.Equal(t, []Escalation{{Kind: EscalationStalled, DispatchID: d.ID, NodeID: w.node.ID}}, w.reap().Escalations)
	assert.Empty(t, w.reap().Escalations, "escalated once")
	assert.NotNil(t, w.dispatchOf(d.ID).StalledAt)

	w.tools(d, working("go test ./..."))
	assert.Nil(t, w.dispatchOf(d.ID).StalledAt)

	keepAlive(MaxDuration - 2*StallAfter + time.Minute)
	r := w.reap()
	assert.Contains(t, r.Escalations, Escalation{Kind: EscalationOverrun, DispatchID: d.ID, NodeID: w.node.ID})
	assert.Equal(t, DispatchRunning, w.dispatchOf(d.ID).Status)
}

// Scenario (issue #2057): a running Dispatch whose heartbeat reports active background work refreshes progress_at so
// StallAfter does not escalate while a silent backgrounded command runs. Once background work ends, StallAfter
// resumes normally; MaxDuration still escalates EscalationOverrun even if background work never finishes.
func TestBackgroundWorkHeartbeatRefreshesProgressWithoutBypassingOverrun(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)

	beat := func(step time.Duration, background bool) {
		w.advance(step)
		call := w.again(c)
		call.BackgroundWork = background
		_, err := w.s.Heartbeat(t.Context(), call)
		require.NoError(t, err)
	}

	// Silent background work running past StallAfter must not escalate.
	for range int(StallAfter/time.Minute) + 5 {
		beat(time.Minute, true)
		assert.Empty(t, w.reap().Escalations)
	}
	assert.Nil(t, w.dispatchOf(d.ID).StalledAt)

	// Once background work stops, plain heartbeats no longer refresh progress_at and StallAfter fires.
	for range int(StallAfter / time.Minute) {
		beat(time.Minute, false)
	}
	assert.Equal(t, []Escalation{{Kind: EscalationStalled, DispatchID: d.ID, NodeID: w.node.ID}}, w.reap().Escalations)
	assert.NotNil(t, w.dispatchOf(d.ID).StalledAt)

	// Background work cannot bypass MaxDuration.
	elapsed := 2*StallAfter + 5*time.Minute
	for rem := MaxDuration - elapsed + time.Minute; rem > 0; rem -= time.Minute {
		beat(time.Minute, true)
	}
	assert.Contains(t, w.reap().Escalations, Escalation{Kind: EscalationOverrun, DispatchID: d.ID, NodeID: w.node.ID})
}

// Scenario: nobody can tell what an unknown Dispatch did. Its effects show
// the push that was intended but not confirmed; an effect is recorded once.
func TestAnUnknownDispatchKeepsItsEffects(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]
	d, c := w.start(task.ID)
	ctx := t.Context()

	require.NoError(t, w.s.RecordEffect(ctx, w.again(c),
		Effect{Seq: 1, Kind: "push", Ref: "feat/login", Phase: EffectIntent}))
	require.NoError(t, w.s.RecordEffect(ctx, w.again(c), Effect{Seq: 2, Kind: "comment", Ref: "#7", Phase: EffectDone}))
	require.ErrorIs(t, w.s.RecordEffect(ctx, w.again(c), Effect{Seq: 2, Kind: "comment", Ref: "#7", Phase: EffectDone}),
		ErrConflict)

	w.loseLease()

	effects, err := w.s.ListEffects(ctx, d.ID)
	require.NoError(t, err)
	assert.Equal(t, []Effect{
		{Seq: 1, Kind: "push", Ref: "feat/login", Phase: EffectIntent},
		{Seq: 2, Kind: "comment", Ref: "#7", Phase: EffectDone},
	}, effects)
	assert.Equal(t, DispatchUnknown, w.dispatchOf(d.ID).Status)
}
