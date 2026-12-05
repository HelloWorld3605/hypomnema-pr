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
