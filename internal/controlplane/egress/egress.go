// Package egress is the model gateway's node pool: which node an account's requests leave through, and which node a
// free provider's request takes next (issue #1825). It holds the rules that need the store and the clock; the node
// tunnel itself is nodeapi's, and the HTTP side is modelgateway's.
//
// The pool follows 9router-go's proxy pools: a provider's switch (internal/db/settings.go:112-124), a bound egress
// that never silently goes direct (internal/db/proxyPools.go:18-28), one round-robin cursor per provider claimed
// atomically (internal/handlers/chat/connections.go:117-230), and cooldowns keyed by provider and egress
// (internal/handlers/chat/proxy_cooldown.go).
package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Store is what the resolver needs of orchestration (orchestration.Service).
type Store interface {
	EgressEnabled(ctx context.Context, provider string) (bool, error)
	EgressNodes(ctx context.Context) ([]orchestration.EgressNode, error)
	AccountEgress(ctx context.Context, accountID string) (orchestration.AccountEgress, error)
	EgressBindings(ctx context.Context, runtime string) (map[string]int, error)
	BindAccountEgress(ctx context.Context, accountID, nodeID string, pinned bool) error
	EgressCooldowns(ctx context.Context, provider string) ([]orchestration.EgressCooldown, error)
	ParkEgress(ctx context.Context, provider, nodeID string, until time.Time, code, reason string) error
}

// Dialer opens a TCP connection through a node (nodeapi's egress stream).
type Dialer interface {
	Dial(ctx context.Context, nodeID, addr string) (net.Conn, error)
}

// ProviderOf names the provider a runtime's accounts belong to, for a caller that has only an account id
// (subscription's refresh and login checks).
type ProviderOf func(ctx context.Context, runtime string) (string, error)

// Resolver decides where a request's egress goes.
type Resolver struct {
	store      Store
	dialer     Dialer
	providerOf ProviderOf
	clock      platform.Clock
	// ipURL is the page's "what IP does the provider see" endpoint.
	ipURL string

	// assigning serializes automatic assignment, so two requests for one account cannot bind it to two nodes and
	// two new accounts cannot both take the empty node (9router-go's per-cursor claim, at the assignment level).
	assigning sync.Mutex

	// cursors holds one round-robin position per provider. A shared counter let one provider's traffic advance
	// another's (9router-go connections.go:125-130, poolRotationCursors).
	cursors   sync.Map // map[string]*atomic.Uint64
	cursorsMu sync.Mutex
}

// New returns a resolver over the store and the node dialer. ipURL is the endpoint the accounts page tests; empty is
// DefaultIPURL.
func New(store Store, dialer Dialer, providerOf ProviderOf, clock platform.Clock, ipURL string) *Resolver {
	if clock == nil {
		clock = platform.SystemClock{}
	}

	if ipURL == "" {
		ipURL = DefaultIPURL
	}

	return &Resolver{store: store, dialer: dialer, providerOf: providerOf, clock: clock, ipURL: ipURL}
}

// DefaultIPURL answers with the caller's public IP as JSON: {"ip":"…"}.
const DefaultIPURL = "https://api.ipify.org?format=json"

// EgressGrace is how long a bound node may be silent before its account is rebound: two offline windows
// (orchestration.NodeOfflineAfter), so a missed heartbeat is not a departed node. No reference rebinds; this bound
// is inference.
const EgressGrace = 2 * orchestration.NodeOfflineAfter

// NodeForAccount returns the node an account's model requests leave through, binding it when the provider's pool is
// on. An empty node means direct: the provider's switch is off. ErrEgressNoNode says the pool is on but has no node
// to take it.
func (r *Resolver) NodeForAccount(
	ctx context.Context, provider, runtime, accountID string,
) (string, error) {
	if provider == "" && r.providerOf != nil {
		var err error
		if provider, err = r.providerOf(ctx, runtime); err != nil {
			return "", err
		}
	}

	enabled, err := r.store.EgressEnabled(ctx, provider)
	if err != nil {
		return "", err
	}

	if !enabled {
		return "", nil
	}

	r.assigning.Lock()
	defer r.assigning.Unlock()

	binding, err := r.store.AccountEgress(ctx, accountID)
	if err != nil {
		return "", err
	}

	nodes, err := r.candidates(ctx)
	if err != nil {
		return "", err
	}

	if node, ok := r.keep(binding, nodes); ok {
		return node, nil
	}

	chosen, ok := r.leastLoaded(ctx, runtime, nodes)
	if !ok {
		return "", modelgateway.ErrEgressNoNode
	}

	if err := r.store.BindAccountEgress(ctx, accountID, chosen, false); err != nil {
		return "", err
	}

	return chosen, nil
}

// NodeForFree returns the next node a no-account provider's request takes. excluded is the set this turn already
// tried. An empty node means direct, which is what 9router-go's errNoUsablePool asks for when every pool is excluded.
func (r *Resolver) NodeForFree(ctx context.Context, provider string, excluded map[string]bool) (string, error) {
	enabled, err := r.store.EgressEnabled(ctx, provider)
	if err != nil {
		return "", err
	}

	if !enabled {
		return "", nil
	}

	return r.next(ctx, provider, excluded)
}

// next rotates over the provider's in-pool nodes: one cursor per provider claimed with Add(1)-1, a scan over
// the stable list (never a filtered slice, which skipped every second node), and the cooldown pass first.
func (r *Resolver) next(ctx context.Context, provider string, excluded map[string]bool) (string, error) {
	nodes, err := r.store.EgressNodes(ctx)
	if err != nil {
		return "", err
	}

	usable := make([]orchestration.EgressNode, 0, len(nodes))
	for _, n := range nodes {
		if n.InPool && (n.Active || n.Connected) {
			usable = append(usable, n)
		}
	}

	if len(usable) == 0 {
		return "", nil
	}

	cooling, err := r.cooling(ctx, provider)
	if err != nil {
		return "", err
	}

	cursor := r.cursor(provider)
	n := uint64(len(usable))

	// The claim, not a read and a later write: two concurrent callers otherwise start from the same position and
	// both take the node one of them should have had (9router-go connections.go:183-192).
	start := cursor.Add(1) - 1

	for offset := range n {
		node := usable[(start+offset)%n]
		if excluded[node.ID] || cooling[node.ID] {
			continue
		}

		r.advance(cursor, start+offset+1)

		return node.ID, nil
	}

	// Every fresh node is excluded or cooling: take any unexcluded node, as 9router-go's second pass does, so the
	// request still leaves over a node rather than the control plane's own address.
	for offset := range n {
		node := usable[(start+offset)%n]
		if excluded[node.ID] {
			continue
		}

		r.advance(cursor, start+offset+1)

		return node.ID, nil
	}

	return "", nil
}

// keep says whether the account's current binding still holds: a node in the pool and, unless the
// owner pinned it, was heard from within the grace period.
func (r *Resolver) keep(binding orchestration.AccountEgress, nodes []orchestration.EgressNode) (string, bool) {
	if binding.NodeID == "" {
		return "", false
	}

	for _, n := range nodes {
		if n.ID != binding.NodeID {
			continue
		}

		if !n.InPool || !(n.Active || n.Connected) {
			return "", false
		}

		if binding.Pinned || n.Connected || !r.stale(n) {
			return n.ID, true
		}

		return "", false
	}

	return "", false
}

// stale says a node has been silent past the grace period.
func (r *Resolver) stale(n orchestration.EgressNode) bool {
	if n.LastSeenAt == nil {
		return true
	}

	return r.clock.Now().Sub(*n.LastSeenAt) > EgressGrace
}

// candidates are the nodes an automatic binding may take: in the pool. A node heard from recently is
// preferred by leastLoaded, but an offline one is still a candidate: the request cools the account rather than
// sending it direct, and the account is rebound once the node stays away past EgressGrace.
func (r *Resolver) candidates(ctx context.Context) ([]orchestration.EgressNode, error) {
	nodes, err := r.store.EgressNodes(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]orchestration.EgressNode, 0, len(nodes))
	for _, n := range nodes {
		if n.InPool && (n.Active || n.Connected) {
			out = append(out, n)
		}
	}

	return out, nil
}

// leastLoaded picks the in-pool node with the fewest accounts of the runtime, the first heard from among equals so
// an offline node is not chosen while a live one is free; ties by name and id, so the pick is stable.
func (r *Resolver) leastLoaded(
	ctx context.Context, runtime string, nodes []orchestration.EgressNode,
) (string, bool) {
	if len(nodes) == 0 {
		return "", false
	}

	counts, err := r.store.EgressBindings(ctx, runtime)
	if err != nil {
		return "", false
	}

	live := make([]orchestration.EgressNode, 0, len(nodes))
	for _, n := range nodes {
		if n.Connected {
			live = append(live, n)
		}
	}

	if len(live) > 0 {
		nodes = live
	}

	best := nodes[0]
	for _, n := range nodes[1:] {
		if lessLoaded(n, best, counts) {
			best = n
		}
	}

	return best.ID, true
}

// lessLoaded orders by bound accounts, then name, then id.
func lessLoaded(a, b orchestration.EgressNode, counts map[string]int) bool {
	ca, cb := counts[a.ID], counts[b.ID]
	if ca != cb {
		return ca < cb
	}

	if a.Name != b.Name {
		return a.Name < b.Name
	}

	return a.ID < b.ID
}

// cursor is the provider's own round-robin position.
func (r *Resolver) cursor(provider string) *atomic.Uint64 {
	if c, ok := r.cursors.Load(provider); ok {
		cursor, _ := c.(*atomic.Uint64)
		if cursor != nil {
			return cursor
		}
	}

	r.cursorsMu.Lock()
	defer r.cursorsMu.Unlock()

	raw, _ := r.cursors.LoadOrStore(provider, new(atomic.Uint64))
	cursor, _ := raw.(*atomic.Uint64)

	return cursor
}

// advance records that every position below target was considered. It only moves forward: a slower caller whose
// scan landed earlier must not pull the cursor back over positions a faster caller consumed (9router-go
// advancePoolCursorPast).
func (r *Resolver) advance(cursor *atomic.Uint64, target uint64) {
	for {
		current := cursor.Load()
		if current >= target || cursor.CompareAndSwap(current, target) {
			return
		}
	}
}

// cooling is the set of nodes parked for the provider now.
func (r *Resolver) cooling(ctx context.Context, provider string) (map[string]bool, error) {
	cooldowns, err := r.store.EgressCooldowns(ctx, provider)
	if err != nil {
		return nil, err
	}

	out := make(map[string]bool, len(cooldowns))
	for _, c := range cooldowns {
		if c.Until.After(r.clock.Now()) {
			out[c.NodeID] = true
		}
	}

	return out, nil
}

// Park keeps a node out of a provider's rotation until a time.
func (r *Resolver) Park(
	ctx context.Context, provider, nodeID string, until time.Time, code modelgateway.CoolingCode, reason string,
) error {
	return r.store.ParkEgress(ctx, provider, nodeID, until, string(code), reason)
}

// Dial opens a connection to addr through the node.
func (r *Resolver) Dial(ctx context.Context, nodeID, addr string) (net.Conn, error) {
	return r.dialer.Dial(ctx, nodeID, addr)
}

// NodeForAccountID is NodeForAccount for a caller with only an account id (subscription's refresh and login checks):
// the provider is the one of the account's runtime.
func (r *Resolver) NodeForAccountID(ctx context.Context, accountID string) (string, error) {
	binding, err := r.store.AccountEgress(ctx, accountID)
	if err != nil {
		return "", err
	}

	provider := ""
	if r.providerOf != nil {
		if provider, err = r.providerOf(ctx, binding.Runtime); err != nil {
			return "", err
		}
	}

	if provider == "" {
		return binding.NodeID, nil
	}

	return r.NodeForAccount(ctx, provider, binding.Runtime, accountID)
}

// EgressIP is what test returns.
type EgressIP struct {
	IP      string
	Node    string
	NodeID  string
	Elapsed time.Duration
}

// Test dials the IP echo endpoint through the account's node and returns the address the provider would see. A
// direct account, or one with the pool off, is tested from the control plane's own address.
func (r *Resolver) Test(ctx context.Context, accountID string) (EgressIP, error) {
	binding, err := r.store.AccountEgress(ctx, accountID)
	if err != nil {
		return EgressIP{}, err
	}

	start := r.clock.Now()
	out := EgressIP{NodeID: binding.NodeID}

	if binding.NodeID == "" {
		client := &http.Client{Timeout: 15 * time.Second}

		ip, err := echoIP(ctx, client, r.ipURL)
		out.IP, out.Elapsed = ip, r.clock.Now().Sub(start)

		return out, err
	}

	nodes, err := r.store.EgressNodes(ctx)
	if err != nil {
		return EgressIP{}, err
	}

	for _, n := range nodes {
		if n.ID == binding.NodeID {
			out.Node = n.Name
		}
	}

	conn, err := r.dialer.Dial(ctx, binding.NodeID, targetOf(r.ipURL))
	if err != nil {
		return out, fmt.Errorf("reaching node %s: %w", binding.NodeID, err)
	}

	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			// One connection, never pooled: the tunnel ends with this test.
			DisableKeepAlives: true,
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return conn, nil
			},
		},
	}

	ip, err := echoIP(ctx, client, r.ipURL)
	out.IP, out.Elapsed = ip, r.clock.Now().Sub(start)

	return out, err
}

// targetOf is the host:port of a URL, 443 or 80 when it names none.
func targetOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}

	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}

	return net.JoinHostPort(u.Hostname(), port)
}

// echoIP reads the address from the endpoint's answer: its `ip` field when it is JSON, else the trimmed body.
func echoIP(ctx context.Context, client *http.Client, raw string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", err
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck // Read only.

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the IP endpoint answered %s", resp.Status)
	}

	if ip := jsonIP(body); ip != "" {
		return ip, nil
	}

	ip := strings.TrimSpace(string(body))
	if ip == "" || strings.ContainsAny(ip, " \n\t\"{}") {
		return "", errors.New("the IP endpoint answered no address")
	}

	return ip, nil
}

// jsonIP reads {"ip":"…"} without pulling encoding/json into this hot path's callers.
func jsonIP(body []byte) string {
	const key = `"ip"`

	text := string(body)
	i := strings.Index(text, key)
	if i < 0 {
		return ""
	}

	rest := strings.TrimSpace(text[i+len(key):])
	if !strings.HasPrefix(rest, ":") {
		return ""
	}

	rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
	if !strings.HasPrefix(rest, `"`) {
		return ""
	}

	end := strings.Index(rest[1:], `"`)
	if end < 0 {
		return ""
	}

	return rest[1 : 1+end]
}
