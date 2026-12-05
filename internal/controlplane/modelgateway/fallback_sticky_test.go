package modelgateway_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

type stickyClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stickyClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *stickyClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newStickyChatGateway(
	t *testing.T, clock *stickyClock, cfg modelgateway.Config, providers ...*httptest.Server,
) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clock, platform.NewID)
	for i, p := range providers {
		n := i + 1
		_, err := orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
			"name: p%d\nkind: openai_compatible\nbase_url: %s/v1\napi_key_ref: vault:p%d\nmodels: [up-%d]\n",
			n, p.URL, n, n))
		require.NoError(t, err)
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

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"), cfg)
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux}
}

// Scenario (issue #1930; From: 9router-go SessionSticky): when a Bot chat falls
// back to a fallback model, it stays pinned to that fallback during the 1h
// cache-warm window even after the primary recovers, preventing mid-session
// cold cache writes. When the pinned fallback fails, the pin clears and the
// request returns to the primary (or next fallback). After 1h idle, the pin
// expires and the primary is tried first again.
func TestBotFallbackPinsDuringWarmWindowAndClearsOnFailureOrExpiry(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	var (
		primaryFails atomic.Bool
		backup1Fails atomic.Bool
	)
	primaryFails.Store(true)

	primary, primaryCalls := provider(t, func(w http.ResponseWriter, r *http.Request) {
		if primaryFails.Load() {
			plain(http.StatusServiceUnavailable, `{"error":{"message":"primary overloaded"}}`)(w, r)

			return
		}
		plain(http.StatusOK, answer)(w, r)
	})
	backup1, backup1Calls := provider(t, func(w http.ResponseWriter, r *http.Request) {
		if backup1Fails.Load() {
			plain(http.StatusServiceUnavailable, `{"error":{"message":"backup1 overloaded"}}`)(w, r)

			return
		}
		plain(http.StatusOK, answer)(w, r)
	})
	backup2, backup2Calls := provider(t, plain(http.StatusOK, answer))

	clock := &stickyClock{now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	g := newStickyChatGateway(t, clock, modelgateway.Config{
		ChatFallbacks: func(context.Context, string, string) ([]string, error) {
			return []string{"backup1", "backup2"}, nil
		},
	}, primary, backup1, backup2)

	for _, source := range []string{
		"name: primary\ntargets: [{provider: p1, model: up-1}]\n",
		"name: backup1\ntargets: [{provider: p2, model: up-2}]\n",
		"name: backup2\ntargets: [{provider: p3, model: up-3}]\n",
	} {
		_, err := g.svc.ApplyModel(ctx, source)
		require.NoError(t, err)
	}

	g.chat(t, "chat_a", "")
	_, keyA, err := g.svc.AddChatKey(ctx, "chat_a", "", "primary")
	require.NoError(t, err)

	g.chat(t, "chat_b", "")
	_, keyB, err := g.svc.AddChatKey(ctx, "chat_b", "", "primary")
	require.NoError(t, err)

	// 1. Primary fails -> chat_a falls back to backup1 and pins it.
	status, _, body := g.call(t, keyA, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "backup1", g.lastUsage(t).Model)
	assert.Equal(t, 1, primaryCalls.calls())
	assert.Equal(t, 1, backup1Calls.calls())

	// 2. Primary recovers 10 minutes later. chat_a stays pinned on backup1
	// without touching primary, while independent chat_b goes straight to primary.
	primaryFails.Store(false)
	clock.advance(10 * time.Minute)

	status, _, body = g.call(t, keyA, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "backup1", g.lastUsage(t).Model)
	assert.Equal(t, 1, primaryCalls.calls(), "pinned chat_a must not bounce back to primary")
	assert.Equal(t, 2, backup1Calls.calls())

	status, _, body = g.call(t, keyB, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "primary", g.lastUsage(t).Model)
	assert.Equal(t, 2, primaryCalls.calls(), "unpinned chat_b uses primary directly")

	// 3. Pinned backup1 fails -> pin clears, falls through to recovered primary,
	// and subsequent request goes straight to primary (unpinned).
	backup1Fails.Store(true)
	clock.advance(5 * time.Minute)

	status, _, body = g.call(t, keyA, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "primary", g.lastUsage(t).Model)
	assert.Equal(t, 3, backup1Calls.calls())
	assert.Equal(t, 3, primaryCalls.calls())

	status, _, body = g.call(t, keyA, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "primary", g.lastUsage(t).Model)
	assert.Equal(t, 3, backup1Calls.calls(), "pin cleared after backup1 failed")
	assert.Equal(t, 4, primaryCalls.calls())

	// 4. Both primary and backup1 fail -> falls back to backup2 and pins backup2.
	// Then after 1h idle, pin expires and primary is tried first again.
	primaryFails.Store(true)
	status, _, body = g.call(t, keyA, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "backup2", g.lastUsage(t).Model)
	assert.Equal(t, 1, backup2Calls.calls())

	primaryFails.Store(false)
	clock.advance(time.Hour)

	status, _, body = g.call(t, keyA, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "primary", g.lastUsage(t).Model)
	assert.Equal(t, 1, backup2Calls.calls(), "pin expired after 1h warm window")
}
