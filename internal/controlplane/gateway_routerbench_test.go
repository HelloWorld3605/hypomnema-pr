package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/routerbench"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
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
