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

// Scenario (issue #2067): two Antigravity accounts, seven ready narrow Tasks whose chain starts on Neon. An account
// runs up to AntigravityWorkersPerAccount agy workers, so six are placed, three under each account; the seventh waits
// and says its entry is full. Being full is not a cooldown: no account cools. After EntryFullWait from when it became
// ready, and not before, it goes down its chain to Sonnet, as a rate-limited entry does.
func TestAFullAgyEntryRunsThreeAnAccountThenFallsDownItsChain(t *testing.T) {
	t.Parallel()

	w, accounts, nodes := newAgyChainWorld(t, 2, "node_agy")
	made := make([]NewTask, 7)
	for i := range made {
		made[i] = NewTask{Ref: string(rune('a' + i)), Kind: "narrow", Spec: "work"}
	}
	tasks := w.tasks(made...)

	created := w.schedule().Created
	require.Len(t, created, 6, "three workers on each of two accounts")

	under := map[string]int{}
	for _, id := range created {
		d := w.dispatchOf(id)
		assert.Equal(t, "gemini-4-neon-high", d.Model)
		under[w.conversation(d.ConversationID).AccountRef]++
	}
	assert.Equal(t, map[string]int{accounts[0].ID: 3, accounts[1].ID: 3}, under)

	var seventh Task
	for _, task := range tasks {
		if w.task(task.ID).Status == TaskReady {
			seventh = w.task(task.ID)
		}
	}
	require.NotEmpty(t, seventh.ID)
	assert.Equal(t, "ag/gemini-4-neon-high: 3 of 3 busy on each account", seventh.WaitingReason)

	listed, err := w.s.ListAccounts(t.Context())
	require.NoError(t, err)
	for _, a := range listed {
		assert.Nil(t, a.CoolingUntil, "busy is not a cooldown: %s", a.Label)
	}
	var cooldowns int
	require.NoError(t, w.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM account_cooldowns`).Scan(&cooldowns))
	assert.Zero(t, cooldowns, "no cooldown row for a busy account")

	w.advance(EntryFullWait - time.Second)
	w.aliveAll(nodes...)
	require.Empty(t, w.schedule().Created, "it waits for a slot until EntryFullWait has passed")
	assert.Equal(t, "ag/gemini-4-neon-high: 3 of 3 busy on each account", w.task(seventh.ID).WaitingReason)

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

	require.NoError(t, w.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM account_cooldowns`).Scan(&cooldowns))
	assert.Zero(t, cooldowns, "falling down the chain records no cooldown either")
}

// Scenario (issue #2067): an Antigravity account runs at most AntigravityWorkersPerAccount agy workers across every
// node: a fourth is refused as a cooling account is, though its node has room.
func TestAFourthAgyWorkerOnOneAccountIsRefusedAcrossNodes(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 1)
	second := w.addNode("node_agy_2", 4, "agy")
	listed, err := w.s.ListNodes(t.Context())
	require.NoError(t, err)
	var first Node
	for _, n := range listed {
		if n.Name == "node_agy" {
			first = n
		}
	}
	require.NotEmpty(t, first.ID)
	nodes := []Node{first, second}

	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "agy-worker", Spec: "a"},
		NewTask{Ref: "b", Profile: "agy-worker", Spec: "b"},
		NewTask{Ref: "c", Profile: "agy-worker", Spec: "c"},
		NewTask{Ref: "d", Profile: "agy-worker", Spec: "d"},
	)

	for i, task := range tasks[:3] {
		n := nodes[i%2]
		w.alive(n)
		_, err := w.create(task.ID, DispatchSpec{
			NodeID: n.ID, Worktree: "/srv/wt/" + w.run.ID + "/" + task.ID, Runtime: "agy", AccountRef: accounts[0].ID,
		})
		require.NoError(t, err, "worker %d of 3", i+1)
	}

	n := nodes[1]
	w.alive(n)
	_, err = w.create(tasks[3].ID, DispatchSpec{
		NodeID: n.ID, Worktree: "/srv/wt/" + w.run.ID + "/" + tasks[3].ID, Runtime: "agy", AccountRef: accounts[0].ID,
	})
	require.ErrorIs(t, err, ErrCoolingDown, "a fourth worker on the account, on a node with room")

	w.aliveAll(nodes...)
	require.Empty(t, w.schedule().Created, "the scheduler gives the account no fourth worker either")
}
