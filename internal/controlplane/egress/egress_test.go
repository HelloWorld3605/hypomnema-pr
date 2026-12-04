package egress_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

type dialer struct{ target string }

func (d dialer) Dial(ctx context.Context, _, addr string) (net.Conn, error) {
	if d.target != "" {
		addr = d.target
	}

	return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
}

type world struct {
	t       *testing.T
	svc     *orchestration.Service
	res     *egress.Resolver
	clock   *clock
	nodes   []orchestration.Node
	account orchestration.Account
	dial    dialer
}

func newWorld(t *testing.T) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	w := &world{t: t, clock: &clock{now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}}
	n := 0
	w.svc = orchestration.New(db, w.clock, func(prefix string) string {
		n++

		return fmt.Sprintf("%s_%04d", prefix, n)
	})
	w.res = egress.New(w.svc, w.dial, func(context.Context, string) (string, error) {
		return "claude-subscription", nil
	}, w.clock, "")

	return w
}

func (w *world) addNode(name string) orchestration.Node {
	w.t.Helper()

	node, _, err := w.svc.AddNode(w.t.Context(), name, 0)
	require.NoError(w.t, err)
	require.NoError(w.t, w.svc.NodeHello(w.t.Context(), node.ID,
		orchestration.Hello{WorktreeRoot: "/srv/wt", Runtimes: []orchestration.RuntimeInfo{{Runtime: "claude"}}}))

	w.nodes = append(w.nodes, node)

	return node
}

func (w *world) addAccount(label string) orchestration.Account {
	w.t.Helper()

	a, err := w.svc.AddAccount(w.t.Context(), "claude", label)
	require.NoError(w.t, err)

	return a
}

func (w *world) switchOn(provider string) {
	w.t.Helper()
	require.NoError(w.t, w.svc.SetEgressEnabled(w.t.Context(), provider, "claude", true))
}

func TestAccountIsBoundAutomaticallySpreadAndSticky(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a, b, c := w.addNode("node_a"), w.addNode("node_b"), w.addNode("node_c")
	w.switchOn("claude-subscription")

	names := map[string]string{a.ID: a.Name, b.ID: b.Name, c.ID: c.Name}

	bound := map[string]string{}

	for i, label := range []string{"one", "two", "three"} {
		acc := w.addAccount(label)

		node, err := w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
		require.NoError(t, err)
		require.NotEmpty(t, node)
		bound[node] = label

		if i == 0 {
			w.account = acc

			again, err := w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
			require.NoError(t, err)
			assert.Equal(t, node, again, "sticky across requests")
		}
	}

	assert.Len(t, bound, 3, "three accounts spread over three nodes: %v (%v)", bound, names)
}

func TestTurningTheSwitchOnBindsExistingAccountsAtOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.addNode("node_a")
	w.addNode("node_b")
	one := w.addAccount("one")
	two := w.addAccount("two")

	w.switchOn("claude-subscription")

	for _, account := range []orchestration.Account{one, two} {
		binding, err := w.svc.AccountEgress(t.Context(), account.ID)
		require.NoError(t, err)
		assert.NotEmpty(t, binding.NodeID, "the owner's one action binds it without a request")
	}

	history, err := w.svc.AccountEgressHistory(t.Context(), one.ID, 10)
	require.NoError(t, err)
	require.NotEmpty(t, history)
	assert.Equal(t, orchestration.EgressBound, history[0].Kind)
}

func TestOverrideWinsAndSwitchOffSendsEveryAccountDirect(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a, b := w.addNode("node_a"), w.addNode("node_b")
	acc := w.addAccount("one")
	w.switchOn("claude-subscription")

	require.NoError(t, w.svc.BindAccountEgress(t.Context(), acc.ID, b.ID, true))

	got, err := w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
	require.NoError(t, err)
	assert.Equal(t, b.ID, got, "the owner's override wins")

	// Even when the pinned node is out of the pool it is not silently replaced while pinned; turning the switch off
	// clears everything.
	require.NoError(t, w.svc.SetEgressEnabled(t.Context(), "claude-subscription", "claude", false))

	got, err = w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
	require.NoError(t, err)
	assert.Empty(t, got, "off means direct")

	binding, err := w.svc.AccountEgress(t.Context(), acc.ID)
	require.NoError(t, err)
	assert.Empty(t, binding.NodeID)

	history, err := w.svc.AccountEgressHistory(t.Context(), acc.ID, 10)
	require.NoError(t, err)
	require.NotEmpty(t, history)
	assert.Equal(t, orchestration.EgressUnbound, history[0].Kind)
	assert.Equal(t, b.ID, history[0].PreviousNodeID)

	_ = a
}

func TestNodeLeavingThePoolRebindsAndSaysSoInTheHistory(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a, b := w.addNode("node_a"), w.addNode("node_b")
	acc := w.addAccount("one")
	w.switchOn("claude-subscription")

	require.NoError(t, w.svc.BindAccountEgress(t.Context(), acc.ID, a.ID, false))

	// The owner leaves node_a out of the pool.
	require.NoError(t, w.svc.SetNodeEgress(t.Context(), a.ID, false))

	got, err := w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
	require.NoError(t, err)
	assert.Equal(t, b.ID, got, "an account whose node left the pool is rebound")

	history, err := w.svc.AccountEgressHistory(t.Context(), acc.ID, 10)
	require.NoError(t, err)
	require.NotEmpty(t, history)
	assert.Equal(t, orchestration.EgressRebound, history[0].Kind)
	assert.Equal(t, a.ID, history[0].PreviousNodeID)
	assert.Equal(t, b.ID, history[0].NodeID)
}

func TestASilentNodeIsKeptWithinTheGraceAndReboundAfterIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a := w.addNode("node_a")
	acc := w.addAccount("one")
	b := w.addNode("node_b")
	w.switchOn("claude-subscription")

	require.NoError(t, w.svc.BindAccountEgress(t.Context(), acc.ID, a.ID, false))

	// A goes silent, but only for a moment: the binding holds, and the account will cool on the failed dial rather
	// than be sent direct.
	w.clock.now = w.clock.now.Add(egress.EgressGrace - time.Second)

	got, err := w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
	require.NoError(t, err)
	assert.Equal(t, a.ID, got, "inside the grace period the binding is kept")

	w.clock.now = w.clock.now.Add(3 * time.Second)

	got, err = w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
	require.NoError(t, err)
	assert.Equal(t, b.ID, got, "past the grace period it is rebound")
}

func TestFreeRotationClaimsOneNodePerCaller(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	const nodes = 32

	for i := range nodes {
		w.addNode(fmt.Sprintf("node_%02d", i))
	}

	w.switchOn("opencode-free")

	var (
		start  = make(chan struct{})
		wg     sync.WaitGroup
		mu     sync.Mutex
		picked = make([]string, 0, nodes)
	)

	for range nodes {
		wg.Add(1)

		go func() {
			defer wg.Done()
			<-start

			id, err := w.res.NodeForFree(t.Context(), "opencode-free", nil)
			if err != nil {
				return
			}

			mu.Lock()
			picked = append(picked, id)
			mu.Unlock()
		}()
	}

	close(start)
	wg.Wait()

	seen := map[string]bool{}
	for _, id := range picked {
		seen[id] = true
	}

	assert.Len(t, picked, nodes)
	assert.Len(t, seen, nodes, "concurrent callers must not share a node")
}

func TestRotationDoesNotSkipEverySecondNodeAndRespectsExclusions(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	var ids []string

	for _, name := range []string{"node_a", "node_b", "node_c"} {
		ids = append(ids, w.addNode(name).ID)
	}

	w.switchOn("opencode-free")

	excluded := map[string]bool{}
	order := make([]string, 0, 3)

	for range 3 {
		id, err := w.res.NodeForFree(t.Context(), "opencode-free", excluded)
		require.NoError(t, err)
		excluded[id] = true
		order = append(order, id)
	}

	assert.ElementsMatch(t, ids, order, "a walk over the stable list reaches every node")

	all := map[string]bool{ids[0]: true, ids[1]: true, ids[2]: true}
	direct, err := w.res.NodeForFree(t.Context(), "opencode-free", all)
	require.NoError(t, err)
	assert.Empty(t, direct, "every node excluded means direct")
}

func TestEachProviderHasItsOwnCursor(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a := w.addNode("node_a")
	b := w.addNode("node_b")
	c := w.addNode("node_c")

	require.NoError(t, w.svc.SetEgressEnabled(t.Context(), "opencode-free", "", true))
	require.NoError(t, w.svc.SetEgressEnabled(t.Context(), "openrouter", "", true))

	first, err := w.res.NodeForFree(t.Context(), "opencode-free", nil)
	require.NoError(t, err)
	second, err := w.res.NodeForFree(t.Context(), "opencode-free", nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{a.ID, b.ID}, []string{first, second})

	// Another provider's turn must not advance opencode-free's cursor.
	other, err := w.res.NodeForFree(t.Context(), "openrouter", nil)
	require.NoError(t, err)
	assert.Equal(t, a.ID, other, "a fresh provider starts at the first node")

	third, err := w.res.NodeForFree(t.Context(), "opencode-free", nil)
	require.NoError(t, err)
	assert.Equal(t, c.ID, third, "opencode-free goes on where it was")
}

func TestCooldownsArePerProviderAndNode(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a, b := w.addNode("node_a"), w.addNode("node_b")

	require.NoError(t, w.svc.SetEgressEnabled(t.Context(), "opencode-free", "", true))
	require.NoError(t, w.svc.SetEgressEnabled(t.Context(), "openrouter", "", true))

	require.NoError(t, w.res.Park(t.Context(), "opencode-free", a.ID,
		w.clock.now.Add(6*time.Hour), modelgateway.CoolingUsageLimit, "free tier"))

	for range 4 {
		id, err := w.res.NodeForFree(t.Context(), "opencode-free", nil)
		require.NoError(t, err)
		assert.Equal(t, b.ID, id, "p1 skips its parked node")
	}

	seen := map[string]bool{}
	for range 4 {
		id, err := w.res.NodeForFree(t.Context(), "openrouter", nil)
		require.NoError(t, err)
		seen[id] = true
	}

	assert.True(t, seen[a.ID], "p1's cooldown must not shrink p2's pool")
	assert.True(t, seen[b.ID])
}

func TestEgressTestReadsTheAddressThroughTheNode(t *testing.T) {
	t.Parallel()

	var seen []string

	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("X-Node"))

		_ = json.NewEncoder(w).Encode(map[string]string{"ip": "203.0.113.7"})
	}))
	t.Cleanup(echo.Close)

	host, port, err := net.SplitHostPort(echo.Listener.Addr().String())
	require.NoError(t, err)

	w := newWorld(t)
	w.addNode("node_a")
	w.dial = dialer{target: net.JoinHostPort(host, port)}
	w.res = egress.New(w.svc, w.dial, func(context.Context, string) (string, error) {
		return "claude-subscription", nil
	}, platform.SystemClock{}, "http://"+echo.Listener.Addr().String()+"/")

	acc := w.addAccount("one")
	w.switchOn("claude-subscription")
	require.NoError(t, w.svc.BindAccountEgress(t.Context(), acc.ID, w.nodes[0].ID, false))

	got, err := w.res.Test(t.Context(), acc.ID)
	require.NoError(t, err)
	assert.Equal(t, "203.0.113.7", got.IP)
	assert.Equal(t, "node_a", got.Node)
	assert.NotZero(t, got.Elapsed)
}

func TestADrainedNodeStillLendsItsAddress(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a, b := w.addNode("node_a"), w.addNode("node_b")
	off := w.addNode("node_off")
	acc := w.addAccount("one")
	w.switchOn("claude-subscription")
	require.NoError(t, w.svc.SetEgressEnabled(t.Context(), "opencode-free", "", true))

	require.NoError(t, w.svc.DrainNode(t.Context(), a.ID))
	require.NoError(t, w.svc.DrainNode(t.Context(), b.ID))
	require.NoError(t, w.svc.SetNodeEgress(t.Context(), off.ID, false))

	got, err := w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
	require.NoError(t, err)
	assert.Contains(t, []string{a.ID, b.ID}, got, "a drained node takes the binding; one with the switch off does not")

	seen := map[string]bool{}
	for range 4 {
		id, err := w.res.NodeForFree(t.Context(), "opencode-free", nil)
		require.NoError(t, err)
		seen[id] = true
	}

	assert.Equal(t, map[string]bool{a.ID: true, b.ID: true}, seen, "rotation covers drained nodes only")
}

func TestADrainedNodeThatIsOfflineLendsNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	live, gone := w.addNode("node_live"), w.addNode("node_gone")
	acc := w.addAccount("one")
	w.switchOn("claude-subscription")
	require.NoError(t, w.svc.SetEgressEnabled(t.Context(), "opencode-free", "", true))

	require.NoError(t, w.svc.DrainNode(t.Context(), live.ID))
	require.NoError(t, w.svc.DrainNode(t.Context(), gone.ID))

	// Only the first keeps its connection past the offline window.
	w.clock.now = w.clock.now.Add(orchestration.NodeOfflineAfter + time.Minute)
	require.NoError(t, w.svc.NodeHello(t.Context(), live.ID,
		orchestration.Hello{WorktreeRoot: "/srv/wt", Runtimes: []orchestration.RuntimeInfo{{Runtime: "claude"}}}))

	got, err := w.res.NodeForAccount(t.Context(), "claude-subscription", "claude", acc.ID)
	require.NoError(t, err)
	assert.Equal(t, live.ID, got)

	for range 4 {
		id, err := w.res.NodeForFree(t.Context(), "opencode-free", nil)
		require.NoError(t, err)
		assert.Equal(t, live.ID, id)
	}
}
