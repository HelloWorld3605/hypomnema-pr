package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// TestRouterBenchCLIProcessPrivacy exercises the top-level cmd/hypomnema CLI path (runMain)
// capturing stdout, stderr and gateway logs against a real SQLite DB and modelgateway server
// when the fake decision upstream echoes a distinctive marker in a 400 error body.
func TestRouterBenchCLIProcessPrivacy(t *testing.T) {
	t.Parallel()

	const marker = "TOPLEVEL-CLI-STDERR-MARKER-88412"

	ctx := t.Context()
	dbPath := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: dbPath})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock := platform.SystemClock{}
	orch := orchestration.New(db, clock, platform.NewID,
		orchestration.WithGatewayKeys(modelgateway.Revocations{}))

	chat, err := orch.CreateChat(ctx, "", "cli stderr privacy")
	require.NoError(t, err)
	_, err = orch.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "user turn "+marker)
	require.NoError(t, err)
	_, err = orch.AddChatMessage(ctx, chat.ID, orchestration.ChatCoordinator, "bot reply "+marker)
	require.NoError(t, err)

	var upstreamHits atomic.Int32
	fakeDecisionUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"rejected prompt: `+marker+`"}}`)
	}))
	t.Cleanup(fakeDecisionUpstream.Close)

	// Register a fake OpenAI-compatible judge provider so the pre-run judge sanity check passes and
	// execution reaches the fake Jev decision upstream that echoes the privacy marker on HTTP 400.
	fakeJudgeUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		verdict := "[[SAME]]"
		if len(req.Messages) > 0 {
			p := req.Messages[len(req.Messages)-1].Content
			const (
				startA = "[The Start of Assistant A's Answer]\n"
				endA   = "\n[The End of Assistant A's Answer]"
				startB = "[The Start of Assistant B's Answer]\n"
				endB   = "\n[The End of Assistant B's Answer]"
			)
			iA, jA := strings.Index(p, startA), strings.Index(p, endA)
			iB, jB := strings.Index(p, startB), strings.Index(p, endB)
			if iA >= 0 && jA >= iA+len(startA) && iB >= 0 && jB >= iB+len(startB) {
				ansA := p[iA+len(startA) : jA]
				ansB := p[iB+len(startB) : jB]
				bad := func(s string) bool {
					return strings.TrimSpace(s) == "" || strings.Contains(strings.ToLower(s), "banana")
				}
				switch {
				case bad(ansA):
					verdict = "[[B_CLEARLY_BETTER]]"
				case bad(ansB):
					verdict = "[[A_CLEARLY_BETTER]]"
				}
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl_fake_judge",
			"model": req.Model,
			"choices": []map[string]any{
				{"index": 0, "message": map[string]any{"role": "assistant", "content": verdict}},
			},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
		})
	}))
	t.Cleanup(fakeJudgeUpstream.Close)

	_, err = orch.Profiles().ApplyProvider(ctx, "fake-judge", fmt.Sprintf(
		"name: fake-judge\nkind: openai_compatible\nbase_url: %s/v1\napi_type: chat\nmodels: [judge-m]\napi_key_ref: vault:fake\n",
		fakeJudgeUpstream.URL,
	))
	require.NoError(t, err)

	var gwLogs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&gwLogs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	gw := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, perr := orch.Profiles().GetProvider(ctx, name)
			if errors.Is(perr, orchestration.ErrNotFound) {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: provider %q", modelgateway.ErrNotFound, name)
			}

			if perr != nil {
				return modelgateway.ProviderInfo{}, perr
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef,
				APIType: p.APIType, CustomHeaders: p.CustomHeaders,
				Models: p.Models, Hidden: p.HiddenModels,
				Admits: func(model string) bool { return !p.BelowFloor(model) },
			}, nil
		},
		func(context.Context, string) (string, error) { return "fake-provider-key", nil },
	).WithAllowPrivateProviders(true)

	mux := http.NewServeMux()
	modelgateway.NewServer(gw, logger, modelgateway.Config{
		OpenCodeFreeDecisionURL: fakeDecisionUpstream.URL,
	}).Register(mux)
	gwSrv := httptest.NewServer(mux)
	t.Cleanup(gwSrv.Close)

	getenv := func(name string) string {
		if name == "HYPOMNEMA_DATABASE_PATH" {
			return dbPath
		}

		return ""
	}

	// Human output run through runMain: stdout, stderr, and gateway logs must not contain marker.
	var humanOut, humanErr bytes.Buffer
	code := runMain(ctx, []string{"gateway", "router-bench", "--n", "1",
		"--judge", "fake-judge/judge-m", "--gateway-url", gwSrv.URL},
		getenv, &humanOut, &humanErr)
	assert.Equal(t, 0, code, "stderr=%s", humanErr.String())
	require.Equal(t, int32(1), upstreamHits.Load(),
		"human CLI run must reach the fake Jev decision upstream")
	assert.NotContains(t, humanOut.String(), marker)
	assert.NotContains(t, humanErr.String(), marker)
	assert.Empty(t, humanErr.String())

	// JSON output run through runMain: stdout, stderr, and gateway logs must not contain marker.
	var jsonOut, jsonErr bytes.Buffer
	code = runMain(ctx, []string{"gateway", "router-bench", "--n", "1", "--json",
		"--judge", "fake-judge/judge-m", "--gateway-url", gwSrv.URL},
		getenv, &jsonOut, &jsonErr)
	assert.Equal(t, 0, code, "stderr=%s", jsonErr.String())
	require.Equal(t, int32(2), upstreamHits.Load(),
		"both CLI runs (human + json) must reach the fake Jev decision upstream")
	assert.NotContains(t, jsonOut.String(), marker)
	assert.NotContains(t, jsonErr.String(), marker)
	assert.Empty(t, jsonErr.String())

	assert.NotContains(t, gwLogs.String(), marker)

	// Error exit path through runMain: proves stderr is wired and still never contains marker.
	var failOut, failErr bytes.Buffer
	code = runMain(ctx, []string{"gateway", "router-bench", "--n", "0"}, getenv, &failOut, &failErr)
	assert.Equal(t, 1, code)
	assert.Contains(t, failErr.String(), "hypomnema:")
	assert.NotContains(t, failErr.String(), marker)
}
