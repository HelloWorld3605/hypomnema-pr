package clientapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// decisionsOver is the Decisions page's gateway: its order and counts kept in the database, its models and their
// rests given as a running gateway gives them, and a decision answered as the gateway answers it.
type decisionsOver struct {
	*modelgateway.Service

	models []modelgateway.DecisionModel
	answer modelgateway.DecisionAnswer
	asked  string
}

func (d *decisionsOver) DecisionModels(context.Context) ([]modelgateway.DecisionModel, error) {
	return d.models, nil
}

func (d *decisionsOver) Decide(_ context.Context, raw []byte) (modelgateway.DecisionAnswer, error) {
	d.asked = string(raw)

	return d.answer, nil
}

// Scenario: the owner opens Settings → Decisions. The free Jev needs no key and rests after OpenCode refused it; the
// free Perplexity decider is ready on the one OpenRouter key in use; a model whose provider is gone says why. With
// no OpenRouter key in use an OpenRouter model has none to ask with. A coordinator reads them but may not order
// them nor try one.
func TestTheOwnerSeesTheDecisionModels(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	key, err := w.svc.AddAccount(ctx, "openrouter", "key")
	require.NoError(t, err)

	until := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)
	d := &decisionsOver{Service: gatewayOver(t, w.svc), models: []modelgateway.DecisionModel{
		{
			Name: "opencode-free/jev-1.13-free", FullName: "Jev 1.13 Free", Provider: "opencode-free",
			ProviderKind: "opencode_free", ProviderName: "OpenCode Free", Keyless: true, Free: true,
			Rest: modelgateway.Rest{Until: until, Code: modelgateway.CoolingRateLimit, Reason: "Rate limit exceeded."},
		},
		{
			Name: "openrouter/perplexity/pplx-decider-v1.3:free", FullName: "Perplexity: Decider V1.3 (free)",
			Provider: "openrouter", ProviderKind: "openrouter", ProviderName: "OpenRouter", Runtime: "openrouter",
			Free: true,
		},
		{Name: "gone/jev", Provider: "gone", Unavailable: `no provider "gone"`},
	}}
	signed := &signedIn{svc: w.svc, states: map[string]subscription.State{key.ID: subscription.StateActive},
		removed: map[string]bool{}}
	w.srv.WithAccounts(signed).WithDecisions(d)

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	listed, err := pi.GetDecisionsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	require.Len(t, listed.JSON200.Models, 3)

	jev := listed.JSON200.Models[0]
	assert.Equal(t, openapi.DecisionModelLinkStateResting, jev.State)
	require.NotNil(t, jev.RestingUntil)
	assert.WithinDuration(t, until, *jev.RestingUntil, time.Second)
	assert.Equal(t, openapi.CoolingRateLimit, val(jev.CoolingCode))
	assert.Equal(t, "Rate limit exceeded.", val(jev.CoolingReason))
	assert.Nil(t, jev.Accounts, "it is asked with no account")
	assert.Equal(t, "Jev 1.13 Free", val(jev.ModelName))
	assert.Equal(t, "opencode_free", val(jev.ProviderKind))
	assert.True(t, jev.Free)

	pplx := listed.JSON200.Models[1]
	assert.Equal(t, openapi.DecisionModelLinkStateReady, pplx.State)
	assert.Equal(t, 1, val(pplx.Accounts))
	assert.Equal(t, "OpenRouter", val(pplx.ProviderName))

	gone := listed.JSON200.Models[2]
	assert.Equal(t, openapi.DecisionModelLinkStateUnavailable, gone.State)
	assert.Equal(t, `no provider "gone"`, val(gone.UnavailableReason))

	signed.states[key.ID] = subscription.StateLoginRequired

	listed, err = owner.GetDecisionsWithResponse(ctx)
	require.NoError(t, err)
	assert.Equal(t, openapi.DecisionModelLinkStateNotSetUp, listed.JSON200.Models[1].State)
	assert.Equal(t, 0, val(listed.JSON200.Models[1].Accounts), "no key it can ask with")

	ordered, err := pi.SetDecisionOrderWithResponse(ctx, openapi.DecisionOrder{
		Models: []string{"openrouter/typesafe/jev-1.13"},
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, ordered.StatusCode())

	tried, err := pi.TryDecisionWithResponse(ctx, openapi.DecisionAsk{"state": "x"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, tried.StatusCode())
	assert.Empty(t, d.asked, "nothing is asked for a token that may not")
}

// Scenario: the owner tries the page's example. The System One request reaches the gateway as he sent it; its answer
// comes back with each question's choice and probabilities, the model and the cost. A limit of every model is 429
// with the provider's words and its Retry-After; a model no decision provider has is the owner's to fix.
func TestTheOwnerTriesADecision(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	d := &decisionsOver{Service: gatewayOver(t, w.svc), answer: modelgateway.DecisionAnswer{
		Status: http.StatusOK,
		Body: []byte(`{"model":"jev-1.13-free","answers":{"status":{"choice":"needs_reply",` +
			`"probabilities":{"needs_reply":0.91,"done":0.09},"confidence":0.91}},` +
			`"usage":{"input_tokens":374,"output_tokens":48,"cost":0.0000157}}`),
	}}
	w.srv.WithDecisions(d)

	owner, _ := w.token("web", bearertoken.Owner)

	ask := openapi.DecisionAsk{
		"state": "Customer: are you coming on Friday?",
		"questions": map[string]any{"status": map[string]any{
			"type": "choice", "criteria": map[string]string{"needs_reply": "Asked.", "done": "Nothing left."},
		}},
	}

	tried, err := owner.TryDecisionWithResponse(ctx, ask)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, tried.StatusCode(), string(tried.Body))
	assert.JSONEq(t, `{"state":"Customer: are you coming on Friday?","questions":{"status":{"type":"choice",`+
		`"criteria":{"needs_reply":"Asked.","done":"Nothing left."}}}}`, d.asked)
	assert.Equal(t, "jev-1.13-free", tried.JSON200.Model)
	assert.Equal(t, "needs_reply", tried.JSON200.Answers["status"]["choice"])
	assert.Equal(t, map[string]any{"needs_reply": 0.91, "done": 0.09}, tried.JSON200.Answers["status"]["probabilities"])
	assert.InDelta(t, 0.0000157, val(tried.JSON200.Usage.Cost), 1e-12)

	d.answer = modelgateway.DecisionAnswer{
		Status: http.StatusTooManyRequests, RetryAfter: "120",
		Body: []byte(`{"error":{"message":"Rate limit exceeded: free-models-per-day.","code":429}}`),
	}

	limited, err := owner.TryDecisionWithResponse(ctx, ask)
	require.NoError(t, err)
	assert.Equal(t, http.StatusTooManyRequests, limited.StatusCode())
	assert.Equal(t, "120", limited.HTTPResponse.Header.Get("Retry-After"))
	require.NotNil(t, limited.JSONDefault)
	assert.Equal(t, "Rate limit exceeded: free-models-per-day.", limited.JSONDefault.Message)

	d.answer = modelgateway.DecisionAnswer{
		Status: http.StatusBadRequest,
		Body:   []byte(`{"error":{"message":"\"openrouter/openai/gpt-4o\" is not a decision model of OpenRouter"}}`),
	}

	refused, err := owner.TryDecisionWithResponse(ctx, ask)
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, refused.StatusCode())
	assert.Contains(t, refused.JSONDefault.Message, "is not a decision model")
}
