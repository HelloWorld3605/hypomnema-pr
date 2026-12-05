package modelgateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type mutableClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *mutableClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

func newGatewayWithClock(t *testing.T, clk *mutableClock, upstreamURL string) (*modelgateway.Service, *sql.DB) {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clk, platform.NewID)

	base := upstreamURL
	if base == "" {
		base = "https://router.example/v1"
	}

	_, err = orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
		"name: router\nkind: openai_compatible\nbase_url: %s\napi_key_ref: vault:router\nmodels: [small]\n", base))
	require.NoError(t, err)

	entry, err := vault.GenerateKey("test")
	require.NoError(t, err)
	keyring, err := vault.ParseKeyring(entry, "test")
	require.NoError(t, err)
	kv := vault.New(db, clk, platform.NewID, keyring, nil)

	n := 0
	g := modelgateway.New(db, clk, func(prefix string) string {
		n++

		return fmt.Sprintf("%s_%04d", prefix, n)
	}, func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
		p, err := orch.Profiles().GetProvider(ctx, name)
		if err != nil {
			return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
		}

		return modelgateway.ProviderInfo{
			Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
		}, nil
	}, func(context.Context, string) (string, error) { return "upstream-token", nil }).
		WithKeyVault(kv).WithAllowPrivateProviders(true)

	_, err = g.ApplyModel(t.Context(), "name: small\ntargets: [{provider: router, model: small}]\n")
	require.NoError(t, err)

	return g, db
}

func int64Ptr(v int64) *int64 { return &v }

// Scenario: rotating a gateway key replaces its secret and vault version in place while preserving its id,
// name, scopes, policies, and usage history; the old secret stops working immediately.
func TestRotateKeyInPlace(t *testing.T) {
	t.Parallel()

	clk := &mutableClock{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	g, db := newGatewayWithClock(t, clk, "")
	ctx := t.Context()

	exp := clk.Now().Add(24 * time.Hour)
	created, firstSecret, err := g.AddOwnerKey(ctx, "laptop", []string{"small"}, nil, modelgateway.KeyRouting{},
		modelgateway.KeyPolicy{
			ExpiresAt: &exp, RPMLimit: int64Ptr(30), TPMLimit: int64Ptr(10000), TokenQuota: int64Ptr(50000),
		})
	require.NoError(t, err)

	// Seed a usage row to verify history stays attached to the same key ID.
	_, err = db.ExecContext(ctx, `INSERT INTO gateway_usage (
		id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		prompt_tokens, completion_tokens, duration_ms, created_at
	) VALUES ('gwu_1', ?, 'small', 'router', 'small', 0, 1, 'ok', 200, 100, 50, 12, ?)`,
		created.ID, clk.Now().UnixMilli())
	require.NoError(t, err)

	rotated, secondSecret, err := g.RotateKey(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, created.ID, rotated.ID)
	assert.Equal(t, created.Name, rotated.Name)
	assert.Equal(t, created.Models, rotated.Models)
	assert.Equal(t, created.RPMLimit, rotated.RPMLimit)
	assert.Equal(t, created.TPMLimit, rotated.TPMLimit)
	assert.Equal(t, created.TokenQuota, rotated.TokenQuota)
	require.NotNil(t, rotated.ExpiresAt)
	assert.Equal(t, exp.UTC(), rotated.ExpiresAt.UTC())
	assert.NotEqual(t, firstSecret, secondSecret)
	assert.Regexp(t, `^hyp_gateway_v1_`, secondSecret)

	// Old secret is rejected; new secret authenticates.
	_, err = g.Authenticate(ctx, firstSecret)
	require.ErrorIs(t, err, modelgateway.ErrUnauthorized)

	authed, err := g.Authenticate(ctx, secondSecret)
	require.NoError(t, err)
	assert.Equal(t, created.ID, authed.ID)

	// Vault returns the newly rotated secret.
	stored, err := g.KeyValue(ctx, created.ID)
	require.NoError(t, err)
	assert.Equal(t, secondSecret, stored)

	// Historical usage row still belongs to the key.
	var usageCount int
	err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gateway_usage WHERE key_id = ?`, created.ID).Scan(&usageCount)
	require.NoError(t, err)
	assert.Equal(t, 1, usageCount)

	// Revoking prevents further rotation.
	require.NoError(t, g.RevokeKey(ctx, created.ID))
	_, _, err = g.RotateKey(ctx, created.ID)
	require.ErrorIs(t, err, modelgateway.ErrNotFound)
}

// Scenario: an expired gateway key is rejected with 401 expired_api_key once its expires_at passes.
func TestKeyExpirationRejectedWith401(t *testing.T) {
	t.Parallel()

	clk := &mutableClock{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	g, _ := newGatewayWithClock(t, clk, "")
	ctx := t.Context()

	exp := clk.Now().Add(10 * time.Minute)
	k, secret, err := g.AddOwnerKey(ctx, "temp-key", nil, nil, modelgateway.KeyRouting{},
		modelgateway.KeyPolicy{ExpiresAt: &exp})
	require.NoError(t, err)
	require.NotNil(t, k.ExpiresAt)

	mux := http.NewServeMux()
	modelgateway.NewServer(g, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{}).Register(mux)

	callModels := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		return rec
	}

	assert.Equal(t, http.StatusOK, callModels().Code)

	clk.Advance(10 * time.Minute)

	_, err = g.Authenticate(ctx, secret)
	require.ErrorIs(t, err, modelgateway.ErrUnauthorized)
	require.ErrorIs(t, err, modelgateway.ErrKeyExpired)

	rec := callModels()
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Contains(t, rec.Body.String(), `"code":"expired_api_key"`)
}

// Scenario: per-key RPM, TPM, and token_quota limits are enforced with 429; RPM/TPM include Retry-After and
// recover after the 1-minute sliding window, while token_quota recovers when ResetKeyQuota advances the watermark
// without deleting historical usage rows.
func TestKeyRateLimitsAndWatermarkQuotaReset(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl_1",
			"object":  "chat.completion",
			"created": 1700000000,
			"model":   "small",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 60, "completion_tokens": 40, "total_tokens": 100},
		})
	}))
	t.Cleanup(upstream.Close)

	clk := &mutableClock{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	g, db := newGatewayWithClock(t, clk, upstream.URL)
	ctx := t.Context()

	mux := http.NewServeMux()
	modelgateway.NewServer(g, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{}).Register(mux)

	postChat := func(secret string) *httptest.ResponseRecorder {
		body := bytes.NewBufferString(`{"model":"small","messages":[{"role":"user","content":"hi"}]}`)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", body)
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		return rec
	}

	// 1. RPM enforcement (limit 2 req/min).
	_, rpmSecret, err := g.AddOwnerKey(ctx, "rpm-key", nil, nil, modelgateway.KeyRouting{},
		modelgateway.KeyPolicy{RPMLimit: int64Ptr(2)})
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, postChat(rpmSecret).Code)
	assert.Equal(t, http.StatusOK, postChat(rpmSecret).Code)

	blocked := postChat(rpmSecret)
	assert.Equal(t, http.StatusTooManyRequests, blocked.Code)
	assert.Contains(t, blocked.Body.String(), `"code":"rate_limit_exceeded"`)
	retrySecs, err := strconv.Atoi(blocked.Header().Get("Retry-After"))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, retrySecs, 1)

	// GET /v1/models is not blocked by RPM.
	getModels := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/models", nil)
	getModels.Header.Set("Authorization", "Bearer "+rpmSecret)
	recModels := httptest.NewRecorder()
	mux.ServeHTTP(recModels, getModels)
	assert.Equal(t, http.StatusOK, recModels.Code)

	// Advancing past 1 minute resets the RPM sliding window.
	clk.Advance(61 * time.Second)
	assert.Equal(t, http.StatusOK, postChat(rpmSecret).Code)

	// 2. TPM enforcement (limit 150 tok/min; each call uses 100 tokens).
	_, tpmSecret, err := g.AddOwnerKey(ctx, "tpm-key", nil, nil, modelgateway.KeyRouting{},
		modelgateway.KeyPolicy{TPMLimit: int64Ptr(150)})
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, postChat(tpmSecret).Code) // 100 tokens recorded
	assert.Equal(t, http.StatusOK, postChat(tpmSecret).Code) // 200 tokens recorded
	tpmBlocked := postChat(tpmSecret)
	assert.Equal(t, http.StatusTooManyRequests, tpmBlocked.Code)
	assert.Contains(t, tpmBlocked.Body.String(), `"code":"rate_limit_exceeded"`)
	assert.NotEmpty(t, tpmBlocked.Header().Get("Retry-After"))

	clk.Advance(61 * time.Second)
	assert.Equal(t, http.StatusOK, postChat(tpmSecret).Code)

	// 3. Token quota + watermark reset without deleting usage history.
	quotaKey, quotaSecret, err := g.AddOwnerKey(ctx, "quota-key", nil, nil, modelgateway.KeyRouting{},
		modelgateway.KeyPolicy{TokenQuota: int64Ptr(100)})
	require.NoError(t, err)

	assert.Equal(t, http.StatusOK, postChat(quotaSecret).Code) // uses 100 tokens -> reaches quota
	quotaBlocked := postChat(quotaSecret)
	assert.Equal(t, http.StatusTooManyRequests, quotaBlocked.Code)
	assert.Contains(t, quotaBlocked.Body.String(), `"code":"token_quota_exceeded"`)

	// Advance clock by 1s and reset quota watermark.
	clk.Advance(time.Second)
	resetKey, err := g.ResetKeyQuota(ctx, quotaKey.ID)
	require.NoError(t, err)
	require.NotNil(t, resetKey.QuotaResetAt)

	// Subsequent request succeeds and historical usage rows are preserved.
	assert.Equal(t, http.StatusOK, postChat(quotaSecret).Code)

	var totalRows int
	err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gateway_usage WHERE key_id = ?`, quotaKey.ID).Scan(&totalRows)
	require.NoError(t, err)
	assert.Equal(t, 2, totalRows, "resetting quota must not delete historical usage rows")
}

// Scenario: UpdateKey sets and clears policy fields (expires_at, rpm_limit, tpm_limit, token_quota).
func TestUpdateKeyPolicyFields(t *testing.T) {
	t.Parallel()

	clk := &mutableClock{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	g, _ := newGatewayWithClock(t, clk, "")
	ctx := t.Context()

	k, _, err := g.AddKey(ctx, "policy-edit", nil, nil)
	require.NoError(t, err)
	assert.Nil(t, k.ExpiresAt)
	assert.Nil(t, k.RPMLimit)

	exp := clk.Now().Add(48 * time.Hour)
	updated, err := g.UpdateKey(ctx, k.ID, modelgateway.KeyUpdate{
		SetExpiresAt:  true,
		ExpiresAt:     &exp,
		SetRPMLimit:   true,
		RPMLimit:      int64Ptr(60),
		SetTPMLimit:   true,
		TPMLimit:      int64Ptr(50000),
		SetTokenQuota: true,
		TokenQuota:    int64Ptr(1000000),
	})
	require.NoError(t, err)
	require.NotNil(t, updated.ExpiresAt)
	assert.Equal(t, exp.UTC(), updated.ExpiresAt.UTC())
	assert.Equal(t, int64(60), *updated.RPMLimit)
	assert.Equal(t, int64(50000), *updated.TPMLimit)
	assert.Equal(t, int64(1000000), *updated.TokenQuota)

	// Clear all policy fields.
	cleared, err := g.UpdateKey(ctx, k.ID, modelgateway.KeyUpdate{
		SetExpiresAt:  true,
		SetRPMLimit:   true,
		SetTPMLimit:   true,
		SetTokenQuota: true,
	})
	require.NoError(t, err)
	assert.Nil(t, cleared.ExpiresAt)
	assert.Nil(t, cleared.RPMLimit)
	assert.Nil(t, cleared.TPMLimit)
	assert.Nil(t, cleared.TokenQuota)
}
