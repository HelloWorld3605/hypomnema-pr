package modelgateway_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// fakeEgress is a node pool in the test: it names a node and dials the target through it (or fails).
type fakeEgress struct {
	node    string
	err     error
	dials   atomic.Int64
	exclude []map[string]bool
	free    []string
}

func (e *fakeEgress) NodeForAccount(context.Context, string, string, string) (string, error) {
	return e.node, nil
}

func (e *fakeEgress) NodeForFree(_ context.Context, _ string, excluded map[string]bool) (string, error) {
	e.exclude = append(e.exclude, excluded)
	if len(e.free) == 0 {
		return "", nil
	}

	for _, node := range e.free {
		if !excluded[node] {
			return node, nil
		}
	}

	return "", nil
}

func (e *fakeEgress) Dial(ctx context.Context, node, addr string) (net.Conn, error) {
	e.dials.Add(1)

	if e.err != nil {
		return nil, e.err
	}

	return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
}

func (e *fakeEgress) Park(context.Context, string, string, time.Time, modelgateway.CoolingCode, string) error {
	return nil
}

// Scenario: an account's request leaves through its node, and a node that cannot be reached cools the account and
// never falls back to the control plane's own address (issue #1825).
func TestAnAccountsRequestLeavesThroughItsNode(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, stream(claudeHello...))
	pool := &fakeEgress{node: "node_a"}
	g := newClaudeGateway(t, backend, &accounts{}, func(cfg *modelgateway.Config) { cfg.Egress = pool })

	status, _, body := g.call(t, g.key, askClaude+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Positive(t, pool.dials.Load(), "the request was dialed through the node")
	_, sent := got.last(t)
	assert.NotEmpty(t, sent, "the backend saw it")
}

func TestAnUnreachableNodeCoolsTheAccountInsteadOfGoingDirect(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, stream(claudeHello...))
	pool := &fakeEgress{node: "node_a", err: errors.New("node gone")}
	accounts := &accounts{}
	g := newClaudeGateway(t, backend, accounts, func(cfg *modelgateway.Config) { cfg.Egress = pool })

	status, _, body := g.call(t, g.key, askClaude+`,"stream":true}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	got.mu.Lock()
	reached := len(got.bodies)
	got.mu.Unlock()
	assert.Zero(t, reached, "nothing reached the provider directly")
	assert.NotEmpty(t, accounts.cooled, "the account cooled")
	assert.Equal(t, modelgateway.CoolingUnknown, accounts.codes["acc_1"])
}

// Scenario: a free provider's 429 parks that node for that provider and the same request retries the next node; the
// answer comes back with no account involved.
func TestAFreeTierRefusalRetriesTheNextNodeInTheSameRequest(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64

	relay := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy, _ := url.Parse(r.Header.Get("X-Opencode-Relay-Proxy"))

		n := hits.Add(1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"FreeUsageLimitError","message":"free usage limit"}}`))

			return
		}

		assert.NotNil(t, proxy, "the relay got the node's proxy")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})

	pool := &fakeEgress{free: []string{"node_a", "node_b"}}
	g := newFreeGateway(t, relay, func(cfg *modelgateway.Config) {
		cfg.Egress = pool
		cfg.EgressRelayProxy = func(node string) string { return "http://" + node + ":pass@127.0.0.1:1" }
	})

	ask := `{"model":"opencode-free/hy4-flash-free","messages":[{"role":"user","content":"hi"}],"stream":true}`
	status, _, body := g.call(t, g.key, ask)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, int64(2), hits.Load())
}
