package modelgateway_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// The decision order the owner sets on Settings → Decisions or with `hypomnema decisions order` (issue #1751), kept
// as the image providers' order is: a stored order the gateway reads at each request instead of the fixed one, a
// model outside the decision catalog refused, and the default when none is stored.

// defaultDecisionOrder is the order a request without a model asks while the owner set none (issue #1216).
var defaultDecisionOrder = []string{
	"opencode-free/jev-1.13-free", "openrouter/perplexity/pplx-decider-v1.3:free", "openrouter/typesafe/jev-1.13",
}

// Scenario: the owner puts the paid Jev first and leaves the free models out. A request that names no model asks
// Jev, which answers, and nothing else; the order read back is his.
func TestTheOwnersDecisionOrderIsFollowed(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, pplxAnswer),
		"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
	})
	free := newDecisionUpstream(t, map[string]http.HandlerFunc{"jev-1.13-free": plain(http.StatusOK, freeJevAnswer)})
	g := newDecisionGatewayWith(t, upstream, free, &accounts{})

	mine := []string{"openrouter/typesafe/jev-1.13", "openrouter/perplexity/pplx-decider-v1.3:free"}
	require.NoError(t, g.svc.SetDecisionOrder(t.Context(), mine))

	order, err := g.svc.DecisionOrder(t.Context())
	require.NoError(t, err)
	assert.Equal(t, mine, order)

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, jevAnswer, body)
	assert.Equal(t, []string{"typesafe/jev-1.13"}, upstream.asked())
	assert.Empty(t, free.asked(), "a model the owner left out of the order is not asked")
	assert.Equal(t, "openrouter/typesafe/jev-1.13", g.lastUsage(t).Model)

	// When OpenRouter has no endpoint for Jev now, the next of his order answers.
	limited := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, pplxAnswer),
	})
	g = newDecisionGatewayWith(t, limited, free, &accounts{})
	require.NoError(t, g.svc.SetDecisionOrder(t.Context(), mine))

	status, _, body = g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, pplxAnswer, body)
	assert.Equal(t, []string{"typesafe/jev-1.13", "perplexity/pplx-decider-v1.3:free"}, limited.asked())
}

// Scenario: an order that names a model of no decision provider, a chat model of OpenRouter's, a model twice or no
// model is refused as invalid, and the order stays what it was.
func TestADecisionOrderRefusesAModelOutsideTheCatalog(t *testing.T) {
	t.Parallel()

	g := newDecisionGateway(t, newDecisionUpstream(t, map[string]http.HandlerFunc{}), &accounts{})

	cases := []struct {
		name  string
		order []string
	}{
		{"a chat model of OpenRouter", []string{"openrouter/openai/gpt-4o"}},
		{"no such provider", []string{"nobody/jev-1.13"}},
		{"a provider of no decisions", []string{"opencode-go/glm-5.3"}},
		{"no provider", []string{"jev-1.13"}},
		{"a model twice", []string{"openrouter/typesafe/jev-1.13", "openrouter/typesafe/jev-1.13"}},
		{"no model", []string{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := g.svc.SetDecisionOrder(t.Context(), tc.order)
			require.ErrorIs(t, err, modelgateway.ErrInvalid)

			order, err := g.svc.DecisionOrder(t.Context())
			require.NoError(t, err)
			assert.Equal(t, defaultDecisionOrder, order)
		})
	}
}

// Scenario: with no order stored, the default is today's: the free Jev, the free Perplexity decider, then the paid
// Jev; the Decisions page lists them so, each with its provider, full name and whether it is free, and the free Jev
// rests after OpenCode refused it for its free tier.
func TestTheDefaultDecisionOrderIsUsedWhenNoneIsStored(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, pplxAnswer),
	})
	free := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"jev-1.13-free": plain(http.StatusTooManyRequests,
			`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Rate limit exceeded."}}`),
	})
	g := newDecisionGatewayWith(t, upstream, free, &accounts{})

	order, err := g.svc.DecisionOrder(t.Context())
	require.NoError(t, err)
	assert.Equal(t, defaultDecisionOrder, order)

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, []string{"jev-1.13-free"}, free.asked())
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free"}, upstream.asked())

	models, err := g.server.DecisionModels(t.Context())
	require.NoError(t, err)
	require.Len(t, models, 3)

	names := make([]string, 0, len(models))
	for _, m := range models {
		names = append(names, m.Name)
	}

	assert.Equal(t, defaultDecisionOrder, names)

	jev := models[0]
	assert.Equal(t, "Jev 1.13 Free", jev.FullName)
	assert.Equal(t, "opencode_free", jev.ProviderKind)
	assert.Equal(t, "OpenCode Free", jev.ProviderName)
	assert.True(t, jev.Keyless)
	assert.True(t, jev.Free)
	assert.True(t, jev.Rest.Until.After(time.Now()), "the free Jev rests after its free tier refused it")

	assert.Equal(t, "Perplexity: Decider V1.3 (free)", models[1].FullName)
	assert.Equal(t, "openrouter", models[1].ProviderKind)
	assert.Equal(t, "openrouter", models[1].Runtime)
	assert.True(t, models[1].Free)
	assert.True(t, models[1].Rest.Until.IsZero(), "it answered")

	assert.Equal(t, "TypeSafe: Jev 1.13", models[2].FullName)
	assert.False(t, models[2].Free)
	assert.Empty(t, models[2].Unavailable)
}

// Scenario: the owner presses "Try" on the Decisions page. The decision is asked as POST /v1/systemone asks it, its
// answer given back whole, and recorded on the key named decisions, made the first time and used again after;
// the page's counts show it with its cost.
func TestTheOwnersTriedDecisionIsAnsweredAndRecorded(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	answer, err := g.server.Decide(t.Context(), []byte(decisionAsk("openrouter/typesafe/jev-1.13")))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, answer.Status)
	assert.JSONEq(t, jevAnswer, string(answer.Body))

	u := g.lastUsage(t)
	assert.Equal(t, "openrouter/typesafe/jev-1.13", u.Model)
	assert.Equal(t, "decisions", u.KeyName)

	answer, err = g.server.Decide(t.Context(), []byte(`{"model":"openrouter/openai/gpt-4o","state":"x","questions":{}}`))
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, answer.Status)

	var refusal struct {
		Error struct{ Message string } `json:"error"`
	}
	require.NoError(t, json.Unmarshal(answer.Body, &refusal))
	assert.Contains(t, refusal.Error.Message, "is not a decision model")

	_, err = g.server.Decide(t.Context(), []byte(decisionAsk("openrouter/typesafe/jev-1.13")))
	require.NoError(t, err)

	keys, err := g.svc.ListKeys(t.Context())
	require.NoError(t, err)

	made := 0

	for _, k := range keys {
		if k.Name == "decisions" {
			made++

			assert.True(t, k.Reaches(modelgateway.EndpointDecisions))
		}
	}

	assert.Equal(t, 1, made, "one decisions key, used again")

	counts, err := g.svc.DecisionCounts(t.Context(), time.Now(), []string{"openrouter/typesafe/jev-1.13"})
	require.NoError(t, err)
	assert.Equal(t, modelgateway.DecisionTally{Answered: 2, CostMicros: 32}, counts["openrouter/typesafe/jev-1.13"].Today)
	assert.Equal(t, counts["openrouter/typesafe/jev-1.13"].Today, counts["openrouter/typesafe/jev-1.13"].Month)
}

// Scenario: an Images-only key named "decisions" already exists. Decide skips it and creates "decisions-2" with
// EndpointDecisions, recording the owner's Try usage on the new key instead of the Images-only key.
func TestDecideSkipsADecisionsKeyThatCannotMakeDecisions(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	_, _, err := g.svc.AddKey(t.Context(), "decisions", nil, []modelgateway.Endpoint{modelgateway.EndpointImages})
	require.NoError(t, err)

	answer, err := g.server.Decide(t.Context(), []byte(decisionAsk("openrouter/typesafe/jev-1.13")))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, answer.Status)

	u := g.lastUsage(t)
	assert.Equal(t, "decisions-2", u.KeyName, "must not record on the Images-only decisions key")

	keys, err := g.svc.ListKeys(t.Context())
	require.NoError(t, err)

	var found bool
	for _, k := range keys {
		if k.Name == "decisions-2" {
			found = true

			assert.True(t, k.Reaches(modelgateway.EndpointDecisions))
		}
	}

	assert.True(t, found, "created decisions-2 key for decisions endpoint")
}

// Scenario: free Perplexity on OpenRouter returns 429 with a reason ("free-models-per-day"). DecisionModels reports
// the rest-until time, the cooling code, and the provider's reason instead of dropping the reason to "".
func TestFreePerplexity429KeepsItsReason(t *testing.T) {
	t.Parallel()

	const reason = "Rate limit exceeded: free-models-per-day."

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusTooManyRequests,
			`{"error":{"message":"`+reason+`","code":429}}`),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	status, _, _ := g.decide(t, g.key, decisionAsk("openrouter/perplexity/pplx-decider-v1.3:free"))
	require.Equal(t, http.StatusTooManyRequests, status)

	models, err := g.server.DecisionModels(t.Context())
	require.NoError(t, err)
	require.Len(t, models, 3)

	pplx := models[1]
	assert.Equal(t, "openrouter/perplexity/pplx-decider-v1.3:free", pplx.Name)
	assert.True(t, pplx.Rest.Until.After(time.Now()), "free Perplexity rests after 429")
	assert.Equal(t, modelgateway.CoolingRateLimit, pplx.Rest.Code)
	assert.Equal(t, reason, pplx.Rest.Reason, "provider refusal reason is preserved")
}
