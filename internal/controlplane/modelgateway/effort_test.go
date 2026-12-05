package modelgateway_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Scenario (issue #2174): a request's effort is recorded from its body, whichever route it came by, lower case; a
// request that gives none records none, and an Antigravity variant's name gives its level.
func TestAUsageRowKeepsTheEffortTheRequestAskedFor(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, path, body, want string
	}{
		{"chat reasoning_effort", "/v1/chat/completions", askFlash + `,"reasoning_effort":"Medium"}`, "medium"},
		{"messages output_config.effort", "/v1/messages",
			`{"model":"flash","max_tokens":100,"output_config":{"effort":"xhigh"},` +
				`"messages":[{"role":"user","content":"hi"}]}`, "xhigh"},
		// The variant behind "flash" is gemini-3.8-flash-high: with no effort in the body, its name states one.
		{"none in the body, the variant's name", "/v1/chat/completions", askFlash + `}`, "high"},
		{"the body wins over the name", "/v1/chat/completions", askFlash + `,"reasoning_effort":"low"}`, "low"},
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
// full id, with the base name the page groups by, in the live period and in the ledger's.
func TestTheUsageByModelSplitsAModelByEffort(t *testing.T) {
	t.Parallel()

	nodes := &agyNodes{nodes: []string{"nod_a"}, script: answers(helloTurn...)}
	g, _ := newAgyGateway(t, nodes, &agyAccount{})

	for _, effort := range []string{"low", "low", "medium"} {
		status, _, body := g.send(t, "/v1/messages",
			`{"model":"flash","max_tokens":100,"output_config":{"effort":"`+effort+`"},`+
				`"messages":[{"role":"user","content":"hi"}]}`, "Authorization", "Bearer "+g.key)
		require.Equal(t, http.StatusOK, status, body)
	}

	for _, period := range []string{"24h", "90d"} {
		report, err := g.svc.Usage(t.Context(), period, 0)
		require.NoError(t, err, period)

		got := map[string]int64{}
		for _, m := range report.ByModel {
			assert.Equal(t, "flash", m.ID, "the full id stays: %s", period)
			assert.Equal(t, "flash", m.Base, period)
			got[m.Effort] = m.Requests
		}

		if period == "24h" {
			assert.Equal(t, map[string]int64{"low": 2, "medium": 1}, got)
		} else {
			// The ledger keeps no effort: its rows state the level of a variant's name alone.
			assert.Equal(t, map[string]int64{"": 3}, got)
		}
	}
}
