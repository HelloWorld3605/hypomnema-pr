package modelgateway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2174): a request's effort is recorded from its body, whichever route it came by, lower case; a
// request that gives none records none; and for an Antigravity variant, the level its name states wins over the body.
func TestAUsageRowKeepsTheEffortTheRequestAskedFor(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, path, body, want string
	}{
		// The variant behind "flash" is gemini-3.8-flash-high: its name's level wins over any body effort.
		{"none in the body, the variant's name", "/v1/chat/completions", askFlash + `}`, "high"},
		{"the variant's name wins over the body", "/v1/chat/completions", askFlash + `,"reasoning_effort":"low"}`, "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
			g, _ := newAgyGateway(t, nodes, &agyAccount{})

			status, _, body := g.send(t, tc.path, tc.body, "Authorization", "Bearer "+g.key)
			require.Equal(t, http.StatusOK, status, body)

			assert.Equal(t, tc.want, g.lastUsage(t).Effort)
		})
	}

	plain := func(t *testing.T) *httptest.Server {
		t.Helper()

		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w,
				`{"id":"1","choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		}))
		t.Cleanup(s.Close)

		return s
	}

	t.Run("chat reasoning_effort on non-variant", func(t *testing.T) {
		t.Parallel()

		g := newChatGateway(t, modelgateway.Config{}, plain(t))

		status, _, body := g.call(t, g.key,
			`{"model":"gpt","reasoning_effort":"Medium","messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusOK, status, body)

		assert.Equal(t, "medium", g.lastUsage(t).Effort)
	})

	t.Run("messages output_config.effort on non-variant", func(t *testing.T) {
		t.Parallel()

		g := newChatGateway(t, modelgateway.Config{}, plain(t))

		status, _, body := g.send(t, "/v1/messages",
			`{"model":"gpt","max_tokens":100,"output_config":{"effort":"xhigh"},`+
				`"messages":[{"role":"user","content":"hi"}]}`, "Authorization", "Bearer "+g.key)
		require.Equal(t, http.StatusOK, status, body)

		assert.Equal(t, "xhigh", g.lastUsage(t).Effort)
	})
}

// Scenario (issue #2174): a request on the Responses route records reasoning.effort, and one with none records
// none: the page shows a dash for it.
func TestAResponsesRequestRecordsItsReasoningEffort(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, extra, want string }{
		{"effort", `,"reasoning":{"effort":"HIGH"}`, "high"},
		{"none", ``, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend, _ := codexBackend(t, stream(event(`{"type":"response.output_text.delta","delta":"hello"}`)))
			g := newCodexGatewayWithConfig(t, backend, modelgateway.Config{Subscriptions: &accounts{}})

			status, _, body := g.respond(t, g.key, `{"model":"sol","input":"hi"`+tc.extra+`}`)
			require.Equal(t, http.StatusOK, status, body)

			assert.Equal(t, tc.want, g.lastUsage(t).Effort)
		})
	}
}

// Scenario (issue #2174): the usage by model keeps one group for each effort a model's requests asked for, under its
// full id, with the base name the page groups by, in every period (24h, 7d, 30d, 90d, 12m).
func TestTheUsageByModelSplitsAModelByEffort(t *testing.T) {
	t.Parallel()

	backend, _ := codexBackend(t, stream(event(`{"type":"response.output_text.delta","delta":"hello"}`)))
	g := newCodexGatewayWithConfig(t, backend, modelgateway.Config{Subscriptions: &accounts{}})

	for _, effort := range []string{"low", "low", "medium"} {
		status, _, body := g.respond(t, g.key,
			`{"model":"sol","input":"hi","reasoning":{"effort":"`+effort+`"}}`)
		require.Equal(t, http.StatusOK, status, body)
	}

	for _, period := range []string{"24h", "7d", "30d", "90d", "12m"} {
		report, err := g.svc.Usage(t.Context(), period, 0)
		require.NoError(t, err, period)

		got := map[string]int64{}
		for _, m := range report.ByModel {
			assert.Equal(t, "sol", m.ID, "the full id stays: %s", period)
			assert.Equal(t, "sol", m.Base, period)
			got[m.Effort] = m.Requests
		}

		assert.Equal(t, map[string]int64{"low": 2, "medium": 1}, got, period)
	}
}

// Scenario (issue #2174): native worker turns on Antigravity variants (including provider/ prefix and seeded models
// like gemini-3.1-pro-high and gpt-oss-120b-medium) derive their base and effort in both live and ledger periods,
// while preserving the full model id for filtering.
func TestNativeWorkerVariantsGroupByBaseAndKeepFullFilterID(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})
	ctx := t.Context()

	turns := []struct {
		model, wantBase, wantEffort string
	}{
		{"gemini-4-neon-low", "gemini-4-neon", "low"},
		{"gemini-4-neon-medium", "gemini-4-neon", "medium"},
		{"gemini-4-neon-high", "gemini-4-neon", "high"},
		{"gemini-3.1-pro-high", "gemini-3.1-pro", "high"},
		{"gpt-oss-120b-medium", "gpt-oss-120b", "medium"},
	}

	for i, tc := range turns {
		err := g.svc.RecordWorkerTurn(ctx, "dsp_variants", modelgateway.WorkerTurn{
			Turn: i + 1, Duration: time.Second, Provider: "antigravity-subscription",
			UpstreamModel: tc.model, AccountID: "acc_1",
			Usage: nodeproto.Usage{Input: 100, Output: 50},
		})
		require.NoError(t, err)
	}

	for _, period := range []string{"24h", "90d", "12m"} {
		report, err := g.svc.Usage(ctx, period, 0)
		require.NoError(t, err, period)

		byID := map[string]modelgateway.UsageGroup{}
		for _, m := range report.ByModel {
			byID[m.ID] = m
		}

		for _, tc := range turns {
			fullID := "antigravity-subscription/" + tc.model
			m, ok := byID[fullID]
			require.True(t, ok, "%s in %s", fullID, period)
			assert.Equal(t, tc.wantBase, m.Base, "%s in %s", fullID, period)
			assert.Equal(t, tc.wantEffort, m.Effort, "%s in %s", fullID, period)
		}
	}

	// Filtering requests by the full id returns the matching turn with its ModelBase and Effort set.
	rows, _, err := g.svc.UsageRequests(ctx, "24h",
		modelgateway.UsageRequestsFilter{Model: "antigravity-subscription/gemini-4-neon-high"}, 50, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "antigravity-subscription/gemini-4-neon-high", rows[0].Model)
	assert.Equal(t, "gemini-4-neon", rows[0].ModelBase)
	assert.Equal(t, "high", rows[0].Effort)
}
