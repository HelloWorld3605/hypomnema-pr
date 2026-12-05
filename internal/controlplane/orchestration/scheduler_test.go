package orchestration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The scheduler scenarios: admission at the limit, the order of ready Tasks,
// placement on nodes and accounts, role defaults and escalations. Each runs on
// real SQLite with a fake clock; a node is connected when it was heard from
// within NodeOfflineAfter of that clock.

// newSchedWorld is a world whose implementer profile runs on Claude, as
// the starting set has it.
func newSchedWorld(t *testing.T) *world {
	t.Helper()

	return newWorld(t)
}

// newAccountWorld is a world whose implementer runs under an account its node
// holds: the Codex CLI, logged in on node_a. Claude Code runs only through the
// gateway (issue #381), so the scenarios about accounts are Codex's.
func newAccountWorld(t *testing.T) (*world, Account) {
	t.Helper()

	w := newWorld(t)
	require.NoError(t, w.s.NodeHello(t.Context(), w.node.ID, Hello{WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{
		{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"},
		{Runtime: "codex", Path: "/usr/local/bin/codex", Version: "1.0.0"},
	}}))

	w.held = w.addAccount("codex", "acct_1")

	_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "", "name: implementer\ndescription: d\nruntime: codex\n")
	require.NoError(t, err)

	return w, w.held
}

func (w *world) schedule() Scheduled {
	w.t.Helper()

	out, err := w.s.Schedule(w.t.Context())
	require.NoError(w.t, err)

	return out
}

// begin takes a queued Dispatch to running.
func (w *world) begin(id string) NodeCall {
	w.t.Helper()

	c := w.accept(w.dispatchOf(id))
	require.NoError(w.t, w.s.ReportStarted(w.t.Context(), w.again(c), "pid:42@1", "sess_1"))

	return c
}

// placed maps each created Dispatch's Task spec to its node.
func (w *world) placed(ids []string) map[string]string {
	w.t.Helper()

	out := map[string]string{}
	for _, id := range ids {
		d := w.dispatchOf(id)
		out[w.task(d.TaskID).Spec] = d.NodeID
	}

	return out
}

func specs(n int) []NewTask {
	out := make([]NewTask, 0, n)
	for i := range n {
		s := string(rune('a' + i))
		out = append(out, NewTask{Ref: s, Profile: "implementer", Spec: s})
	}

	return out
}

// Scenario: more ready Tasks of the owner's Runs than the node's cap of 4
// (issues #660, #731). The owner's Runs have no limit of their own: the
// node's room is what holds them back, and the rest wait, told why; a
// Dispatch waiting on a question keeps its place, a gated or settled one
// frees it, and the coordinator's own CreateDispatch meets the same room.
func TestSchedulerAdmitsTheOwnersRunsUpToTheNodesRoom(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	tasks := w.tasks(specs(6)...)

	first := w.schedule().Created
	require.Len(t, first, 4)
	assert.Empty(t, w.schedule().Created, "a second pass with nothing changed creates nothing")
	assert.Equal(t, ReasonNodesFull, w.task(tasks[5].ID).WaitingReason)

	_, err := w.create(tasks[5].ID, w.spec())
	require.ErrorIs(t, err, ErrUnavailable)

	waiting := w.begin(first[0])
	w.ask(waiting, libraryChoice(AddressOwner))
	assert.Empty(t, w.schedule().Created, "a waiting Dispatch holds its slot")

	gated := w.begin(first[1])
	gate := mergeGate()
	require.NoError(t, w.finish(gated, Outcome{Gate: &gate}))
	assert.Len(t, w.schedule().Created, 1, "a gated Dispatch has settled")

	done := w.begin(first[2])
	require.NoError(t, w.finish(done, success("done")))
	assert.Len(t, w.schedule().Created, 1)
	assert.Empty(t, w.schedule().Created, "every Task has a Dispatch or waits on its Gate")
}

// Scenario: two Runs. The older Run's Tasks go first, by position; a Task no
// node can run is skipped and does not hold back the ones after it.
func TestSchedulerTakesTheOldestRunFirst(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	w.tasks(
		NewTask{Ref: "x", Profile: "implementer", Spec: "x", Runtime: "codex"},
		NewTask{Ref: "y", Profile: "implementer", Spec: "y"},
		NewTask{Ref: "z", Profile: "implementer", Spec: "z"},
	)

	w.advance(time.Second)
	w.alive(w.node)

	later, err := w.s.CreateRun(t.Context(), NewRun{Objective: "a later objective", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = w.s.CreateTasks(t.Context(), later.ID, []NewTask{
		{Ref: "p", Profile: "implementer", Spec: "p"},
		{Ref: "q", Profile: "implementer", Spec: "q"},
		{Ref: "r", Profile: "implementer", Spec: "r"},
	})
	require.NoError(t, err)

	got := w.placed(w.schedule().Created)
	assert.Equal(t, map[string]string{"y": w.node.ID, "z": w.node.ID, "p": w.node.ID, "q": w.node.ID}, got)
}

// Scenario: a worker error. The Task waits out its back-off, then continues
// its Conversation on the same node.
func TestSchedulerWaitsForTheBackOffThenContinues(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	task := w.tasks(specs(1)...)[0]
	first := w.failOnce(task.ID, FailureWorkerError)

	assert.Empty(t, w.schedule().Created)

	w.advance(BackoffBase)
	w.alive(w.node)

	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, first.ConversationID, w.dispatchOf(created[0]).ConversationID)
}

// Scenario: a worker whose CLI session outgrew the model's context window
// (issue #1052). Resuming it would fail the same way, so after the back-off
// the Task starts a new Conversation, with no session to resume; the failure
// still counts toward the breaker.
func TestAnOverflowStartsANewConversation(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	task := w.tasks(specs(1)...)[0]

	first, c := w.start(task.ID)
	require.NoError(t, w.finish(c, Outcome{
		Class: FailureWorkerError, ContextOverflow: true,
		Result: Result{Summary: "stopped without finish: Codex ran out of room in the model's context window."},
	}))

	closed, err := w.s.GetConversation(t.Context(), first.ConversationID)
	require.NoError(t, err)
	assert.Equal(t, ConversationClosed, closed.Status)
	assert.Equal(t, CloseContextOverflow, closed.CloseReason)
	assert.Equal(t, 1, w.task(task.ID).FailureCount)

	w.advance(BackoffBase)
	w.alive(w.node)

	created := w.schedule().Created
	require.Len(t, created, 1)
	next := w.dispatchOf(created[0])
	assert.NotEqual(t, first.ConversationID, next.ConversationID)
	assert.False(t, next.Recovery)

	accepted, err := w.s.AcceptDispatch(t.Context(), w.call(next, 0))
	require.NoError(t, err)
	assert.Empty(t, accepted.CLISessionRef)
}

// Scenario: an open Conversation and its node is away. The Task waits for
// that node, even when another one could take it; once the node is back,
// the Conversation continues there.
func TestContinuingWaitsForItsNode(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	task := w.tasks(specs(1)...)[0]
	first := w.failOnce(task.ID, FailureWorkerError)

	w.advance(BackoffMax)
	w.addNode("node_b", 2, "claude")
	assert.Empty(t, w.schedule().Created, "node_a is not connected")

	w.alive(w.node)
	require.NoError(t, w.s.DrainNode(t.Context(), w.node.ID))
	assert.Empty(t, w.schedule().Created, "node_a is drained")

	require.NoError(t, w.s.ResumeNode(t.Context(), w.node.ID))

	created := w.schedule().Created
	require.Len(t, created, 1)
	d := w.dispatchOf(created[0])
	assert.Equal(t, w.node.ID, d.NodeID)
	assert.Equal(t, first.ConversationID, d.ConversationID)
}

// Scenario: a provider's machine that the owner has not drained is being
// stopped, is stopped, or is being started. Its node takes no work while the
// machine is not on, though its status stays active, and takes work again
// once the machine is on (issue #844).
func TestAMachineThatIsNotOnTakesNoWork(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	w.tasks(specs(1)...)

	for _, power := range []MachinePower{MachineStopping, MachineStopped, MachineStarting} {
		_, err := w.db.ExecContext(t.Context(),
			"UPDATE nodes SET machine_state = 'ready', machine_power = ? WHERE id = ?", string(power), w.node.ID)
		require.NoError(t, err)

		assert.Empty(t, w.schedule().Created, "the machine is %s", power)
	}

	_, err := w.db.ExecContext(t.Context(), "UPDATE nodes SET machine_power = NULL WHERE id = ?", w.node.ID)
	require.NoError(t, err)

	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, w.node.ID, w.dispatchOf(created[0]).NodeID)
}

// Scenario: several nodes for new Conversations. Drained, offline,
// unavailable and full nodes and those without the runtime are skipped; with
// no stats the higher free share by requests wins (issue #731): node_big,
// twice node_small's size, takes the first two, until its cap of 2; the
// worktree is under the node's root.
func TestPlacementPicksTheLeastLoadedNodeThatCanRun(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	require.NoError(t, w.s.DrainNode(t.Context(), w.node.ID))

	offline := w.addNode("node_offline", 2, "claude")
	w.advance(NodeOfflineAfter)

	small := w.addNode("node_small", 1, "claude")
	w.resize(small, 4, 8*gib)
	w.addNode("node_codex", 2, "codex")
	big := w.addNode("node_big", 2, "claude")
	w.resize(big, 8, 16*gib)
	away := w.addNode("node_away", 2, "claude")
	_, err := w.db.ExecContext(t.Context(), "UPDATE nodes SET unavailable_at = 1 WHERE id = ?", away.ID)
	require.NoError(t, err)

	tasks := w.tasks(specs(4)...)
	created := w.schedule().Created

	// Neither reports stats, so the free share by requests decides: with one building worker on it, node_big
	// still has more room (1 - 2/8 and 1 - 6/15 against 1 - 1/4 and 1 - 3/7).
	assert.Equal(t, map[string]string{"a": big.ID, "b": big.ID, "c": small.ID}, w.placed(created))
	assert.NotContains(t, w.placed(created), "d", "every node that can run is full")
	assert.NotEqual(t, offline.ID, w.dispatchOf(created[0]).NodeID)

	conv := w.conversation(w.dispatchOf(created[0]).ConversationID)
	assert.Equal(t, "/srv/wt/"+w.run.ID+"/"+tasks[0].ID, conv.Worktree)

	nodes, err := w.s.ListNodes(t.Context())
	require.NoError(t, err)

	load := map[string]int{}
	for _, n := range nodes {
		load[n.Name] = n.Active
	}

	assert.Equal(t, map[string]int{
		"node_a": 0, "node_offline": 0, "node_small": 1, "node_codex": 0, "node_big": 2, "node_away": 0,
	}, load)
}

// Scenario: accounts and rate limits. The first account by position is used;
// a cooling one is skipped; when every account cools for over an hour the
// owner is told once, and a Task that only waits for a reset is not escalated
// as unplaceable.
func TestAccountsAreTakenInOrderAndCoolingOnesSkipped(t *testing.T) {
	t.Parallel()

	w, first := newAccountWorld(t)
	second := w.addAccount("codex", "acct_2")
	disabled := w.addAccount("codex", "acct_0")
	require.NoError(t, w.s.DisableAccount(t.Context(), disabled.ID))

	w.tasks(specs(3)...)
	resets := t0.Add(2 * time.Hour)

	created := w.schedule().Created
	require.Len(t, created, 3)

	for _, id := range created {
		assert.Equal(t, first.ID, w.conversation(w.dispatchOf(id).ConversationID).AccountRef)
	}

	before := w.lastSeq()
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureRateLimited, ResetsAt: &resets}))
	assert.NotContains(t, w.events(before, EventFilter{}), "escalation a account_cooling", "acct_2 is still free")

	accounts, err := w.s.ListAccounts(t.Context())
	require.NoError(t, err)
	require.Len(t, accounts, 3)
	assert.Equal(t, first.ID, accounts[0].ID)
	require.NotNil(t, accounts[0].CoolingUntil)
	assert.Equal(t, resets, *accounts[0].CoolingUntil)

	// The other two Tasks are still queued on acct_1; a new Task goes to acct_2.
	more := w.tasks(NewTask{Ref: "n", Profile: "implementer", Spec: "n"})[0]
	next := w.schedule().Created
	require.Len(t, next, 1)
	d := w.dispatchOf(next[0])
	assert.Equal(t, more.ID, d.TaskID)
	assert.Equal(t, second.ID, w.conversation(d.ConversationID).AccountRef)

	before = w.lastSeq()
	require.NoError(t, w.finish(w.begin(next[0]), Outcome{Class: FailureRateLimited, ResetsAt: &resets}))
	assert.Contains(t, w.events(before, EventFilter{}), "escalation n account_cooling")

	w.tasks(NewTask{Ref: "w", Profile: "implementer", Spec: "w"})
	assert.Empty(t, w.schedule().Created, "every account cools")

	w.advance(UnplaceableAfter)
	w.alive(w.node)

	out := w.schedule()
	assert.Empty(t, out.Created)
	assert.Empty(t, out.Escalations, "waiting for a reset resolves by itself")
}

// Scenario: profile defaults. A Task's own runtime, model and effort win
// over its profile's; the Dispatch records what it ran with and the profile
// version.
func TestTaskValuesWinOverProfileDefaults(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	implementer, _, err := w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: claude\n"+
			"model: {provider: claude-subscription, name: claude-opus-5-5, effort: high}\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "", "name: reviewer\ndescription: d\nruntime: codex\n")
	require.NoError(t, err)

	w.gatewayAccount("claude")
	w.gatewayAccount("codex")
	w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "implementer", Spec: "b", Model: "claude-subscription/claude-haiku-5-5"},
		NewTask{Ref: "c", Profile: "reviewer", Spec: "c"},
		NewTask{Ref: "d", Profile: "implementer", Spec: "d", Model: "codex-subscription/gpt-6.1-sol"},
	)

	created := w.schedule().Created
	require.Len(t, created, 3, "the reviewer runs on codex, which no node has")

	got := map[string][3]string{}
	for _, id := range created {
		d := w.dispatchOf(id)
		got[w.task(d.TaskID).Spec] = [3]string{d.Model, d.Effort, d.ProfileVersionID}
	}

	v := implementer.VersionID
	assert.Equal(t, map[string][3]string{
		"a": {"claude-subscription/claude-opus-5-5", "high", v}, "b": {"claude-subscription/claude-haiku-5-5", "high", v},
		"d": {"codex-subscription/gpt-6.1-sol", "high", v},
	}, got, "the gateway's names of the subscription's models (issue #549); a Task's model under its own provider")
}

// Scenario: a second provider comes to offer the models a profile and a Task name (issues #965, #1002). The profile
// keeps the provider it names and the Task the one its model names, so both dispatch where they did before.
func TestAProviderAddedLaterChangesNoDispatch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	implementer, _, err := w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: claude\n"+
			"model: {provider: claude-subscription, name: claude-opus-5-5, effort: high}\n")
	require.NoError(t, err)

	_, err = w.s.Profiles().ApplyProvider(t.Context(), "",
		"name: opencode-go\nkind: opencode_go\nmodels: [claude-opus-5-5, claude-haiku-5-5]\n")
	require.NoError(t, err)

	w.gatewayAccount("claude")
	w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "implementer", Spec: "b", Model: "claude-subscription/claude-haiku-5-5"},
	)

	got := map[string]string{}
	for _, id := range w.schedule().Created {
		d := w.dispatchOf(id)
		assert.Equal(t, implementer.VersionID, d.ProfileVersionID)
		got[w.task(d.TaskID).Spec] = d.Model
	}

	assert.Equal(t, map[string]string{
		"a": "claude-subscription/claude-opus-5-5", "b": "claude-subscription/claude-haiku-5-5",
	}, got)
}

// Scenario (review of PR #1000): a Task holds a model the migration could not place, a bare name two providers offer
// (issue #1002). That Task waits with the reason and the form to write its model in; a Task after it in the same
// pass is dispatched, and the pass is not undone.
func TestABareModelHoldsOnlyItsOwnTask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: claude\n"+
			"model: {provider: claude-subscription, name: claude-opus-5-5, effort: high}\n")
	require.NoError(t, err)
	_, err = w.s.Profiles().AddProviderModels(t.Context(), "opencode-go", []string{"claude-haiku-5-5"})
	require.NoError(t, err)

	w.gatewayAccount("claude")
	tasks := w.tasks(
		NewTask{Ref: "held", Profile: "implementer", Spec: "held", Model: "claude-subscription/claude-haiku-5-5"},
		NewTask{Ref: "next", Profile: "implementer", Spec: "next"},
	)
	_, err = w.db.ExecContext(t.Context(), `UPDATE tasks SET model = 'claude-haiku-5-5' WHERE id = ?`, tasks[0].ID)
	require.NoError(t, err)

	created := w.schedule().Created
	require.Len(t, created, 1, "the other Task is dispatched")
	assert.Equal(t, tasks[1].ID, w.dispatchOf(created[0]).TaskID)
	assert.Contains(t, w.task(tasks[0].ID).WaitingReason,
		"name it <provider>/<model>, such as claude-subscription/claude-haiku-5-5 or opencode-go/claude-haiku-5-5")
}

// Scenario: a ready Task no node can run. After UnplaceableAfter the owner is
// told once, with the reason; a Task with a runtime but no usable account
// gets the other reason.
func TestUnplaceableTaskIsEscalatedOnce(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a", Runtime: "codex"})
	w.addAccount("pi", "acct_g")
	w.tasks(NewTask{Ref: "g", Profile: "implementer", Spec: "g", Runtime: "pi"})
	w.addNode("node_g", 1, "pi")

	require.NoError(t, w.s.DisableAccount(t.Context(), mustAccount(t, w, "pi")))

	assert.Empty(t, w.schedule().Escalations, "not yet")

	w.advance(UnplaceableAfter)
	w.alive(w.node)
	require.NoError(t, w.s.NodeHeartbeat(t.Context(), mustNode(t, w, "node_g")))

	before := w.lastSeq()
	out := w.schedule()
	require.Len(t, out.Escalations, 2)
	assert.Equal(t, ReasonNoNode, out.Escalations[0].Reason)
	assert.Equal(t, ReasonNoAccount, out.Escalations[1].Reason)
	assert.Equal(t, []string{ReasonNoNode, ReasonNoAccount}, waiting(w, w.run.ID, "a", "g"),
		"each Task says why it waits")
	assert.Equal(t, []string{"escalation a unplaceable", "escalation g unplaceable"}, w.events(before, EventFilter{}))

	assert.Empty(t, w.schedule().Escalations, "escalated once")
}

func mustAccount(t *testing.T, w *world, runtime string) string {
	t.Helper()

	accounts, err := w.s.ListAccounts(t.Context())
	require.NoError(t, err)

	for _, a := range accounts {
		if a.Runtime == runtime {
			return a.ID
		}
	}

	t.Fatalf("no %s account", runtime)

	return ""
}

func mustNode(t *testing.T, w *world, name string) string {
	t.Helper()

	nodes, err := w.s.ListNodes(t.Context())
	require.NoError(t, err)

	for _, n := range nodes {
		if n.Name == name {
			return n.ID
		}
	}

	t.Fatalf("no node %s", name)

	return ""
}

// Scenario: a node goes quiet. It is connected until NodeOfflineAfter has
// passed since it was last heard from, and any node call counts.
func TestNodeIsConnectedUntilItGoesQuiet(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	connected := func() bool {
		n, err := w.s.GetNode(t.Context(), w.node.ID)
		require.NoError(t, err)

		return n.Connected
	}

	w.advance(NodeOfflineAfter - time.Millisecond)
	assert.True(t, connected())

	w.advance(time.Millisecond)
	assert.False(t, connected())

	task := w.tasks(specs(1)...)[0]
	_, err := w.s.CreateDispatch(t.Context(), task.ID, w.spec())
	require.ErrorIs(t, err, ErrUnavailable, "no Dispatch for a node that is not connected")

	d := w.dispatch(task.ID)
	w.advance(NodeOfflineAfter)
	w.accept(d)
	assert.True(t, connected(), "accepting a Dispatch counts as being heard from")
}

// Scenario: the node let its Dispatches expire. It takes no new work until it
// connects again (a hello) or the owner resumes it.
func TestUnavailableNodeTakesNothingUntilItConnectsAgain(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	task := w.tasks(specs(1)...)[0]

	for range ExpiriesBeforeUnavailable {
		w.dispatch(task.ID)
		w.advance(QueueTimeout)
		w.reap()
	}

	n, err := w.s.GetNode(t.Context(), w.node.ID)
	require.NoError(t, err)
	require.NotNil(t, n.UnavailableAt)

	w.alive(w.node)
	assert.Empty(t, w.schedule().Created)

	require.NoError(t, w.s.NodeHello(t.Context(), w.node.ID, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}},
	}))
	assert.Len(t, w.schedule().Created, 1)
}

// Scenario: registering a node. The token authenticates it, another does
// not, and only the token's hash is stored.
func TestNodeTokenAuthenticatesAndIsNotStored(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	n, token, err := w.s.AddNode(t.Context(), "node_new", 0)
	require.NoError(t, err)
	assert.Equal(t, 0, n.MaxDispatches, "a new node has no cap (issue #731)")
	assert.True(t, strings.HasPrefix(token, "hyp_node_v1_"))

	got, _, err := w.s.AuthenticateNodeToken(t.Context(), token)
	require.NoError(t, err)
	assert.Equal(t, n.ID, got.ID)

	_, _, err = w.s.AuthenticateNodeToken(t.Context(), token+"x")
	require.ErrorIs(t, err, ErrNotFound)

	var stored int
	require.NoError(t, w.db.QueryRowContext(t.Context(),
		"SELECT count(*) FROM node_tokens WHERE token_hash = ? OR name = ?", token, token).Scan(&stored))
	assert.Zero(t, stored)

	_, _, err = w.s.AddNode(t.Context(), "node_new", 0)
	require.ErrorIs(t, err, ErrConflict, "names are unique")
}

// Scenario: the loop. A commit wakes it, and it places the new Task without
// waiting for the next tick; it stops with its context.
func TestLoopPlacesANewTaskWhenWoken(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- w.s.Loop(ctx) }()

	task := w.tasks(specs(1)...)[0]

	require.Eventually(t, func() bool {
		return w.task(task.ID).Status == TaskRunning
	}, time.Second, 5*time.Millisecond)

	cancel()
	require.NoError(t, <-done)
}

func TestMigrationMovesCooldownsToAccounts(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, 4)

	_, err := db.ExecContext(ctx, `INSERT INTO slot_cooldowns (node_id, runtime, account_ref, until, reason) VALUES
		('node_a', 'claude', 'acct_1', 100, 'rate_limited'),
		('node_b', 'claude', 'acct_1', 300, 'rate_limited'),
		('node_a', 'codex', 'acct_2', 200, 'rate_limited')`)
	require.NoError(t, err)

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	rows, err := db.QueryContext(ctx, "SELECT runtime, account_ref, until FROM account_cooldowns ORDER BY runtime")
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	var got []string

	for rows.Next() {
		var runtime, account string

		var until int64

		require.NoError(t, rows.Scan(&runtime, &account, &until))
		got = append(got, runtime+"/"+account+"@"+time.UnixMilli(until).UTC().Format("05.000"))
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"claude/acct_1@00.300", "codex/acct_2@00.200"}, got)
}

// Scenario: the owner logged a Codex subscription in on the control plane.
// No node holds its tokens, so a Task waits rather than start under it, and
// starts once an account a node holds is free. A second login of the same
// vendor account keeps the one account.
func TestAnAccountLoggedInOnTheControlPlaneIsNotGivenToWorkers(t *testing.T) {
	t.Parallel()

	w, held := newAccountWorld(t)
	require.NoError(t, w.s.DisableAccount(t.Context(), held.ID))

	login := AccountLogin{Runtime: "codex", ExternalID: "org-1", Email: "owner@example.com", Plan: "max"}
	ref := func(id string) string { return "vault:account-" + id }

	logged, err := w.s.SaveAccountLogin(t.Context(), login, ref)
	require.NoError(t, err)
	assert.Equal(t, "owner@example.com", logged.Label)
	assert.Equal(t, "vault:account-"+logged.ID, logged.SecretRef)

	w.tasks(specs(1)...)
	assert.Empty(t, w.schedule().Created)

	require.NoError(t, w.s.EnableAccount(t.Context(), held.ID))

	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, held.ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)

	login.Plan = "pro"
	again, err := w.s.SaveAccountLogin(t.Context(), login, ref)
	require.NoError(t, err)
	assert.Equal(t, logged.ID, again.ID)
	assert.Equal(t, "pro", again.Plan)

	users, err := w.s.AccountsUsingSecretRef(t.Context(), logged.SecretRef)
	require.NoError(t, err)
	assert.Equal(t, []string{"account codex/owner@example.com"}, users)
}

// Scenario: two members of one ChatGPT Business workspace sign in. Codex names
// both by the workspace's id, so they are told apart by their e-mail: two
// accounts, each with its own secret. A member signing in again, the e-mail
// written in other case, keeps their account (issue #326).
func TestMembersOfOneWorkspaceAreTwoAccounts(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ref := func(id string) string { return "vault:account-" + id }

	first, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "codex", ExternalID: "workspace-1", Email: "first@example.com", Plan: "team",
	}, ref)
	require.NoError(t, err)

	second, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "codex", ExternalID: "workspace-1", Email: "second@example.com", Plan: "team",
	}, ref)
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, second.ID)
	assert.NotEqual(t, first.SecretRef, second.SecretRef)

	again, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "codex", ExternalID: "workspace-1", Email: "First@Example.com", Plan: "team",
	}, ref)
	require.NoError(t, err)
	assert.Equal(t, first.ID, again.ID)
}

// Scenario: a Claude account was recorded under its user's id before logins
// named the organization. The same person signs in again: the account takes
// the organization's id and keeps its secret. Then they sign in to their seat
// in a Team organization: a second account (issue #333).
func TestAClaudeAccountIsItsOrganizations(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ref := func(id string) string { return "vault:account-" + id }

	before, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "claude", ExternalID: "user-1", Email: "me@example.com",
	}, ref)
	require.NoError(t, err)

	personal, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "claude", ExternalID: "org-personal", FormerExternalID: "user-1", Email: "me@example.com",
	}, ref)
	require.NoError(t, err)
	assert.Equal(t, before.ID, personal.ID)
	assert.Equal(t, before.SecretRef, personal.SecretRef)

	team, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "claude", ExternalID: "org-team", FormerExternalID: "user-1", Email: "me@example.com",
		Plan: "team",
	}, ref)
	require.NoError(t, err)
	assert.NotEqual(t, personal.ID, team.ID)
	assert.Equal(t, "me@example.com (team)", team.Label, "its e-mail is taken: the plan tells them apart")

	again, err := w.s.SaveAccountLogin(t.Context(), AccountLogin{
		Runtime: "claude", ExternalID: "org-personal", FormerExternalID: "user-1", Email: "me@example.com",
	}, ref)
	require.NoError(t, err)
	assert.Equal(t, personal.ID, again.ID)
}

// Scenario: the database of a running control plane is migrated past the
// rebuild of the providers table. The providers the owner declared, their
// models, the profile that names one and the gateway model served from one
// are all still there, and a provider of the new kind can be applied.
func TestMigrationKeepsProvidersAndWhatNamesThem(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, 26)

	_, err := db.ExecContext(ctx, `
		INSERT INTO providers (name, kind, base_url, api_key_ref, source, created_at, updated_at)
		VALUES ('router', 'openai_compatible', 'http://router/v1', 'vault:router', 'name: router', 5, 6);
		INSERT INTO models (provider, name) VALUES ('router', 'cx/gpt');
		INSERT INTO profile_versions (id, profile, version, source, digest, runtime, provider, model, created_at)
		VALUES ('pfv_1', 'coordinator', 9, 'name: coordinator', 'd', 'pi', 'router', 'cx/gpt', 7);
		INSERT INTO gateway_models (name, capability, source, created_at, updated_at)
		VALUES ('gpt', 'chat', 'name: gpt', 1, 1);
		INSERT INTO gateway_model_targets (model, position, provider, upstream_model) VALUES ('gpt', 1, 'router', 'cx/gpt');`)
	require.NoError(t, err)

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	var broken int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&broken))
	assert.Zero(t, broken)

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_1" })

	router, err := s.Profiles().GetProvider(ctx, "router")
	require.NoError(t, err)
	assert.Equal(t, "http://router/v1", router.BaseURL)
	assert.Equal(t, "vault:router", router.APIKeyRef)
	assert.Equal(t, []string{"cx/gpt"}, router.Models)

	claude, err := s.Profiles().GetProvider(ctx, "claude-subscription")
	require.NoError(t, err)
	assert.Contains(t, claude.Models, "claude-opus-5-5")

	antigravity, err := s.Profiles().GetProvider(ctx, "antigravity-subscription")
	require.NoError(t, err)
	assert.Equal(t, profilestore.ProviderAntigravitySubscription, antigravity.Kind)
	assert.Contains(t, antigravity.Models, "gemini-3.8-flash-high")

	var named int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM profile_versions WHERE provider = 'router') +
		(SELECT count(*) FROM gateway_model_targets WHERE provider = 'router')`).Scan(&named))
	assert.Equal(t, 1, named, "the versions of pi's profile left with it when it became a Bot (00045)")

	_, err = s.Profiles().ApplyProvider(ctx, "", "name: agy2\nkind: antigravity_subscription\nmodels: [m]\n")
	require.NoError(t, err)

	_, err = s.Profiles().ApplyProvider(ctx, "", "name: odd\nkind: telepathy\nmodels: [m]\n")
	require.ErrorIs(t, err, ErrInvalid)
}

// Scenario: a profile whose model the model gateway serves. Its Task runs on
// a node that has the CLI although no account of that runtime exists
// anywhere; the Conversation names the gateway where an account would be. A
// rate limit cools no account down, since the gateway looks after its own.
func TestAModelTheGatewayServesNeedsNoAccountOnANode(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	w.addNode("node_codex", 2, "codex")

	_, err := w.s.Profiles().ApplyProvider(t.Context(), "", "name: gateway\nkind: model_gateway\nmodels: [gpt-sol]\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: codex-worker\ndescription: d\nruntime: codex\nmodel: {provider: gateway, name: gpt-sol}\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "", "name: codex-own\ndescription: d\nruntime: codex\n")
	require.NoError(t, err)

	w.tasks(
		NewTask{Ref: "g", Profile: "codex-worker", Spec: "g"},
		NewTask{Ref: "o", Profile: "codex-own", Spec: "o"},
	)

	created := w.schedule().Created
	require.Len(t, created, 1, "a codex worker that logs in itself still needs an account on a node")

	d := w.dispatchOf(created[0])
	assert.Equal(t, "g", w.task(d.TaskID).Spec)
	assert.Equal(t, "gpt-sol", d.Model)
	assert.Equal(t, profilestore.GatewayAccountRef, w.conversation(d.ConversationID).AccountRef)

	before := w.lastSeq()
	resets := t0.Add(2 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureRateLimited, ResetsAt: &resets}))
	assert.NotContains(t, w.events(before, EventFilter{}), "escalation g account_cooling")

	accounts, err := w.s.ListAccounts(t.Context())
	require.NoError(t, err)

	for _, a := range accounts {
		assert.Nil(t, a.CoolingUntil, a.Label)
	}

	// pi runs on the control plane with a key of its own, not under a Dispatch.
	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: pi-worker\ndescription: d\nruntime: pi\nmodel: {provider: gateway, name: gpt-sol}\n")
	require.ErrorIs(t, err, ErrInvalid)
}

// Scenario: a Claude Code profile names the gateway (issue #381). Its worker
// is placed on a node that has Claude Code and no account, and runs under the
// gateway as a Codex worker does.
func TestAClaudeCodeWorkerMayRunThroughTheGateway(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	w.addNode("node_claude", 2, "claude")

	_, err := w.s.Profiles().ApplyProvider(t.Context(), "",
		"name: gateway\nkind: model_gateway\nmodels: [claude-sonnet]\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: claude-gateway\ndescription: d\nruntime: claude\nmodel: {provider: gateway, name: claude-sonnet}\n")
	require.NoError(t, err)

	w.tasks(NewTask{Ref: "c", Profile: "claude-gateway", Spec: "c"})

	created := w.schedule().Created
	require.Len(t, created, 1)

	d := w.dispatchOf(created[0])
	assert.Equal(t, "claude-sonnet", d.Model)
	assert.Equal(t, profilestore.GatewayAccountRef, w.conversation(d.ConversationID).AccountRef)
}

// Scenario: Codex speaks only OpenAI Responses, which the gateway passes on to a Codex subscription alone, so a
// Codex profile under another subscription is refused when applied (issue #549).
func TestACodexProfileNamesNoOtherSubscription(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)

	_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: codex-claude\ndescription: d\nruntime: codex\nmodel: {provider: claude-subscription, name: claude-opus-5-5}\n")
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, "runtime codex cannot run against provider claude-subscription")
}

// Scenario: a Codex profile names the Codex subscription (issue #549). Its
// worker runs through the gateway under the subscription's model, on a node
// with no Codex account, and its offer says to speak OpenAI Responses; a
// worker under a model the gateway's table names is offered no wire.
func TestACodexWorkerUnderTheSubscriptionRunsThroughTheGateway(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	codexNode := w.addNode("node_codex", 2, "codex")
	w.gatewayAccount("codex")

	_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "",
		"name: codex-sub\ndescription: d\nruntime: codex\nmodel: {provider: codex-subscription, name: gpt-6.1-sol}\n")
	require.NoError(t, err)

	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "", "name: claude-table\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway, name: claude-sonnet-5-5}\n")
	require.NoError(t, err)

	w.tasks(NewTask{Ref: "x", Profile: "codex-sub", Spec: "x"}, NewTask{Ref: "c", Profile: "claude-table", Spec: "c"})

	created := w.schedule().Created
	require.Len(t, created, 2)

	apis := map[string]string{}

	for _, n := range []Node{w.node, codexNode} {
		w.alive(n)

		pending, err := w.s.NodePending(t.Context(), n.ID)
		require.NoError(t, err)

		for _, o := range pending.Offers {
			d := w.dispatchOf(o.DispatchID)
			assert.Equal(t, profilestore.GatewayAccountRef, w.conversation(d.ConversationID).AccountRef, d.Model)
			apis[d.Model] = o.ModelAPI
		}
	}

	assert.Equal(t, map[string]string{
		"codex-subscription/gpt-6.1-sol": "openai-responses", "claude-sonnet-5-5": "",
	}, apis)
}

// A profile says whether a worker can start under it now, by the scheduler's
// own view: a node that has its CLI, then an account that is not cooling
// down, or none for a model the gateway serves. The coordinator's profile
// says nothing, since no node runs it.
func TestProfilesSayWhetherAWorkerCanStartNow(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	ctx := t.Context()

	_, err := w.s.Profiles().ApplyProvider(ctx, "", "name: gateway\nkind: model_gateway\nmodels: [gpt-sol]\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "",
		"name: codex-worker\ndescription: d\nruntime: codex\nmodel: {provider: gateway, name: gpt-sol}\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "", "name: codex-own\ndescription: d\nruntime: codex\n")
	require.NoError(t, err)

	availability := func() map[string]*profilestore.Availability {
		t.Helper()

		profiles, err := w.s.Profiles().ListProfiles(ctx)
		require.NoError(t, err)

		out := map[string]*profilestore.Availability{}
		for _, p := range profiles {
			out[p.Name] = p.Availability
		}

		return out
	}

	got := availability()
	assert.Equal(t, &profilestore.Availability{Available: true}, got["implementer"],
		"node_a has claude; the gateway serves it")
	assert.Equal(t, &profilestore.Availability{Reason: ReasonNoNode}, got["codex-worker"], "no node has codex")
	assert.Nil(t, got["coordinator"], "pi is not a worker's runtime")

	codexNode := w.addNode("node_codex", 2, "codex")

	got = availability()
	assert.Equal(t, &profilestore.Availability{Available: true}, got["codex-worker"],
		"the gateway serves it: no account needed")
	assert.Equal(t, &profilestore.Availability{Reason: ReasonNoAccount}, got["codex-own"],
		"codex has no account on a node")

	one, err := w.s.Profiles().GetProfile(ctx, "codex-own")
	require.NoError(t, err)
	assert.Equal(t, &profilestore.Availability{Reason: ReasonNoAccount}, one.Availability)

	w.addAccount("codex", "acct_1")
	assert.Equal(t, &profilestore.Availability{Available: true}, availability()["codex-own"], "acct_1 is free")

	// A node at its limit still counts: the Task waits its turn.
	w.tasks(NewTask{Ref: "g", Profile: "codex-worker", Spec: "g"}, NewTask{Ref: "c", Profile: "codex-own", Spec: "c"})

	created := w.schedule().Created
	require.Len(t, created, 2)
	assert.Equal(t, &profilestore.Availability{Available: true}, availability()["codex-worker"], "node_codex runs 2 of 2")

	// The only account of the runtime cools down until its limit resets.
	var own string

	for _, id := range created {
		if w.task(w.dispatchOf(id).TaskID).Spec == "c" {
			own = id
		}
	}

	resets := t0.Add(2 * time.Hour)
	require.NoError(t, w.finish(w.begin(own), Outcome{Class: FailureRateLimited, ResetsAt: &resets}))
	assert.Equal(t, &profilestore.Availability{Reason: ReasonAccountsCooling, At: &resets}, availability()["codex-own"])
	assert.Equal(t, &profilestore.Availability{Available: true}, availability()["codex-worker"],
		"the gateway cools its own")

	second := w.addAccount("codex", "acct_2")
	assert.Equal(t, &profilestore.Availability{Available: true}, availability()["codex-own"], "acct_2 is free")
	require.NoError(t, w.s.DisableAccount(ctx, second.ID))

	// A drained node runs no new worker.
	require.NoError(t, w.s.DrainNode(ctx, codexNode.ID))
	assert.Equal(t, &profilestore.Availability{Reason: ReasonNoNode}, availability()["codex-own"])
}

// Scenario: a Claude Code Task whose profile names no provider of kind
// model_gateway, or a Task that sets its runtime to claude, is not placed
// (issue #381): no Claude account a node holds or whose token the control
// plane keeps is a worker's, and the Task waits with needs_gateway, which the
// profile's availability and the escalation say. A Codex Task is placed
// under its node's account as before.
func TestAClaudeCodeTaskWithoutTheGatewayIsNotPlaced(t *testing.T) {
	t.Parallel()

	w := newSchedWorld(t)
	ctx := t.Context()

	kept, err := w.s.AddTokenAccount(ctx, "claude", "personal", func(id string) string { return "vault:" + id })
	require.NoError(t, err)
	assert.Equal(t, "vault:"+kept.ID, kept.SecretRef)

	_, err = w.s.AddTokenAccount(ctx, "codex", "work", func(id string) string { return "vault:" + id })
	require.ErrorIs(t, err, ErrInvalid, "only Claude Code's token is one to paste")

	_, _, err = w.s.Profiles().ApplyProfile(ctx, "", "name: claude-own\ndescription: d\nruntime: claude\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "", "name: codex-own\ndescription: d\nruntime: codex\n")
	require.NoError(t, err)

	w.addNode("node_codex", 2, "codex")
	w.addAccount("codex", "codex_1")
	w.tasks(
		NewTask{Ref: "c", Profile: "claude-own", Spec: "c"},
		NewTask{Ref: "r", Profile: "codex-own", Spec: "r", Runtime: "claude"},
		NewTask{Ref: "x", Profile: "codex-own", Spec: "x"},
	)

	created := w.schedule().Created
	require.Len(t, created, 1, "only the Codex Task is placed")

	d := w.dispatchOf(created[0])
	assert.Equal(t, "x", w.task(d.TaskID).Spec)
	assert.Equal(t, "codex", w.conversation(d.ConversationID).Runtime)

	profile, err := w.s.Profiles().GetProfile(ctx, "claude-own")
	require.NoError(t, err)
	assert.Equal(t, &profilestore.Availability{Reason: ReasonNeedsGateway}, profile.Availability)

	w.advance(UnplaceableAfter)

	reasons := map[string]string{}
	for _, e := range w.schedule().Escalations {
		reasons[w.task(e.TaskID).Spec] = e.Reason
	}

	assert.Equal(t, map[string]string{"c": ReasonNeedsGateway, "r": ReasonNeedsGateway}, reasons)
}

// Scenario: the migration that lets a Conversation close for its overflow
// rebuilds conversations under the Dispatches that reference it (issue
// #1052). Rolled back, the overflow reads as superseded and every Dispatch
// keeps its Conversation; migrated again, the rows are all there.
func TestTheOverflowMigrationKeepsTheConversations(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_conversation_context_overflow.sql")
	db, migrations := databaseAt(t, version)

	for _, stmt := range []string{
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at) VALUES ('run_1', 'o', 'open', 'owner', 1, 1)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at)
		 VALUES ('tsk_1', 'run_1', 1, 'implementer', 'a', 'ready', 1, 1),
		        ('tsk_2', 'run_1', 2, 'implementer', 'b', 'running', 1, 1)`,
		`INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, close_reason, created_at, updated_at)
		 VALUES ('cnv_1', 'tsk_1', 'node_a', '/w', 'claude', 'acct', 'closed', 'context_overflow', 1, 1),
		        ('cnv_2', 'tsk_2', 'node_a', '/w', 'claude', 'acct', 'open', NULL, 1, 1)`,
		`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, failure_class, epoch, created_at, updated_at)
		 VALUES ('dsp_1', 'tsk_1', 'cnv_1', 'node_a', 'failed', 'worker_error', 1, 1, 1),
		        ('dsp_2', 'tsk_2', 'cnv_2', 'node_a', 'running', NULL, 1, 1, 1)`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	reasons := func() map[string]string {
		t.Helper()

		rows, err := db.QueryContext(ctx, `SELECT d.id, coalesce(c.close_reason, c.status)
			FROM dispatches d JOIN conversations c ON c.id = d.conversation_id`)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()

		out := map[string]string{}
		for rows.Next() {
			var id, reason string
			require.NoError(t, rows.Scan(&id, &reason))
			out[id] = reason
		}
		require.NoError(t, rows.Err())

		return out
	}
	assert.Equal(t, map[string]string{"dsp_1": "context_overflow", "dsp_2": "open"}, reasons())

	_, err := migrations.DownTo(ctx, version-1)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"dsp_1": "superseded", "dsp_2": "open"}, reasons())

	_, err = migrations.UpTo(ctx, version)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"dsp_1": "superseded", "dsp_2": "open"}, reasons())

	var violations int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").
		Scan(&violations))
	assert.Zero(t, violations)
}

// mainOutcome is a finished report as main's control plane encoded it, before
// ContextOverflow (issue #1052).
type mainOutcome struct {
	Class    FailureClass
	ResetsAt *time.Time
	Result   Result
	Gate     *Ask
}

// Scenario: a node repeats a finished report across the control plane's
// upgrade (review of PR #1057). The report hashes as before, so the receipt
// kept for it still matches and the repeat is not refused as another call.
func TestAFinishedReportHashesAsBeforeTheOverflowFlag(t *testing.T) {
	t.Parallel()

	call := NodeCall{NodeID: "node_a", DispatchID: "dsp_1", Epoch: 2, RequestID: "req_1"}
	result := Result{Summary: "tests failed", Exit: Exit{Kind: "exited"}}

	before, err := payloadHash("finished", call, mainOutcome{Class: FailureWorkerError, Result: result})
	require.NoError(t, err)
	after, err := payloadHash("finished", call, Outcome{Class: FailureWorkerError, Result: result})
	require.NoError(t, err)
	assert.Equal(t, before, after)
}
