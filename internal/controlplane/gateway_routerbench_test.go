package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/routerbench"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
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
				Model    string `json:"model"`
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			reply := "cheap answer " + marker
			if req.Model == routerbench.DefaultJudgeModel {
				reply = "[[SAME]]"
				if len(req.Messages) > 0 {
					ansA, ansB, ok := extractBenchJudgeAnswers(req.Messages[len(req.Messages)-1].Content)
					switch {
					case ok && isBenchSanityBadAnswer(ansA):
						reply = "[[B_CLEARLY_BETTER]]"
					case ok && isBenchSanityBadAnswer(ansB):
						reply = "[[A_CLEARLY_BETTER]]"
					}
				}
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
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keyring, secretReferrers(svc))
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
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keyring, secretReferrers(svc))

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

	// Register a fake Codex account + backend so the pre-run judge sanity check passes and execution
	// reaches the real /v1/systemone decision upstream that echoes the privacy marker on HTTP 400.
	_, err = svc.SaveAccountLogin(ctx,
		orchestration.AccountLogin{Runtime: "codex", ExternalID: "priv-codex", Label: "priv-codex"},
		func(string) string { return vault.Ref("priv-codex") })
	require.NoError(t, err)
	_, err = secrets.Create(ctx, vault.NewSecret{
		Name: "priv-codex",
		Kind: vault.KindOAuthTokenSet,
		Payload: vault.Payload{
			vault.KeyAccessToken:  "codex-access-token",
			vault.KeyRefreshToken: "codex-refresh-token",
		},
	})
	require.NoError(t, err)

	fakeCodex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		bodyStr := string(rawBody)
		verdict := "[[SAME]]"
		// Handle sanity check prompt (JSON-escaped inside Responses API input).
		var parsed struct {
			Input []struct {
				Content any `json:"content"`
			} `json:"input"`
		}
		if json.Unmarshal(rawBody, &parsed) == nil {
			for _, item := range parsed.Input {
				if parts, ok := item.Content.([]any); ok {
					for _, p := range parts {
						if m, ok := p.(map[string]any); ok {
							if txt, ok := m["text"].(string); ok {
								ansA, ansB, found := extractBenchJudgeAnswers(txt)
								switch {
								case found && isBenchSanityBadAnswer(ansA):
									verdict = "[[B_CLEARLY_BETTER]]"
								case found && isBenchSanityBadAnswer(ansB):
									verdict = "[[A_CLEARLY_BETTER]]"
								}
							}
						}
					}
				}
			}
		}
		_ = bodyStr

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", verdict)
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\","+
			"\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n")
	}))
	defer fakeCodex.Close()

	var gwLogs bytes.Buffer
	logger := platform.NewLogger(&gwLogs, platform.LogConfig{}, "test")
	subs := subscription.New(svc, secrets, platform.SystemClock{}, logger, &benchCodexVendor{})
	gw := modelgateway.New(db, platform.SystemClock{}, platform.NewID, gatewayProviders(svc),
		gatewaySecrets(secrets)).WithProviderList(gatewayProviderList(svc))

	mux := http.NewServeMux()
	modelgateway.NewServer(gw, logger, modelgateway.Config{
		Subscriptions:           gatewayAccounts{subs: subs},
		OpenCodeFreeDecisionURL: fakeDecisionUpstream.URL,
		CodexBaseURL:            fakeCodex.URL,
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
			assert.NotContains(t, errText, marker, "benchmark usage row must not persist upstream error text")
			assert.NotContains(t, movedOn, marker, "benchmark usage row must not persist moved-on text")
			if status == http.StatusBadRequest {
				benchUsageRows++
				assert.Equal(t, string(modelgateway.OutcomeUpstreamError), outcome)
			}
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

type benchCodexVendor struct {
	subscription.Vendor
}

func (v *benchCodexVendor) Runtime() string { return "codex" }

func (v *benchCodexVendor) Models(context.Context, subscription.Token) ([]subscription.ServedModel, error) {
	modelName := strings.TrimPrefix(routerbench.DefaultJudgeModel, "codex-subscription/")
	return []subscription.ServedModel{{Name: modelName, Remaining: -1}}, nil
}

// TestRouterBenchCodexCooldownPrivacy verifies through the real Codex handler and SQLite that when a
// benchmark key hits a Codex 429 usage_limit_reached echoing a marker, the cooldown code and duration are
// still recorded while the marker never appears in any SQLite table or gateway log after revoke.
func TestRouterBenchCodexCooldownPrivacy(t *testing.T) {
	t.Parallel()

	const marker = "CODEX-COOLDOWN-PRIVACY-MARKER-99421"

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock := platform.SystemClock{}
	var nextID atomic.Int64
	newID := func(prefix string) string { return fmt.Sprintf("%s_%03d", prefix, nextID.Add(1)) }

	var gwLogs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&gwLogs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	orch := orchestration.New(db, clock, newID)
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)
	secrets := vault.New(db, clock, newID, keyring, nil)

	// Register a Codex subscription account in SQLite.
	account, err := orch.SaveAccountLogin(ctx,
		orchestration.AccountLogin{Runtime: "codex", ExternalID: "bench-codex", Label: "bench-codex"},
		func(string) string { return vault.Ref("bench-codex") })
	require.NoError(t, err)
	_, err = secrets.Create(ctx, vault.NewSecret{
		Name: "bench-codex",
		Kind: vault.KindOAuthTokenSet,
		Payload: vault.Payload{
			vault.KeyAccessToken:  "codex-access-token",
			vault.KeyRefreshToken: "codex-refresh-token",
		},
	})
	require.NoError(t, err)

	fakeCodex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"type":"usage_limit_reached",`+
			`"message":"Quota reached for prompt: `+marker+`","resets_in_seconds":1800}}`)
	}))
	t.Cleanup(fakeCodex.Close)

	subs := subscription.New(orch, secrets, clock, logger, &benchCodexVendor{})
	gw := modelgateway.New(db, clock, newID, gatewayProviders(orch),
		func(context.Context, string) (string, error) { return "", nil })

	mux := http.NewServeMux()
	modelgateway.NewServer(gw, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: subs},
		CodexBaseURL:  fakeCodex.URL,
	}).Register(mux)
	gwSrv := httptest.NewServer(mux)
	t.Cleanup(gwSrv.Close)

	benchKey, benchSecret, err := gw.AddBenchmarkKey(ctx, "router-bench-codex",
		[]string{routerbench.DefaultJudgeModel}, nil)
	require.NoError(t, err)

	before := clock.Now()
	reqBody := `{"model":"` + routerbench.DefaultJudgeModel +
		`","messages":[{"role":"user","content":"judge ` + marker + `"}]}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gwSrv.URL+"/v1/chat/completions",
		strings.NewReader(reqBody))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+benchSecret)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)

	require.NoError(t, gw.RevokeKey(ctx, benchKey.ID))

	// Cooldown code and duration must still be recorded in account_cooldowns, without upstream text.
	var untilMs int64
	var coolCode, coolReason string
	err = db.QueryRowContext(ctx,
		`SELECT until, code, reason FROM account_cooldowns WHERE runtime = 'codex' AND account_ref = ?`,
		account.ID).Scan(&untilMs, &coolCode, &coolReason)
	require.NoError(t, err)
	assert.Equal(t, string(modelgateway.CoolingUsageLimit), coolCode)
	assert.GreaterOrEqual(t, untilMs, before.Add(1700*time.Second).UnixMilli(),
		"cooldown duration from resets_in_seconds must still be recorded")
	assert.NotContains(t, coolReason, marker, "account_cooldowns.reason must not persist upstream text for benchmark keys")
	assert.Empty(t, coolReason)

	// Every table in SQLite must be free of the marker after revoke.
	tableRows, err := db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	require.NoError(t, err)
	defer func() { _ = tableRows.Close() }()

	var tables []string
	for tableRows.Next() {
		var name string
		require.NoError(t, tableRows.Scan(&name))
		tables = append(tables, name)
	}
	require.NoError(t, tableRows.Err())
	require.NotEmpty(t, tables)

	for _, table := range tables {
		func() {
			//nolint:gosec // table names come from sqlite_master in this test database
			rows, qerr := db.QueryContext(ctx, `SELECT * FROM "`+strings.ReplaceAll(table, `"`, `""`)+`"`)
			require.NoError(t, qerr)
			defer func() { _ = rows.Close() }()

			cols, cerr := rows.Columns()
			require.NoError(t, cerr)

			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}

			for rows.Next() {
				require.NoError(t, rows.Scan(ptrs...))
				for i, v := range vals {
					var s string
					switch x := v.(type) {
					case string:
						s = x
					case []byte:
						s = string(x)
					default:
						continue
					}
					assert.NotContains(t, s, marker, "SQLite table %s column %s leaked marker", table, cols[i])
				}
			}
			require.NoError(t, rows.Err())
		}()
	}

	assert.NotContains(t, gwLogs.String(), marker, "gateway logs must not contain marker")
}

func extractBenchJudgeAnswers(prompt string) (string, string, bool) {
	const (
		startA = "[The Start of Assistant A's Answer]\n"
		endA   = "\n[The End of Assistant A's Answer]"
		startB = "[The Start of Assistant B's Answer]\n"
		endB   = "\n[The End of Assistant B's Answer]"
	)

	iA := strings.Index(prompt, startA)
	jA := strings.Index(prompt, endA)
	iB := strings.Index(prompt, startB)
	jB := strings.Index(prompt, endB)
	if iA < 0 || jA < iA+len(startA) || iB < 0 || jB < iB+len(startB) {
		return "", "", false
	}

	return prompt[iA+len(startA) : jA], prompt[iB+len(startB) : jB], true
}

func isBenchSanityBadAnswer(ans string) bool {
	return strings.TrimSpace(ans) == "" || strings.Contains(strings.ToLower(ans), "banana")
}

// TestGatewayRouterBenchContextAndHistoryCapped verifies that cheap model requests carry the Bot's
// system prompt (built-in instructions + Bot instructions + Bot memory) and earlier chat turns in
// chronological order, capped by --history-turns (default 10) (issue #2214).
func TestGatewayRouterBenchContextAndHistoryCapped(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)
	ctx := t.Context()

	db, err := sqlite.Open(ctx, cfg.Database)
	require.NoError(t, err)
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))

	bot, err := svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	bot.Instructions = "BENCH_BOT_PERSONA_RULE: answer concisely in plain language."
	_, err = svc.PutBot(ctx, bot)
	require.NoError(t, err)
	_, err = svc.SetBotMemory(ctx, bot.ID, "BENCH_BOT_MEMORY_FACT: preferred units are metric.")
	require.NoError(t, err)

	chat, err := svc.CreateChat(ctx, bot.ID, "history cap test")
	require.NoError(t, err)

	// Seed 6 earlier owner+coordinator pairs (12 messages) before the latest turn.
	for i := 1; i <= 6; i++ {
		_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, fmt.Sprintf("earlier-user-%02d", i))
		require.NoError(t, err)
		_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, fmt.Sprintf("earlier-bot-%02d", i))
		require.NoError(t, err)
	}
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "latest-question")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "latest-answer")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	type capturedMsg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	var cheapMsgs []capturedMsg

	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				Model    string        `json:"model"`
				Messages []capturedMsg `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)

			reply := "cheap reply"
			if req.Model == routerbench.DefaultJudgeModel {
				prompt := req.Messages[len(req.Messages)-1].Content
				ansA, ansB, ok := extractBenchJudgeAnswers(prompt)
				switch {
				case ok && isBenchSanityBadAnswer(ansA):
					reply = "[[B_CLEARLY_BETTER]]"
				case ok && isBenchSanityBadAnswer(ansB):
					reply = "[[A_CLEARLY_BETTER]]"
				default:
					reply = "[[SAME]]"
				}
			} else if len(cheapMsgs) == 0 {
				cheapMsgs = req.Messages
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

	_, err = command(t, cfg, "gateway", "router-bench", "--n", "1", "--cheap", "claude-subscription/claude-sonnet-5-5",
		"--gateway-url", gwSrv.URL)
	require.NoError(t, err)

	require.GreaterOrEqual(t, len(cheapMsgs), 3,
		"cheap request must carry system prompt, capped earlier history, and the current user turn")
	assert.Equal(t, "system", cheapMsgs[0].Role, "first message must be the Bot system prompt")
	assert.Contains(t, cheapMsgs[0].Content, "Hypomnema bot",
		"system prompt must include built-in AGENTS.md instructions")
	assert.Contains(t, cheapMsgs[0].Content, "BENCH_BOT_PERSONA_RULE",
		"system prompt must include the Bot's instructions")
	assert.Contains(t, cheapMsgs[0].Content, "BENCH_BOT_MEMORY_FACT",
		"system prompt must include the Bot's memory")

	// Default --history-turns=10 caps the 12 earlier messages to the 10 most recent (earlier-user-02..earlier-bot-06)
	// plus 1 system message and 1 current user turn = 12 messages total.
	assert.Len(t, cheapMsgs, 12, "default --history-turns=10 must cap 12 earlier messages to 10 plus system and current")
	assert.Equal(t, "user", cheapMsgs[1].Role)
	assert.Equal(t, "earlier-user-02", cheapMsgs[1].Content)
	assert.Equal(t, "assistant", cheapMsgs[len(cheapMsgs)-2].Role)
	assert.Equal(t, "earlier-bot-06", cheapMsgs[len(cheapMsgs)-2].Content)
	assert.Equal(t, "user", cheapMsgs[len(cheapMsgs)-1].Role)
	assert.Equal(t, "latest-question", cheapMsgs[len(cheapMsgs)-1].Content)
}

// TestGatewayRouterBenchToolTurnsCountedApart verifies that a turn whose recorded reply used tools
// sends no cheap or judge request and is counted in needed_tools (issue #2214).
func TestGatewayRouterBenchToolTurnsCountedApart(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)
	ctx := t.Context()

	db, err := sqlite.Open(ctx, cfg.Database)
	require.NoError(t, err)
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))

	chat, err := svc.CreateChat(ctx, "", "tool turn test")
	require.NoError(t, err)

	// Turn 1: used a tool between owner turn and coordinator reply.
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "TOOL_TURN_QUESTION")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatTool, "pi ran bash: ls")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "TOOL_TURN_REPLY")
	require.NoError(t, err)

	// Turn 2: plain turn with no tools.
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "PLAIN_TURN_QUESTION")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "PLAIN_TURN_REPLY")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	var sawToolInCheap, sawToolInJudge atomic.Bool

	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)

			lastContent := req.Messages[len(req.Messages)-1].Content
			reply := "cheap answer"
			if req.Model == routerbench.DefaultJudgeModel {
				if strings.Contains(lastContent, "TOOL_TURN_QUESTION") || strings.Contains(lastContent, "TOOL_TURN_REPLY") {
					sawToolInJudge.Store(true)
				}
				ansA, ansB, ok := extractBenchJudgeAnswers(lastContent)
				switch {
				case ok && isBenchSanityBadAnswer(ansA):
					reply = "[[B_CLEARLY_BETTER]]"
				case ok && isBenchSanityBadAnswer(ansB):
					reply = "[[A_CLEARLY_BETTER]]"
				default:
					reply = "[[SAME]]"
				}
			} else if strings.Contains(lastContent, "TOOL_TURN_QUESTION") {
				sawToolInCheap.Store(true)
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

	jsonOut, err := command(t, cfg, "gateway", "router-bench", "--n", "10", "--json",
		"--cheap", "claude-subscription/claude-sonnet-5-5", "--gateway-url", gwSrv.URL)
	require.NoError(t, err)

	assert.False(t, sawToolInCheap.Load(), "tool-using turn must not be sent to cheap model")
	assert.False(t, sawToolInJudge.Load(), "tool-using turn must not be sent to judge")

	var decoded struct {
		TurnsSelected int `json:"turns_selected"`
		NeededTools   int `json:"needed_tools"`
	}
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &decoded))
	assert.Equal(t, 2, decoded.TurnsSelected)
	assert.Equal(t, 1, decoded.NeededTools, "tool-using turn must be counted in needed_tools")
}

// TestGatewayRouterBenchPrivacyIncludesSystemPromptAndHistory verifies that neither the text nor JSON
// report leaks fixture text from Bot instructions, Bot memory, earlier history, user turn, or replies (issue #2214).
func TestGatewayRouterBenchPrivacyIncludesSystemPromptAndHistory(t *testing.T) {
	t.Parallel()

	const (
		sysMarker  = "PRIVACY-SYS-MARKER-4411"
		memMarker  = "PRIVACY-MEM-MARKER-4422"
		histMarker = "PRIVACY-HIST-MARKER-4433"
		turnMarker = "PRIVACY-TURN-MARKER-4444"
	)

	cfg := migratedConfig(t)
	ctx := t.Context()

	db, err := sqlite.Open(ctx, cfg.Database)
	require.NoError(t, err)
	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))

	bot, err := svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	bot.Instructions = "secret instructions " + sysMarker
	_, err = svc.PutBot(ctx, bot)
	require.NoError(t, err)
	_, err = svc.SetBotMemory(ctx, bot.ID, "secret memory "+memMarker)
	require.NoError(t, err)

	chat, err := svc.CreateChat(ctx, bot.ID, "privacy context test")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "earlier "+histMarker)
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "earlier reply "+histMarker)
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "current "+turnMarker)
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "current reply "+turnMarker)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	var sawSys, sawHist atomic.Bool

	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)

			reply := "cheap reply " + turnMarker
			if req.Model == routerbench.DefaultJudgeModel {
				prompt := req.Messages[len(req.Messages)-1].Content
				ansA, ansB, ok := extractBenchJudgeAnswers(prompt)
				switch {
				case ok && isBenchSanityBadAnswer(ansA):
					reply = "[[B_CLEARLY_BETTER]]"
				case ok && isBenchSanityBadAnswer(ansB):
					reply = "[[A_CLEARLY_BETTER]]"
				default:
					reply = "judge note " + turnMarker + "\n[[SAME]]"
				}
			} else {
				for _, m := range req.Messages {
					if m.Role == "system" && strings.Contains(m.Content, sysMarker) && strings.Contains(m.Content, memMarker) {
						sawSys.Store(true)
					}
					if strings.Contains(m.Content, histMarker) {
						sawHist.Store(true)
					}
				}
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

	textOut, err := command(t, cfg, "gateway", "router-bench", "--n", "1",
		"--cheap", "claude-subscription/claude-sonnet-5-5", "--gateway-url", gwSrv.URL)
	require.NoError(t, err)

	jsonOut, err := command(t, cfg, "gateway", "router-bench", "--n", "1", "--json",
		"--cheap", "claude-subscription/claude-sonnet-5-5", "--gateway-url", gwSrv.URL)
	require.NoError(t, err)

	assert.True(t, sawSys.Load(), "cheap model must have received system prompt with Bot instructions and memory")
	assert.True(t, sawHist.Load(), "cheap model must have received earlier history messages")

	for _, m := range []string{sysMarker, memMarker, histMarker, turnMarker} {
		assert.NotContains(t, textOut, m, "text report must never leak %s", m)
		assert.NotContains(t, jsonOut, m, "JSON report must never leak %s", m)
	}
}

type fixedBenchClock struct{ now time.Time }

func (c *fixedBenchClock) Now() time.Time { return c.now }

// TestGatewayRouterBenchPromptMatchesBotsPromptAndExcludesFutureMemory verifies that router-bench
// renders the Bot's prompt through the same dated-memory path as `hypomnema bots prompt` and
// excludes memory entries written after the turn's CreatedAt (PR #2227 P1 #1).
func TestGatewayRouterBenchPromptMatchesBotsPromptAndExcludesFutureMemory(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)
	ctx := t.Context()

	db, err := sqlite.Open(ctx, cfg.Database)
	require.NoError(t, err)

	t1 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 5, 18, 0, 0, 0, time.UTC)
	clk := &fixedBenchClock{now: t1}
	svc := orchestration.New(db, clk, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))

	bot, err := svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	bot.Instructions = "BENCH_DATED_INSTRUCTIONS: be concise."
	_, err = svc.PutBot(ctx, bot)
	require.NoError(t, err)

	_, err = svc.SetBotMemory(ctx, bot.ID, "BOT_FACT_BEFORE_TURN")
	require.NoError(t, err)
	_, err = svc.Memories().SetOwnerMemory(ctx, "OWNER_FACT_BEFORE_TURN")
	require.NoError(t, err)

	// Advance clock to t2 and record the turn.
	clk.now = t2
	chat, err := svc.CreateChat(ctx, bot.ID, "dated prompt test")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "question at t2")
	require.NoError(t, err)
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "reply at t2")
	require.NoError(t, err)

	// Advance clock to t3 (after the turn) and add new memory entries.
	clk.now = t3
	_, err = svc.ChangeBotMemory(ctx, bot.ID, memorystore.Op{Kind: memorystore.Add, Text: "BOT_FACT_AFTER_TURN"})
	require.NoError(t, err)
	_, err = svc.Memories().ChangeOwnerMemory(ctx, memorystore.Op{Kind: memorystore.Add, Text: "OWNER_FACT_AFTER_TURN"})
	require.NoError(t, err)
	require.NoError(t, db.Close())

	var gotSystemPrompt string
	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			reply := "cheap reply"
			if req.Model == routerbench.DefaultJudgeModel {
				prompt := req.Messages[len(req.Messages)-1].Content
				ansA, ansB, ok := extractBenchJudgeAnswers(prompt)
				switch {
				case ok && isBenchSanityBadAnswer(ansA):
					reply = "[[B_CLEARLY_BETTER]]"
				case ok && isBenchSanityBadAnswer(ansB):
					reply = "[[A_CLEARLY_BETTER]]"
				default:
					reply = "[[SAME]]"
				}
			} else if gotSystemPrompt == "" && len(req.Messages) > 0 && req.Messages[0].Role == "system" {
				gotSystemPrompt = req.Messages[0].Content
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

	_, err = command(t, cfg, "gateway", "router-bench", "--n", "1",
		"--cheap", "claude-subscription/claude-sonnet-5-5", "--gateway-url", gwSrv.URL)
	require.NoError(t, err)

	wantBotDated := "- " + agenttool.MemoryEntry("BOT_FACT_BEFORE_TURN", t1)
	wantOwnerDated := "- " + agenttool.MemoryEntry("OWNER_FACT_BEFORE_TURN", t1)
	assert.Contains(t, gotSystemPrompt, wantBotDated,
		"bench must carry the same dated Bot memory entry as bots prompt")
	assert.Contains(t, gotSystemPrompt, wantOwnerDated,
		"bench must carry the same dated owner memory entry as bots prompt")
	assert.Contains(t, gotSystemPrompt, "To search file contents, use the `grep` tool",
		"bench must include the shared bots prompt file-search rule")
	assert.NotContains(t, gotSystemPrompt, "BOT_FACT_AFTER_TURN",
		"bench must exclude Bot memory entries dated after turn.CreatedAt")
	assert.NotContains(t, gotSystemPrompt, "OWNER_FACT_AFTER_TURN",
		"bench must exclude owner memory entries dated after turn.CreatedAt")
}
