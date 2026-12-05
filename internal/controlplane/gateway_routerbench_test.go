package controlplane

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/routerbench"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

func TestGatewayRouterBenchCLI(t *testing.T) {
	t.Parallel()

	const marker = "CLI-PRIVACY-MARKER-77331-NEVER-PRINT"

	cfg := migratedConfig(t)
	ctx := t.Context()

	// Seed synthetic Bot chat turns in the temporary SQLite DB: 2 answered turns + 1 unanswered turn.
	db, err := sqlite.Open(ctx, cfg.Database)
	require.NoError(t, err)
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))

	chat, err := svc.CreateChat(ctx, "", "synthetic bench")
	require.NoError(t, err)

	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "turn one "+marker)
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "reply one "+marker)
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "turn two "+marker)
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "reply two "+marker)
	require.NoError(t, err)
	// Unanswered turn must be skipped.
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "unanswered "+marker)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	// 1. --n cap rejected with ErrUsage.
	_, err = command(t, cfg, "gateway", "router-bench", "--n", "1001")
	require.ErrorIs(t, err, ErrUsage)

	// 2. --dry-run --json makes zero gateway calls and selects only the 2 answered turns.
	var dryCalls atomic.Int32
	drySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dryCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer drySrv.Close()

	out, err := command(t, cfg, "gateway", "router-bench", "--dry-run", "--json", "--gateway-url", drySrv.URL)
	require.NoError(t, err)
	assert.Equal(t, int32(0), dryCalls.Load())
	assert.NotContains(t, out, marker)

	var dryRep routerbench.Report
	require.NoError(t, json.Unmarshal([]byte(out), &dryRep))
	assert.True(t, dryRep.DryRun)
	assert.Equal(t, 2, dryRep.TurnsSelected)
	assert.Equal(t, 2, dryRep.EstimatedDecisionCalls)

	// 3. Full run against fake gateway with ephemeral key minted and revoked on exit.
	var sawAuth atomic.Bool
	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawAuth.Store(true)
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/systemone":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "opencode-free/jev-1.13-free",
				"answers": map[string]any{
					"difficulty": map[string]any{
						"choice":        "easy",
						"probabilities": map[string]float64{"easy": 0.9, "hard": 0.1},
					},
				},
				"usage": map[string]any{"cost": 0.0},
			})
		case "/v1/chat/completions":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			reply := "cheap answer " + marker
			if req.Model == routerbench.DefaultJudgeModel {
				reply = "[[SAME]]"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": req.Model,
				"choices": []map[string]any{
					{"message": map[string]any{"role": "assistant", "content": reply}},
				},
				"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 10, "cost": 0.001},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gwSrv.Close()

	humanOut, err := command(t, cfg, "gateway", "router-bench", "--n", "10", "--seed", "7",
		"--gateway-url", gwSrv.URL)
	require.NoError(t, err)
	assert.True(t, sawAuth.Load(), "ephemeral gateway key must be sent as Authorization header")
	assert.Contains(t, humanOut, "router-bench: 2/2 turns evaluated")
	assert.Contains(t, humanOut, "gate: PASS")
	assert.NotContains(t, humanOut, marker, "human CLI output must never leak chat text")

	// Verify the ephemeral gateway key was revoked on exit.
	keysOut, err := command(t, cfg, "gateway", "keys", "list")
	require.NoError(t, err)
	assert.NotContains(t, keysOut, "\tactive\t")
}

// TestRouterBenchDefaultsResolveOnSeededDB verifies that every default cheap and judge model ID
// resolves through the real gateway server on a migrated, seeded database (PR #2177 review P1 #2).
func TestRouterBenchDefaultsResolveOnSeededDB(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)
	ctx := t.Context()

	db, err := sqlite.Open(ctx, cfg.Database)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, cfg.VaultKeys, secretReferrers(svc))
	logger := platform.NewLogger(io.Discard, platform.LogConfig{}, "test")
	subs := newSubscriptions(cfg, svc, secrets, logger)
	gw := modelgateway.New(db, platform.SystemClock{}, platform.NewID, gatewayProviders(svc),
		gatewaySecrets(secrets)).WithProviderList(gatewayProviderList(svc))

	_, secret, err := gw.AddKey(ctx, "resolve-check", []string{modelgateway.AllModels}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	modelgateway.NewServer(gw, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: subs},
	}).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	models := make([]string, 0, len(routerbench.DefaultCheapModels)+1)
	models = append(models, routerbench.DefaultCheapModels...)
	models = append(models, routerbench.DefaultJudgeModel)

	for _, model := range models {
		body, mErr := json.Marshal(map[string]any{
			"model":    model,
			"messages": []map[string]string{{"role": "user", "content": "ping"}},
		})
		require.NoError(t, mErr)

		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/chat/completions",
			bytes.NewReader(body))
		require.NoError(t, rErr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secret)

		resp, doErr := http.DefaultClient.Do(req)
		require.NoError(t, doErr)
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		assert.NotEqual(t, http.StatusBadRequest, resp.StatusCode,
			"default model %q must resolve on a seeded DB, got 400: %s", model, string(respBody))
		assert.NotContains(t, string(respBody), "model_not_found",
			"default model %q must resolve on a seeded DB", model)
	}
}

// TestGatewayRouterBenchPrivacyThroughRealGatewayAndKeyScope exercises the real gateway HTTP handler
// and SQLite database when upstream errors echo private chat text, verifying:
// 1. No chat marker leaks to stdout, --json, gateway logs, or SQLite gateway_usage rows (P1 #1, #6).
// 2. The ephemeral benchmark key is scoped only to the models the run uses, not "*" (P1 #5).
// 3. Regular owner keys continue to record upstream error text as before (P1 #1 scope guard).
func TestGatewayRouterBenchPrivacyThroughRealGatewayAndKeyScope(t *testing.T) {
	t.Parallel()

	const marker = "REAL-GW-PRIVACY-MARKER-998877-NEVER-PERSIST"

	cfg := migratedConfig(t)
	ctx := t.Context()

	db, err := sqlite.Open(ctx, cfg.Database)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, cfg.VaultKeys, secretReferrers(svc))

	chat, err := svc.CreateChat(ctx, "", "privacy probe")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "secret user turn "+marker)
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "secret reply "+marker)
	require.NoError(t, err)

	// Fake upstream echoes the user state message (including marker) inside an HTTP 400 error.
	fakeDecisionUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			State map[string]string `json:"state"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{"message": "upstream rejected state: " + body.State["message"]},
		})
	}))
	defer fakeDecisionUpstream.Close()

	var gwLogs bytes.Buffer
	logger := platform.NewLogger(&gwLogs, platform.LogConfig{}, "test")
	subs := newSubscriptions(cfg, svc, secrets, logger)
	gw := modelgateway.New(db, platform.SystemClock{}, platform.NewID, gatewayProviders(svc),
		gatewaySecrets(secrets)).WithProviderList(gatewayProviderList(svc))

	mux := http.NewServeMux()
	modelgateway.NewServer(gw, logger, modelgateway.Config{
		Subscriptions:           gatewayAccounts{subs: subs},
		OpenCodeFreeDecisionURL: fakeDecisionUpstream.URL,
	}).Register(mux)
	gwSrv := httptest.NewServer(mux)
	defer gwSrv.Close()

	// Run the real CLI against the real gateway server (human + JSON).
	humanOut, err := command(t, cfg, "gateway", "router-bench", "--n", "1", "--gateway-url", gwSrv.URL)
	require.NoError(t, err)
	assert.NotContains(t, humanOut, marker)

	jsonOut, err := command(t, cfg, "gateway", "router-bench", "--n", "1", "--json", "--gateway-url", gwSrv.URL)
	require.NoError(t, err)
	assert.NotContains(t, jsonOut, marker)
	assert.NotContains(t, gwLogs.String(), marker)

	// Inspect the minted ephemeral benchmark keys in SQLite: revoked and scoped only to benchmark models.
	keys, err := gw.ListKeys(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, keys)

	benchKeyIDs := make(map[string]bool)
	for _, k := range keys {
		if strings.HasPrefix(k.Name, "router-bench-") {
			benchKeyIDs[k.ID] = true
			assert.NotNil(t, k.RevokedAt, "ephemeral benchmark key must be revoked on exit")
			assert.NotContains(t, k.Models, modelgateway.AllModels,
				"ephemeral benchmark key must not grant wildcard model access")
			assert.False(t, k.Allows("claude-subscription/claude-opus-5-5"),
				"ephemeral benchmark key must not allow unrelated chat models")
			for _, m := range routerbench.DefaultCheapModels {
				assert.True(t, k.Allows(m), "ephemeral benchmark key must allow cheap model %q", m)
			}
			assert.True(t, k.Allows(routerbench.DefaultJudgeModel),
				"ephemeral benchmark key must allow judge model %q", routerbench.DefaultJudgeModel)
		}
	}
	require.NotEmpty(t, benchKeyIDs, "expected ephemeral router-bench key in DB")

	// Verify gateway_usage rows for benchmark keys recorded status/outcome without leaking marker text.
	rows, err := db.QueryContext(ctx,
		`SELECT key_id, status, outcome, error, moved_on_reason FROM gateway_usage`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	benchUsageRows := 0
	for rows.Next() {
		var keyID, outcome, errText, movedOn string
		var status int
		require.NoError(t, rows.Scan(&keyID, &status, &outcome, &errText, &movedOn))
		if benchKeyIDs[keyID] {
			benchUsageRows++
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Equal(t, string(modelgateway.OutcomeUpstreamError), outcome)
			assert.NotContains(t, errText, marker, "benchmark usage row must not persist upstream error text")
			assert.NotContains(t, movedOn, marker, "benchmark usage row must not persist moved-on text")
		}
	}
	require.NoError(t, rows.Err())
	assert.GreaterOrEqual(t, benchUsageRows, 2, "expected real gateway_usage rows for both benchmark runs")

	// Control check: a normal owner key still persists upstream error text as before.
	ownerKey, ownerSecret, err := gw.AddKey(ctx, "normal-owner-key",
		[]string{modelgateway.AllModels}, []modelgateway.Endpoint{modelgateway.EndpointDecisions})
	require.NoError(t, err)

	reqBody := `{"state":{"message":"owner probe ` + marker + `"},` +
		`"questions":{"difficulty":{"type":"choice","instructions":"classify","criteria":{"easy":"e","hard":"h"}}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gwSrv.URL+"/v1/systemone",
		strings.NewReader(reqBody))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ownerSecret)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

	var ownerErrText string
	err = db.QueryRowContext(ctx,
		`SELECT error FROM gateway_usage WHERE key_id = ? LIMIT 1`, ownerKey.ID).Scan(&ownerErrText)
	require.NoError(t, err)
	assert.Contains(t, ownerErrText, marker, "non-benchmark owner keys must keep existing error recording")
}
