package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// newAgyChainWorld is a role world whose narrow implementer chain starts on an agy worker under the control plane's
// Antigravity accounts, then goes to Sonnet through the gateway (issue #2067), with the given number of Antigravity
// accounts and nodes that run agy.
func newAgyChainWorld(t *testing.T, accounts int, nodes ...string) (*world, []Account, []Node) {
	t.Helper()

	w := roleWorld(t)
	ctx := t.Context()

	_, err := w.s.Profiles().ApplyProvider(ctx, "",
		"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n")
	require.NoError(t, err)

	narrow := "  narrow:\n" +
		"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
		"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
	require.Contains(t, profilestore.DefaultRoleRouting, narrow)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, strings.Replace(profilestore.DefaultRoleRouting, narrow,
		"  narrow:\n"+
			"    - {runtime: agy, provider: ag, model: gemini-4-neon-high}\n"+
			"    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}\n", 1)))

	out := make([]Account, 0, accounts)
	for i := range accounts {
		a, err := w.s.SaveAccountLogin(ctx, AccountLogin{
			Runtime: "antigravity", ExternalID: string(rune('a' + i)), Email: string(rune('a'+i)) + "@example.com",
		}, func(id string) string { return "vault:account-" + id })
		require.NoError(t, err)
		out = append(out, a)
	}

	agy := make([]Node, 0, len(nodes))
	for _, name := range nodes {
		agy = append(agy, w.addNode(name, 12, "agy"))
	}

	return w, out, agy
}

// aliveAll heartbeats the world's node and the given ones.
func (w *world) aliveAll(nodes ...Node) {
	w.t.Helper()
	w.alive(w.node)
	for _, n := range nodes {
		w.alive(n)
	}
}

// Scenario (issue #2067): two Antigravity accounts, seven ready narrow Tasks whose chain starts on Neon. Six are placed,
// agyWorkersPerAccount under each account; the seventh waits and says its entry is full. Being full is not a cooldown:
// no account cools. The scheduler passes every 20 seconds meanwhile, as its loop does, and none of those passes moves
// when the Task became ready (tasks.updated_at), so the wait does not start again: at EntryFullWait from then, and not
// before, it goes down its chain to Sonnet, as a rate-limited entry does.
func TestAFullAgyEntryFallsDownItsChainAfterEntryFullWait(t *testing.T) {
	t.Parallel()

	w, accounts, nodes := newAgyChainWorld(t, 2, "node_agy")
	made := make([]NewTask, 2*agyWorkersPerAccount+1)
	for i := range made {
		made[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	tasks := w.tasks(made...)

	created := w.schedule().Created
	require.Len(t, created, 2*agyWorkersPerAccount, "each account runs as many workers as it may")

	under := map[string]int{}
	for _, id := range created {
		d := w.dispatchOf(id)
		assert.Equal(t, "gemini-4-neon-high", d.Model)
		under[w.conversation(d.ConversationID).AccountRef]++
	}
	assert.Equal(t, map[string]int{accounts[0].ID: agyWorkersPerAccount, accounts[1].ID: agyWorkersPerAccount}, under)

	var seventh Task
	for _, task := range tasks {
		if w.task(task.ID).Status == TaskReady {
			seventh = w.task(task.ID)
		}
	}
	require.NotEmpty(t, seventh.ID)
	const busy = "ag/gemini-4-neon-high: 3 of 3 busy on each account"
	assert.Equal(t, busy, seventh.WaitingReason)

	listed, err := w.s.ListAccounts(t.Context())
	require.NoError(t, err)
	for _, a := range listed {
		assert.Nil(t, a.CoolingUntil, "busy is not a cooldown: %s", a.Label)
	}
	assert.Zero(t, w.cooldownRows(), "no cooldown row for a busy account")

	ready := w.updatedAt(seventh.ID)
	var waited time.Duration
	for waited+20*time.Second < EntryFullWait {
		w.advance(20 * time.Second)
		waited += 20 * time.Second
		w.aliveAll(nodes...)
		require.Empty(t, w.schedule().Created, "at %s it still waits for a slot", waited)
		assert.Equal(t, busy, w.task(seventh.ID).WaitingReason)
		require.Equal(t, ready, w.updatedAt(seventh.ID), "a pass does not move when it became ready")
	}

	w.advance(EntryFullWait - time.Second - waited)
	w.aliveAll(nodes...)
	require.Empty(t, w.schedule().Created, "one second short of EntryFullWait it still waits")
	require.Equal(t, ready, w.updatedAt(seventh.ID))

	w.advance(time.Second)
	w.aliveAll(nodes...)
	next := w.schedule().Created
	require.Len(t, next, 1, "wait: %s", w.task(seventh.ID).WaitingReason)
	d := w.dispatchOf(next[0])
	assert.Equal(t, seventh.ID, d.TaskID)
	assert.Equal(t, "claude-subscription/claude-sonnet-5-5", d.Model)
	require.NotNil(t, d.ChainEntry)
	assert.Equal(t, 2, *d.ChainEntry)
	assert.Empty(t, w.task(seventh.ID).WaitingReason)
	assert.Zero(t, w.cooldownRows(), "falling down the chain records no cooldown either")
}

// cooldownRows counts the rows of account_cooldowns.
func (w *world) cooldownRows() int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(), `SELECT COUNT(*) FROM account_cooldowns`).Scan(&n))
	return n
}

// updatedAt is a Task's tasks.updated_at as stored.
func (w *world) updatedAt(taskID string) int64 {
	w.t.Helper()
	var at int64
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(), `SELECT updated_at FROM tasks WHERE id = ?`, taskID).
		Scan(&at))
	return at
}

// sizedAgy is a node that runs agy and said its CPUs and memory, with no cap: its CPU limits it (issue #731).
func (w *world) sizedAgy(name string, cpus int, memory int64) Node {
	w.t.Helper()
	n := w.addNode(name, 0, "agy")
	require.NoError(w.t, w.s.NodeHello(w.t.Context(), n.ID, Hello{
		WorktreeRoot: "/srv/wt", System: SystemInfo{CPUs: cpus, MemoryBytes: memory},
		Runtimes: []RuntimeInfo{{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.0.0"}},
	}))
	return n
}

// readyTask is the one Task of the list still ready.
func (w *world) readyTask(tasks []Task) Task {
	w.t.Helper()
	var ready []Task
	for _, task := range tasks {
		if t := w.task(task.ID); t.Status == TaskReady {
			ready = append(ready, t)
		}
	}
	require.Len(w.t, ready, 1)
	return ready[0]
}

// Review of PR #2068 (issue #2067): both Antigravity accounts run their three workers and both agy hosts are full by
// CPU (3 cores each, a worker asking 1). The seventh narrow Task's entry is full whatever room the hosts had, so it
// says so, and after EntryFullWait it goes down its chain to Sonnet, whose node has room, as with free hosts.
func TestReview2068FullAgyHostsStillFallBack(t *testing.T) {
	t.Parallel()

	w, _, _ := newAgyChainWorld(t, 2)
	nodes := []Node{w.sizedAgy("agy_host_1", 3, 16<<30), w.sizedAgy("agy_host_2", 3, 16<<30)}
	made := make([]NewTask, 2*agyWorkersPerAccount+1)
	for i := range made {
		made[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	tasks := w.tasks(made...)

	require.Len(t, w.schedule().Created, 2*agyWorkersPerAccount)
	seventh := w.readyTask(tasks)
	const busy = "ag/gemini-4-neon-high: 3 of 3 busy on each account"
	assert.Equal(t, busy, seventh.WaitingReason, "its entry is full, which the hosts' room does not change")

	w.advance(EntryFullWait - time.Second)
	w.aliveAll(nodes...)
	require.Empty(t, w.schedule().Created, "one second short of EntryFullWait it still waits")
	assert.Equal(t, busy, w.task(seventh.ID).WaitingReason)

	w.advance(time.Second)
	w.aliveAll(nodes...)
	next := w.schedule().Created
	require.Len(t, next, 1, "wait: %s", w.task(seventh.ID).WaitingReason)
	d := w.dispatchOf(next[0])
	assert.Equal(t, seventh.ID, d.TaskID)
	assert.Equal(t, "claude-subscription/claude-sonnet-5-5", d.Model)
	assert.Zero(t, w.cooldownRows())
}

// Issue #2067: a Task whose entry still has an account with room, but whose hosts are full, waits for a host
// (nodes_full) and keeps its model however long it waits: only a full entry goes down the chain.
func TestANotFullAgyEntryWaitsForAHost(t *testing.T) {
	t.Parallel()

	w, _, _ := newAgyChainWorld(t, 3)
	nodes := []Node{w.sizedAgy("agy_host_1", 3, 16<<30), w.sizedAgy("agy_host_2", 3, 16<<30)}
	made := make([]NewTask, 2*agyWorkersPerAccount+1)
	for i := range made {
		made[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	tasks := w.tasks(made...)

	require.Len(t, w.schedule().Created, 2*agyWorkersPerAccount)
	seventh := w.readyTask(tasks)
	assert.Equal(t, ReasonNodesFull, seventh.WaitingReason)

	w.advance(3 * time.Minute)
	w.aliveAll(nodes...)
	require.Empty(t, w.schedule().Created, "the third account has room: it waits for a host, not another model")
	assert.Equal(t, ReasonNodesFull, w.task(seventh.ID).WaitingReason)
}

// Review of PR #2068 (issue #2067): one Antigravity account runs its three workers and the other cools on a used-up
// quota. The waiting reason says what is true of each: busy on the one, cooling on the other.
func TestReview2068MixedCooldownText(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 2)
	w.tasks(NewTask{Ref: "first", Profile: "agy-worker", Spec: "first"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
	resets := t0.Add(3 * time.Hour)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{
		Class: FailureRateLimited, ResetsAt: &resets,
		Result: Result{Summary: "agy: the account is out of use", CoolingCode: CoolingUsageLimit},
	}))

	made := make([]NewTask, agyWorkersPerAccount+1)
	for i := range made {
		ref := string(rune('a' + i))
		made[i] = NewTask{Ref: ref, Profile: "agy-worker", Spec: ref}
	}
	tasks := w.tasks(made...)
	created = w.schedule().Created
	require.Len(t, created, agyWorkersPerAccount, "the account that does not cool runs three")
	for _, id := range created {
		assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(id).ConversationID).AccountRef)
	}

	assert.Equal(t, "gemini-4-neon-high: 3 of 3 busy on 1 account, 1 cooling", w.readyTask(tasks).WaitingReason)
}

// Issue #2071: when every Antigravity account of a Task's entry is cooling (rate-limited or on a usage limit, not just
// busy), roleCoolingUntil sees them and the Task goes straight down its chain to the next free entry (Sonnet), as a
// rate-limited gateway entry does.
func TestAllCoolingAgyAccountsFallDownChain(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyChainWorld(t, 2, "node_agy")

	coolAccount := func(ref string, wantAccount string, resets time.Time) {
		t.Helper()
		task := w.tasks(NewTask{Ref: ref, Runtime: "agy", Model: "ag/gemini-4-neon-high", Spec: ref})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		d := w.dispatchOf(created[0])
		require.Equal(t, task.ID, d.TaskID)
		require.Equal(t, wantAccount, w.conversation(d.ConversationID).AccountRef)
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{
			Class: FailureRateLimited, ResetsAt: &resets,
			Result: Result{Summary: "agy: the account is out of use", CoolingCode: CoolingUsageLimit},
		}))
	}

	resets1 := t0.Add(2 * time.Hour)
	resets2 := t0.Add(3 * time.Hour)
	coolAccount("cool-a", accounts[0].ID, resets1)
	coolAccount("cool-b", accounts[1].ID, resets2)

	target := w.tasks(NewTask{Ref: "target", Kind: "narrow", Spec: "work"})[0]
	sched := w.schedule()
	require.Len(t, sched.Created, 1, "wait: %s", w.task(target.ID).WaitingReason)
	d := w.dispatchOf(sched.Created[0])
	assert.Equal(t, target.ID, d.TaskID)
	assert.Equal(t, "claude-subscription/claude-sonnet-5-5", d.Model)
	require.NotNil(t, d.ChainEntry)
	assert.Equal(t, 2, *d.ChainEntry)
	assert.Empty(t, w.task(target.ID).WaitingReason)

	require.Len(t, sched.Escalations, 1)
	assert.Equal(t, EscalationFallback, sched.Escalations[0].Kind)
	assert.Equal(t, resets1.UnixMilli(), sched.Escalations[0].Until)
}

// Issue #2074: six workers hold every Antigravity slot, and the agy host still has CPU but reports under 1 GiB free
// RAM (nodes_low_memory). Because the entry is full, the seventh narrow Task reports the full entry and goes down its
// chain to Sonnet at EntryFullWait instead of staying stuck on nodes_low_memory.
func TestFullAgyEntryLowMemoryHostFallsBack(t *testing.T) {
	t.Parallel()

	w, _, _ := newAgyChainWorld(t, 2)
	node := w.sizedAgy("agy_low_mem", 12, 32*gib)

	made := make([]NewTask, 2*agyWorkersPerAccount)
	for i := range made {
		made[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	w.tasks(made...)
	require.Len(t, w.schedule().Created, 2*agyWorkersPerAccount)

	// Host still has CPU, but reports under NodeMemoryFloor available RAM.
	lowMem := SystemStats{MemoryUsedBytes: 32*gib - NodeMemoryFloor + 1}
	require.NoError(t, w.s.NodeStats(t.Context(), node.ID, lowMem))
	seventh := w.tasks(NewTask{Ref: "g", Kind: "narrow", Spec: "work"})[0]

	require.Empty(t, w.schedule().Created)
	const busy = "ag/gemini-4-neon-high: 3 of 3 busy on each account"
	assert.Equal(t, busy, w.task(seventh.ID).WaitingReason)

	w.advance(EntryFullWait - time.Second)
	w.aliveAll(node)
	require.NoError(t, w.s.NodeStats(t.Context(), node.ID, lowMem))
	require.Empty(t, w.schedule().Created, "one second short of EntryFullWait it still waits")
	assert.Equal(t, busy, w.task(seventh.ID).WaitingReason)

	w.advance(time.Second)
	w.aliveAll(node)
	require.NoError(t, w.s.NodeStats(t.Context(), node.ID, lowMem))
	next := w.schedule().Created
	require.Len(t, next, 1, "wait: %s", w.task(seventh.ID).WaitingReason)
	d := w.dispatchOf(next[0])
	assert.Equal(t, seventh.ID, d.TaskID)
	assert.Equal(t, "claude-subscription/claude-sonnet-5-5", d.Model)
	require.NotNil(t, d.ChainEntry)
	assert.Equal(t, 2, *d.ChainEntry)
	assert.Zero(t, w.cooldownRows())
}

// Issue #2074: a Task whose entry is not full (a third Antigravity account still has room) keeps its ordinary
// nodes_low_memory wait and escalates after UnplaceableAfter instead of falling down the chain.
func TestNotFullAgyEntryLowMemoryHostWaits(t *testing.T) {
	t.Parallel()

	w, _, _ := newAgyChainWorld(t, 3)
	node := w.sizedAgy("agy_low_mem", 12, 32*gib)

	made := make([]NewTask, 2*agyWorkersPerAccount)
	for i := range made {
		made[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	w.tasks(made...)
	require.Len(t, w.schedule().Created, 2*agyWorkersPerAccount)

	lowMem := SystemStats{MemoryUsedBytes: 32*gib - NodeMemoryFloor + 1}
	require.NoError(t, w.s.NodeStats(t.Context(), node.ID, lowMem))
	seventh := w.tasks(NewTask{Ref: "g", Kind: "narrow", Spec: "work"})[0]

	require.Empty(t, w.schedule().Created)
	assert.Equal(t, ReasonNodesLowMemory, w.task(seventh.ID).WaitingReason)

	w.advance(EntryFullWait)
	w.aliveAll(node)
	require.NoError(t, w.s.NodeStats(t.Context(), node.ID, lowMem))
	require.Empty(t, w.schedule().Created, "entry is not full: it waits on nodes_low_memory, not another model")
	assert.Equal(t, ReasonNodesLowMemory, w.task(seventh.ID).WaitingReason)

	w.advance(UnplaceableAfter - EntryFullWait)
	w.aliveAll(node)
	require.NoError(t, w.s.NodeStats(t.Context(), node.ID, lowMem))
	out := w.schedule()
	require.Empty(t, out.Created)
	require.Len(t, out.Escalations, 1)
	assert.Equal(t, ReasonNodesLowMemory, out.Escalations[0].Reason)
}

// Issue #2092: a Task resuming a session bound to its own account keeps that account's wait reason (usage_limit when
// its account rests on quota, accounts_cooling when its account is busy) and does not take the entry-wide full reason
// or its EntryFullWait fall-down; Tasks not bound to an account keep both.
func TestResumedTaskBoundToOwnAccountVsFullEntry(t *testing.T) {
	t.Parallel()

	answerGate := func(t *testing.T, w *world, taskID string) {
		t.Helper()
		open, err := w.s.ListQuestions(t.Context(), QuestionFilter{TaskID: taskID})
		require.NoError(t, err)
		require.Len(t, open, 1)
		_, err = w.s.AnswerQuestion(t.Context(), open[0].ID, AddressOwner, Answer{Option: choice(0)})
		require.NoError(t, err)
	}

	t.Run("two accounts: resumed keeps usage_limit, fresh shows busy and falls down", func(t *testing.T) {
		t.Parallel()

		w, accounts, nodes := newAgyChainWorld(t, 2, "node_agy")
		resumed := w.tasks(NewTask{Ref: "resumed", Kind: "narrow", Spec: "work"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)

		gate := mergeGate()
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{Gate: &gate}))

		// Meanwhile account A hits usage_limit and account B runs agyWorkersPerAccount workers.
		quotaHit := w.tasks(NewTask{Ref: "quota", Kind: "narrow", Spec: "work"})[0]
		quotaCreated := w.schedule().Created
		require.Len(t, quotaCreated, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(quotaCreated[0]).ConversationID).AccountRef)
		resets := t0.Add(3 * time.Hour)
		require.NoError(t, w.finish(w.begin(quotaCreated[0]), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
		}))
		_ = quotaHit

		busySpecs := make([]NewTask, agyWorkersPerAccount)
		for i := range busySpecs {
			busySpecs[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
		}
		w.tasks(busySpecs...)
		busyCreated := w.schedule().Created
		require.Len(t, busyCreated, agyWorkersPerAccount)
		for _, id := range busyCreated {
			assert.Equal(t, accounts[1].ID, w.conversation(w.dispatchOf(id).ConversationID).AccountRef)
		}

		// Owner answers the Gate so resumed returns to ready bound to account A; a fresh Task also arrives.
		answerGate(t, w, resumed.ID)
		fresh := w.tasks(NewTask{Ref: "fresh", Kind: "narrow", Spec: "work"})[0]

		require.Empty(t, w.schedule().Created)
		assert.Equal(t, ReasonUsageLimit, w.task(resumed.ID).WaitingReason,
			"resumed Task bound to cooling account A keeps usage_limit")
		assert.Equal(t, "ag/gemini-4-neon-high: 3 of 3 busy on 1 account, 1 cooling", w.task(fresh.ID).WaitingReason,
			"unbound Task reports the full entry")

		// After EntryFullWait, only the unbound Task falls down its chain; the resumed Task stays on account A.
		w.advance(EntryFullWait)
		w.aliveAll(nodes...)
		next := w.schedule().Created
		require.Len(t, next, 1)
		d := w.dispatchOf(next[0])
		assert.Equal(t, fresh.ID, d.TaskID)
		assert.Equal(t, "claude-subscription/claude-sonnet-5-5", d.Model)
		require.NotNil(t, d.ChainEntry)
		assert.Equal(t, 2, *d.ChainEntry)

		assert.Equal(t, TaskReady, w.task(resumed.ID).Status)
		assert.Equal(t, ReasonUsageLimit, w.task(resumed.ID).WaitingReason)
	})

	t.Run("one account busy: resumed stays on own account, fresh shows busy and falls down", func(t *testing.T) {
		t.Parallel()

		w, accounts, nodes := newAgyChainWorld(t, 1, "node_agy")
		resumed := w.tasks(NewTask{Ref: "resumed", Kind: "narrow", Spec: "work"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)

		gate := mergeGate()
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{Gate: &gate}))

		// Three workers fill the sole account while resumed is paused at its Gate.
		busySpecs := make([]NewTask, agyWorkersPerAccount)
		for i := range busySpecs {
			busySpecs[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
		}
		w.tasks(busySpecs...)
		require.Len(t, w.schedule().Created, agyWorkersPerAccount)

		answerGate(t, w, resumed.ID)
		fresh := w.tasks(NewTask{Ref: "fresh", Kind: "narrow", Spec: "work"})[0]

		require.Empty(t, w.schedule().Created)
		assert.Equal(t, ReasonAccountsCooling, w.task(resumed.ID).WaitingReason,
			"resumed Task bound to busy account keeps its own-account wait")
		assert.Equal(t, "ag/gemini-4-neon-high: 3 of 3 busy on each account", w.task(fresh.ID).WaitingReason,
			"unbound Task reports the full entry")

		w.advance(EntryFullWait)
		w.aliveAll(nodes...)
		next := w.schedule().Created
		require.Len(t, next, 1)
		d := w.dispatchOf(next[0])
		assert.Equal(t, fresh.ID, d.TaskID)
		assert.Equal(t, "claude-subscription/claude-sonnet-5-5", d.Model)
		require.NotNil(t, d.ChainEntry)
		assert.Equal(t, 2, *d.ChainEntry)

		assert.Equal(t, TaskReady, w.task(resumed.ID).Status)
		assert.Equal(t, ReasonAccountsCooling, w.task(resumed.ID).WaitingReason)
	})

	t.Run("one account on quota: resumed keeps usage_limit", func(t *testing.T) {
		t.Parallel()

		w, accounts := newAgyWorld(t, 1)
		resumed := w.tasks(NewTask{Ref: "resumed", Profile: "agy-worker", Spec: "work"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)

		gate := mergeGate()
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{Gate: &gate}))

		w.tasks(NewTask{Ref: "quota", Profile: "agy-worker", Spec: "work"})
		quotaCreated := w.schedule().Created
		require.Len(t, quotaCreated, 1)
		resets := t0.Add(3 * time.Hour)
		require.NoError(t, w.finish(w.begin(quotaCreated[0]), Outcome{
			Class:    FailureRateLimited,
			ResetsAt: &resets,
			Result:   Result{Summary: "agy: quota exhausted", CoolingCode: CoolingUsageLimit},
		}))

		answerGate(t, w, resumed.ID)
		require.Empty(t, w.schedule().Created)
		assert.Equal(t, ReasonUsageLimit, w.task(resumed.ID).WaitingReason)
	})
}
