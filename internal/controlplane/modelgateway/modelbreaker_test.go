package modelgateway_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newClockedChatGateway(
	t *testing.T, clock platform.Clock, cfg modelgateway.Config, providers ...*httptest.Server,
) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clock, platform.NewID)
	model := "name: gpt\ntargets:\n"
	for i, p := range providers {
		n := i + 1
		_, err := orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
			"name: p%d\nkind: openai_compatible\nbase_url: %s/v1\napi_key_ref: vault:p%d\nmodels: [up-%d]\n",
			n, p.URL, n, n))
		require.NoError(t, err)
		model += fmt.Sprintf("  - {provider: p%d, model: up-%d}\n", n, n)
	}

	svc := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}
			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).WithAllowPrivateProviders(true)

	_, err = svc.ApplyModel(t.Context(), model)
	require.NoError(t, err)

	_, key, err := svc.AddKey(t.Context(), "pi", []string{"gpt"}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"), cfg)
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}
}

// Scenario: primary target returns 5 consecutive 503 overloaded errors; the circuit opens and fast-skips
// directly to the second target (zero upstream calls to primary). After the 30s cooldown, a single half-open
// probe succeeds and closes the breaker so subsequent traffic returns to primary.
func TestModelBreakerFastSkipsToFallbackTargetAndRecoversOnProbe(t *testing.T) {
	t.Parallel()

	clk := newTestClock()
	var primaryHealthy atomic.Bool
	primary, primaryCalls := provider(t, func(w http.ResponseWriter, r *http.Request) {
		if primaryHealthy.Load() {
			plain(http.StatusOK, answer)(w, r)
			return
		}
		plain(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`)(w, r)
	})
	backup, backupCalls := provider(t, plain(http.StatusOK, answer))
	g := newClockedChatGateway(t, clk, modelgateway.Config{}, primary, backup)

	// 5 consecutive 503s trip the breaker on p1/up-1; each request falls back to p2/up-2.
	for range 5 {
		status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
		require.Equal(t, http.StatusOK, status, body)
	}
	assert.Equal(t, 5, primaryCalls.calls())
	assert.Equal(t, 5, backupCalls.calls())

	// While open, requests fast-skip p1/up-1 with zero upstream calls to primary.
	for range 3 {
		status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
		require.Equal(t, http.StatusOK, status, body)
	}
	assert.Equal(t, 5, primaryCalls.calls(), "open breaker must fast-skip primary without calling it")
	assert.Equal(t, 8, backupCalls.calls())

	// Advance clock past the 30s cooldown: half-open probe hits primary, succeeds, and closes the breaker.
	primaryHealthy.Store(true)
	clk.Advance(30 * time.Second)

	for range 2 {
		status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
		require.Equal(t, http.StatusOK, status, body)
	}
	assert.Equal(t, 7, primaryCalls.calls(), "half-open probe and subsequent request should use primary again")
	assert.Equal(t, 8, backupCalls.calls())
}

// Scenario: when a model has no fallback and its only target's circuit breaker opens, the gateway returns
// 503 Service Unavailable with code "model_circuit_open" and a Retry-After header without hitting upstream.
func TestModelBreakerReturns503WhenNoFallbackExists(t *testing.T) {
	t.Parallel()

	clk := newTestClock()
	failing, calls := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"upstream down"}}`))
	g := newClockedChatGateway(t, clk, modelgateway.Config{}, failing)

	for range 5 {
		status, _, _ := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
		assert.Equal(t, http.StatusServiceUnavailable, status)
	}
	assert.Equal(t, 5, calls.calls())

	// 6th call is short-circuited by the open breaker with 503 + Retry-After + model_circuit_open.
	status, headers, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
	assert.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.Equal(t, "30", headers.Get("Retry-After"))
	assert.Contains(t, body, "model_circuit_open")
	assert.Equal(t, 5, calls.calls(), "open breaker must not call upstream")
}

// Scenario: once primary's circuit breaker opens (e.g. from 5 failing calls), a brand-new Bot chat
// (with no per-chat fallback pin) fast-skips primary and serves immediately from the Bot's fallback model
// without touching primary.
func TestModelBreakerFastSkipsToBotFallbackModel(t *testing.T) {
	t.Parallel()

	clk := newTestClock()
	primary, primaryCalls := provider(t, plain(http.StatusBadGateway, `{"error":{"message":"bad gateway"}}`))
	fallback, fallbackCalls := provider(t, plain(http.StatusOK, answer))

	g := newClockedChatGateway(t, clk, modelgateway.Config{
		ChatFallbacks: func(context.Context, string, string) ([]string, error) {
			return []string{"backup"}, nil
		},
	}, primary, fallback)

	_, err := g.svc.ApplyModel(t.Context(), "name: primary\ntargets: [{provider: p1, model: up-1}]\n")
	require.NoError(t, err)
	_, err = g.svc.ApplyModel(t.Context(), "name: backup\ntargets: [{provider: p2, model: up-2}]\n")
	require.NoError(t, err)

	// 5 distinct chats each hit primary once, tripping the model-wide breaker on p1/up-1.
	for i := range 5 {
		chatID := fmt.Sprintf("chat_trip_%d", i)
		g.chat(t, chatID, "")
		_, key, err := g.svc.AddChatKey(t.Context(), chatID, "", "primary")
		require.NoError(t, err)

		status, _, body := g.call(t, key, `{"model":"primary","messages":[]}`)
		require.Equal(t, http.StatusOK, status, body)
	}
	assert.Equal(t, 5, primaryCalls.calls())
	assert.Equal(t, 5, fallbackCalls.calls())

	// A brand-new unpinned Bot chat fast-skips primary directly to backup with zero calls to primary.
	g.chat(t, "chat_fresh", "")
	_, freshKey, err := g.svc.AddChatKey(t.Context(), "chat_fresh", "", "primary")
	require.NoError(t, err)

	status, _, body := g.call(t, freshKey, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 5, primaryCalls.calls(), "brand-new chat must fast-skip primary while circuit is open")
	assert.Equal(t, 6, fallbackCalls.calls())
}

// Scenario: 4xx caller errors and single-account auth/billing/rate-limit errors (400, 401, 403, 429)
// must NEVER trip the model-wide circuit breaker, even after more than 5 consecutive occurrences.
func TestModelBreakerNeverTripsOnCallerOrAccountErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"400 bad request", http.StatusBadRequest, `{"error":{"message":"invalid prompt"}}`},
		{"401 unauthorized", http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`},
		{"403 forbidden", http.StatusForbidden, `{"error":{"message":"forbidden"}}`},
		{"429 rate limit", http.StatusTooManyRequests, `{"error":{"message":"rate limit exceeded"}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clk := newTestClock()
			upstream, calls := provider(t, plain(tc.status, tc.body))
			g := newClockedChatGateway(t, clk, modelgateway.Config{}, upstream)

			for range 7 {
				status, _, _ := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
				assert.Equal(t, tc.status, status)
			}
			assert.Equal(t, 7, calls.calls(), "non-breaker status %d must never open circuit", tc.status)
		})
	}
}

// Scenario: /v1/messages and /v1/responses also enforce the model-wide circuit breaker, fast-skipping
// degraded targets to healthy ones and returning 503 with Retry-After when no fallback exists.
func TestModelBreakerOnMessagesAndResponsesRoutes(t *testing.T) {
	t.Parallel()

	t.Run("messages fast-skips open target", func(t *testing.T) {
		t.Parallel()

		clk := newTestClock()
		failing, failingCalls := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`))
		healthy, healthyCalls := provider(t, plain(http.StatusOK, answer))
		g := newClockedChatGateway(t, clk, modelgateway.Config{}, failing, healthy)

		ask := `{"model":"gpt","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
		for range 7 {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(ask))
			req.Header.Set("Authorization", "Bearer "+g.key)
			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		}
		assert.Equal(t, 5, failingCalls.calls(), "messages route must fast-skip after 5 failures")
		assert.Equal(t, 7, healthyCalls.calls())
	})

	t.Run("messages returns Anthropic 503 when no fallback", func(t *testing.T) {
		t.Parallel()

		clk := newTestClock()
		failing, failingCalls := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`))
		g := newClockedChatGateway(t, clk, modelgateway.Config{}, failing)

		ask := `{"model":"gpt","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
		for range 5 {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(ask))
			req.Header.Set("Authorization", "Bearer "+g.key)
			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(ask))
		req.Header.Set("Authorization", "Bearer "+g.key)
		rec := httptest.NewRecorder()
		g.mux.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Equal(t, "30", rec.Header().Get("Retry-After"))
		assert.Contains(t, rec.Body.String(), "overloaded_error")
		assert.Equal(t, 5, failingCalls.calls())
	})

	t.Run("responses returns 503 when no fallback", func(t *testing.T) {
		t.Parallel()

		clk := newTestClock()
		failing, failingCalls := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`))
		g := newClockedChatGateway(t, clk, modelgateway.Config{}, failing)

		ask := `{"model":"gpt","stream":true,"input":"hi"}`
		for range 5 {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(ask))
			req.Header.Set("Authorization", "Bearer "+g.key)
			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(ask))
		req.Header.Set("Authorization", "Bearer "+g.key)
		rec := httptest.NewRecorder()
		g.mux.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Equal(t, "30", rec.Header().Get("Retry-After"))
		assert.Contains(t, rec.Body.String(), "model_circuit_open")
		assert.Equal(t, 5, failingCalls.calls())
	})
}
