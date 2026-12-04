package modelgateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The decision models on POST /v1/systemone (issue #1216). The upstream stands in for
// https://openrouter.ai/api/v1/systemone; its answers are the shapes of the design's live check of 2026-12-02 (a
// choice question with instructions and criteria; model, answers, usage with input and output tokens and cost; 400
// when criteria is missing).

// decisionAsk is a triage question of the live check's shape; model is left out when empty.
func decisionAsk(model string) string {
	ask := map[string]any{
		"state": "Customer: are you coming on Friday? Owner: (no answer yet)",
		"questions": map[string]any{
			"status": map[string]any{
				"type":         "choice",
				"instructions": "Does this conversation wait on the owner's reply?",
				"criteria": map[string]string{
					"needs_reply": "The other side asked something the owner has not answered.",
					"done":        "Nothing is left to answer.",
				},
			},
		},
	}
	if model != "" {
		ask["model"] = model
	}

	raw, _ := json.Marshal(ask) //nolint:errchkjson // A map of strings always encodes.

	return string(raw)
}

// jevAnswer is OpenRouter's answer for typesafe/jev-1.13, as the live check saw it.
const jevAnswer = `{"model":"typesafe/jev-1.13-20260917","answers":{"status":{"choice":"needs_reply",` +
	`"probabilities":{"needs_reply":0.93,"done":0.07},"confidence":0.93}},` +
	`"usage":{"input_tokens":374,"output_tokens":48,"cost":0.0000157}}`

// pplxAnswer is the free Perplexity decider's answer: cost 0.
const pplxAnswer = `{"model":"perplexity/pplx-decider-v1.3","answers":{"status":{"choice":"needs_reply",` +
	`"probabilities":{"needs_reply":0.87,"done":0.13},"confidence":0.87}},` +
	`"usage":{"input_tokens":352,"output_tokens":1,"cost":0}}`

// decisionUpstream records each request to /systemone and answers it by its model.
type decisionUpstream struct {
	*httptest.Server

	got    seen
	models []string
}

func newDecisionUpstream(t *testing.T, byModel map[string]http.HandlerFunc) *decisionUpstream {
	t.Helper()

	u := &decisionUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/systemone" || r.Method != http.MethodPost {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)

			return
		}

		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		u.got.add(r)
		// add read the body; the handler reads it again (a triage decider answers by the question's state).
		r.Body = io.NopCloser(bytes.NewReader(body))

		var ask struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &ask)

		u.got.mu.Lock()
		u.models = append(u.models, ask.Model)
		u.got.mu.Unlock()

		handle, ok := byModel[ask.Model]
		if !ok {
			plain(http.StatusNotFound, `{"error":{"message":"No endpoints found for `+ask.Model+`","code":404}}`)(w, r)

			return
		}

		handle(w, r)
	}))
	t.Cleanup(u.Close)

	return u
}

func (u *decisionUpstream) asked() []string {
	u.got.mu.Lock()
	defer u.got.mu.Unlock()

	return append([]string(nil), u.models...)
}

// decisionGateway is a gateway over a migrated database, so the OpenRouter and OpenCode Free providers are the ones
// their migrations seed, with a key that may use everything, one limited to web search, and one limited to a single
// chat model, as a Dispatch's key is.
type decisionGateway struct {
	chatGateway

	searchKey, oneModelKey string
}

// newDecisionGateway is newDecisionGatewayWith whose OpenCode stand-in has no endpoint for any model, as OpenRouter
// answers 404 "No endpoints found", so the free Jev at the head of the order is passed over.
func newDecisionGateway(t *testing.T, upstream *decisionUpstream, subs modelgateway.Subscriptions) decisionGateway {
	t.Helper()

	return newDecisionGatewayWith(t, upstream, newDecisionUpstream(t, map[string]http.HandlerFunc{}), subs)
}

// newDecisionGatewayWith is a decision gateway whose OpenRouter is upstream and whose OpenCode, where the free Jev
// is asked (https://opencode.ai/zen/v1/systemone), is free.
func newDecisionGatewayWith(
	t *testing.T, upstream, free *decisionUpstream, subs modelgateway.Subscriptions,
) decisionGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	info := func(p profilestore.Provider) modelgateway.ProviderInfo {
		return modelgateway.ProviderInfo{
			Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
		}
	}

	svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return info(p), nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).
		WithProviderList(func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
			all, err := orch.Profiles().ListProviders(ctx)
			if err != nil {
				return nil, err
			}

			out := make([]modelgateway.ProviderInfo, 0, len(all))
			for _, p := range all {
				out = append(out, info(p))
			}

			return out, nil
		})

	_, key, err := svc.AddKey(t.Context(), "pi", []string{modelgateway.AllModels}, nil)
	require.NoError(t, err)

	_, searchKey, err := svc.AddKey(t.Context(), "search-only", []string{modelgateway.AllModels},
		[]modelgateway.Endpoint{modelgateway.EndpointSearch})
	require.NoError(t, err)

	_, oneModelKey, err := svc.AddKey(t.Context(), "one-model", []string{"opencode-go/glm-5.3"}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{
			Subscriptions: subs, OpenRouterBaseURL: upstream.URL, OpenCodeFreeDecisionURL: free.URL,
		})
	server.Register(mux)

	return decisionGateway{
		chatGateway: chatGateway{db: db, svc: svc, server: server, mux: mux, key: key},
		searchKey:   searchKey, oneModelKey: oneModelKey,
	}
}

func (g decisionGateway) decide(t *testing.T, key, body string) (int, http.Header, string) {
	t.Helper()

	return g.post(t, "/v1/systemone", key, body)
}

// Scenario: a Bot asks OpenRouter's Jev one choice question with its own gateway key. OpenRouter gets the question
// as it was sent, under its own name for the model and the OpenRouter key of the account, with the gateway's own
// User-Agent; the Bot gets OpenRouter's answer byte for byte; the call is one usage row with the tokens and the cost
// the answer gives (9Router handleSystemoneCore; OpenMausBot server/decider/log.ts).
func TestADecisionIsPassedThroughAndRecorded(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	ask := decisionAsk("openrouter/typesafe/jev-1.13")
	status, header, body := g.decide(t, g.key, ask)
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, jevAnswer, body)
	assert.Equal(t, "application/json", header.Get("Content-Type"))

	headers, sent := upstream.got.last(t)
	assert.Equal(t, "Bearer access-0", headers.Get("Authorization"))
	assert.Equal(t, "hypomnema/"+platform.Version, headers.Get("User-Agent"))
	assert.Empty(t, headers.Get("X-Opencode-Client"), "the gateway names itself, never another client")

	var want, got map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(ask), &want))
	require.NoError(t, json.Unmarshal([]byte(sent), &got))
	assert.JSONEq(t, `"typesafe/jev-1.13"`, string(got["model"]))
	assert.JSONEq(t, string(want["state"]), string(got["state"]))
	assert.JSONEq(t, string(want["questions"]), string(got["questions"]))

	u := g.lastUsage(t)
	assert.Equal(t, "openrouter/typesafe/jev-1.13", u.Model)
	assert.Equal(t, "openrouter", u.Provider)
	assert.Equal(t, "typesafe/jev-1.13", u.UpstreamModel)
	assert.Equal(t, "acc_1", u.AccountID)
	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
	assert.Equal(t, http.StatusOK, u.Status)
	assert.EqualValues(t, 374, u.Tokens.Prompt)
	assert.EqualValues(t, 48, u.Tokens.Completion)
	assert.False(t, u.Tokens.Estimated)
	require.NotNil(t, u.CostMicros, "the cost is the answer's own")
	assert.EqualValues(t, 16, *u.CostMicros)
	assert.Equal(t, "typesafe/jev-1.13-20260917", u.PricedModel)
}

// Scenario: a Dispatch's key may use one chat model only; it asks a decision all the same, as it may search or make
// an image: a decision is a kind of request besides chat (OmniRoute endpointCategories.ts "decisions"). A key
// limited to web search may not, and nothing reaches OpenRouter; without a key nothing is asked either.
func TestTheDecisionsKindIsAKeysToUse(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	status, _, body := g.decide(t, g.oneModelKey, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusOK, status, body)

	status, _, body = g.decide(t, g.searchKey, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusForbidden, status, body)
	assert.Contains(t, body, "endpoint_not_allowed")

	status, _, _ = g.decide(t, "", decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusUnauthorized, status)

	assert.Equal(t, 1, upstream.got.calls())
}

// Scenario: requests the gateway checks itself, before anything is asked (9Router validateSystemonePayload,
// 9router-go HandleSystemone): no state, no questions or fields, questions that are not a map, a model that is no
// decision model (a chat model of OpenCode Go, a chat model of OpenRouter's, an unknown provider, a provider's name
// alone), and fields sent to a decision model, which takes questions (fields are an extraction model's; OpenRouter's
// /systemone requires questions). Each is a 400 and OpenRouter is not called (review round 1 of PR #1713).
func TestADecisionIsCheckedBeforeItIsSent(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
		"openai/gpt-4o":     plain(http.StatusOK, `{"model":"openai/gpt-4o","answers":{},"usage":{}}`),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	for name, body := range map[string]string{
		"not JSON":             `{"model":`,
		"no state":             `{"model":"openrouter/typesafe/jev-1.13","questions":{"q":{"type":"noul"}}}`,
		"null state":           `{"model":"openrouter/typesafe/jev-1.13","state":null,"questions":{"q":{"type":"noul"}}}`,
		"no questions":         `{"model":"openrouter/typesafe/jev-1.13","state":"x"}`,
		"questions not a map":  `{"model":"openrouter/typesafe/jev-1.13","state":"x","questions":["q"]}`,
		"a chat model":         decisionAsk("opencode-go/glm-5.3"),
		"OpenRouter's chat":    decisionAsk("openrouter/openai/gpt-4o"),
		"fields for Jev":       `{"model":"openrouter/typesafe/jev-1.13","state":"x","fields":{"date":{"type":"string"}}}`,
		"fields, no model":     `{"state":"x","fields":{"date":{"type":"string"}}}`,
		"an unknown provider":  decisionAsk("nowhere/typesafe/jev-1.13"),
		"a provider alone":     decisionAsk("openrouter"),
		"a provider's prefix":  decisionAsk("openrouter/"),
		"a model not a string": `{"model":1,"state":"x","questions":{"q":{"type":"noul"}}}`,
	} {
		status, _, answer := g.decide(t, g.key, body)
		assert.Equal(t, http.StatusBadRequest, status, "%s: %s", name, answer)
		assert.Contains(t, answer, `"type":"invalid_request_error"`, name)
	}

	assert.Zero(t, upstream.got.calls(), "nothing invalid reaches OpenRouter")
}

// Scenario: OpenRouter refuses; its status and words reach the caller as they are (9Router parseUpstreamError).
// A question OpenRouter finds wrong (no criteria) rests nothing; a spent balance (402) rests the account as a chat
// call's does, and the gateway does not ask the next model for a model the caller named.
func TestADecisionsRefusalKeepsItsStatus(t *testing.T) {
	t.Parallel()

	const noCriteria = `{"error":{"message":"questions.status.criteria expected record","code":400}}`

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusBadRequest, noCriteria),
	})
	subs := &accounts{}
	g := newDecisionGateway(t, upstream, subs)

	status, _, body := g.decide(t, g.key, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusBadRequest, status)
	assert.JSONEq(t, noCriteria, body)
	assert.True(t, subs.cooledUntil().IsZero(), "the question's fault rests no account")

	u := g.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeUpstreamError, u.Outcome)
	assert.Equal(t, http.StatusBadRequest, u.Status)
	assert.Contains(t, u.Error, "criteria expected record")

	const spent = `{"error":{"message":"Insufficient credits. Add more using https://openrouter.ai/settings/credits",` +
		`"code":402}}`

	upstream2 := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusPaymentRequired, spent),
	})
	subs2 := &accounts{}
	g2 := newDecisionGateway(t, upstream2, subs2)

	status, _, body = g2.decide(t, g2.key, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusPaymentRequired, status)
	assert.JSONEq(t, spent, body)
	assert.Equal(t, modelgateway.CoolingBilling, subs2.lastCode(), "a spent balance rests the key")
	assert.Equal(t, []string{"typesafe/jev-1.13"}, upstream2.asked(), "a named model is that model alone")
}

// Scenario: a request that names no model is asked of the decision models in their order (decision 8a), the next
// when the one before is limited or fails. The free Perplexity decider says its daily free limit is reached: only
// that model of the account rests, as a free OpenCode Go model's refusal rests that model alone (issue #1424;
// OmniRoute lockModel), so the paid Jev on the same key answers, and the next request goes to Jev at once.
func TestTheDecisionModelsAreTriedInOrder(t *testing.T) {
	t.Parallel()

	limited := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Ratelimit-Limit", "50")
		w.Header().Set("X-Ratelimit-Remaining", "0")
		plain(http.StatusTooManyRequests,
			`{"error":{"message":"Rate limit exceeded: free-models-per-day.","code":429}}`)(w, r)
	}

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": limited,
		"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
	})
	subs := &accounts{}
	g := newDecisionGateway(t, upstream, subs)

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, jevAnswer, body)
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free", "typesafe/jev-1.13"}, upstream.asked())
	assert.True(t, subs.cooledUntil().IsZero(), "the free model's limit does not rest the whole key")

	u := g.lastUsage(t)
	assert.Equal(t, "openrouter/typesafe/jev-1.13", u.Model)
	assert.Equal(t, 3, u.Attempts, "the free Jev, not served here, then the two of OpenRouter")
	assert.Contains(t, []modelgateway.CoolingCode{modelgateway.CoolingRateLimit, modelgateway.CoolingUsageLimit},
		u.CoolingCode, "the free model's limit is why the request moved on")

	status, _, body = g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free", "typesafe/jev-1.13", "typesafe/jev-1.13"},
		upstream.asked(), "the resting free model is not asked again")
}

// Scenario: the first decision model answers: the next is never asked, and the cost 0 of a free model is recorded
// as 0, not as unpriced.
func TestTheFirstDecisionModelThatAnswersIsKept(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, pplxAnswer),
		"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, pplxAnswer, body)
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free"}, upstream.asked())

	u := g.lastUsage(t)
	assert.Equal(t, "openrouter/perplexity/pplx-decider-v1.3:free", u.Model)
	require.NotNil(t, u.CostMicros)
	assert.Zero(t, *u.CostMicros)
}

// Scenario: no OpenRouter key was added: the gateway says so (503) and asks nothing.
func TestADecisionWithoutAnAccountSaysSo(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{})
	g := newDecisionGateway(t, upstream, &accounts{none: true})

	status, _, body := g.decide(t, g.key, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.Contains(t, body, "no_account")
	assert.Zero(t, upstream.got.calls())
}

// Scenario: a decision model is never chat (OmniRoute config/decisionsProviders.ts): GET /v1/models lists none of
// OpenRouter's, a chat request naming one is not served, and a gateway model cannot target OpenRouter, so no chain
// of a model or a Bot's fallbacks reaches one.
func TestADecisionModelIsNeverChat(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+g.key)
	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "openrouter/")

	status, _, body := g.call(t, g.key,
		`{"model":"openrouter/typesafe/jev-1.13","messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Contains(t, body, "model_not_found")

	_, err := g.svc.ApplyModel(t.Context(),
		"name: decider\ntargets:\n  - provider: openrouter\n    model: typesafe/jev-1.13\n")
	require.ErrorIs(t, err, modelgateway.ErrInvalid)

	assert.Zero(t, upstream.got.calls())
}

// notServed is OpenRouter's answer for a model it has no endpoint for, as the design's live check saw it for
// inception/mercury-decide:free.
const notServed = `{"error":{"message":"No endpoints found for perplexity/pplx-decider-v1.3:free.","code":404}}`

// Scenario (review round 1 of PR #1713, P1): with no model, a free decider that cannot serve the request (OpenRouter
// has no endpoint for it now) is passed over and Jev answers; the record says two were asked. A caller that names
// the free decider gets OpenRouter's own 404, as decision 7 keeps a status.
func TestTheDefaultOrderPassesOverAModelNotServed(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusNotFound, notServed),
		"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, jevAnswer, body)
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free", "typesafe/jev-1.13"}, upstream.asked())
	assert.Equal(t, 3, g.lastUsage(t).Attempts)

	status, _, body = g.decide(t, g.key, decisionAsk("openrouter/perplexity/pplx-decider-v1.3:free"))
	assert.Equal(t, http.StatusNotFound, status)
	assert.JSONEq(t, notServed, body)
}

// Scenario (review round 1 of PR #1713, P1): the free decider answers 200, then its body breaks off, or it is no
// System One answer (OpenRouter's DecisionsResponse requires model, answers and usage). The gateway reads the whole
// answer before it answers, so nothing reaches the caller from it: with no model Jev answers; a caller that named
// the decider gets 502.
func TestADecisionWhoseAnswerBreaksIsNotPassedOn(t *testing.T) {
	t.Parallel()

	cut := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(pplxAnswer)))
		w.WriteHeader(http.StatusOK)
		// Less than the length said: the server closes the connection, and the reader meets an unexpected EOF.
		_, _ = io.WriteString(w, pplxAnswer[:24])
	}

	for name, handle := range map[string]http.HandlerFunc{
		"cut off":       cut,
		"not an answer": plain(http.StatusOK, `{"error":{"message":"upstream ended early","code":502}}`),
	} {
		upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
			"perplexity/pplx-decider-v1.3:free": handle,
			"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
		})
		g := newDecisionGateway(t, upstream, &accounts{})

		status, _, body := g.decide(t, g.key, decisionAsk(""))
		require.Equal(t, http.StatusOK, status, "%s: %s", name, body)
		assert.JSONEq(t, jevAnswer, body, name)
		assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free", "typesafe/jev-1.13"}, upstream.asked(), name)

		// A gateway of its own: the refusal a 200 carries rests the free model as an upstream 502 does.
		named := newDecisionGateway(t, upstream, &accounts{})

		status, _, body = named.decide(t, named.key, decisionAsk("openrouter/perplexity/pplx-decider-v1.3:free"))
		assert.Equal(t, http.StatusBadGateway, status, "%s: %s", name, body)
		assert.NotContains(t, body, "needs_reply", name)
		if name == "cut off" {
			assert.Contains(t, body, "upstream_failed", name)
		}
	}
}

// Scenario: a refusal for the provider's safety policy is the request's, whatever its status (issue #1413): it never
// moves to the next model, on a 404 as on any other.
func TestASafetyRefusalNeverMovesToTheNextModel(t *testing.T) {
	t.Parallel()

	const refusal = `{"error":{"message":"This request has been flagged for possible cybersecurity risk.",` +
		`"code":"cyber_policy"}}`

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusNotFound, refusal),
		"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	assert.Equal(t, http.StatusNotFound, status)
	assert.JSONEq(t, refusal, body)
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free"}, upstream.asked())
	assert.Equal(t, modelgateway.RefusalPolicy, g.lastUsage(t).Refusal)
}

// Scenario (review round 1 of PR #1713, P2): OpenRouter echoes the key it was sent in its refusal. The key reaches
// neither the caller nor the usage row (OmniRoute open-sse/handlers/systemOne.ts redactConnectionSecrets: the whole
// configured value is always removed).
func TestAKeyEchoedInARefusalIsNotPassedOn(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		// The key the fake accounts give (access-0), as OpenRouter would echo the one it was sent.
		"typesafe/jev-1.13": plain(http.StatusPaymentRequired,
			`{"error":{"message":"Insufficient credits for key access-0","code":402}}`),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	status, _, body := g.decide(t, g.key, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusPaymentRequired, status)
	assert.NotContains(t, body, "access-0")
	assert.Contains(t, body, "Insufficient credits")

	u := g.lastUsage(t)
	assert.NotContains(t, u.Error, "access-0")
	assert.Contains(t, u.Error, "Insufficient credits")
}

// Scenario (review round 1 of PR #1713, P2): the owner had named an API provider openrouter before, so the
// migration left it as it is and seeded none. A decision says why it cannot be asked: the name is held by a provider
// of another kind.
func TestADecisionSaysWhenTheNameOpenRouterIsTaken(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	// OpenCode Free's name held the same way, so no model of the order can be asked.
	_, err := g.db.ExecContext(t.Context(),
		`UPDATE providers SET kind = 'openai_compatible' WHERE name IN ('openrouter', 'opencode-free')`)
	require.NoError(t, err)

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	assert.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.Contains(t, body, `provider \"openrouter\" is of kind openai_compatible`)

	status, _, body = g.decide(t, g.key, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Zero(t, upstream.got.calls())
}

// Scenario (review round 2 of PR #1713, P1): with no model, the free decider answers 200 with answers but no model or
// usage. OpenRouter's DecisionsResponse requires model, answers and usage: anything less is no answer, so Jev is
// asked and the one row is Jev's; a caller that named the decider gets 502.
func TestADecisionAnswerWithoutModelOrUsageIsNoAnswer(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, `{"answers":{}}`),
		"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
	})
	g := newDecisionGateway(t, upstream, &accounts{})

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, jevAnswer, body)
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free", "typesafe/jev-1.13"}, upstream.asked())

	rows, err := g.svc.ListUsage(t.Context(), 10)
	require.NoError(t, err)
	require.Len(t, rows, 1, "one row a request")
	assert.Equal(t, "openrouter/typesafe/jev-1.13", rows[0].Model)
	assert.Equal(t, 3, rows[0].Attempts)

	status, _, body = g.decide(t, g.key, decisionAsk("openrouter/perplexity/pplx-decider-v1.3:free"))
	assert.Equal(t, http.StatusBadGateway, status, body)
	assert.Contains(t, body, "upstream_failed")

	u := g.lastUsage(t)
	assert.Equal(t, "openrouter/perplexity/pplx-decider-v1.3:free", u.Model)
	assert.NotEqual(t, modelgateway.OutcomeOK, u.Outcome)
}

// Scenario (review round 2 of PR #1713, P2): OpenRouter echoes the key escaped, as JSON (\u0061…) or as a URL
// (%61…). Decoded, it is still the key: it reaches neither the caller, nor the usage row, nor the account's rest.
func TestAKeyEchoedEscapedIsNotPassedOn(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusPaymentRequired,
			`{"error":{"message":"Insufficient credits for key \u0061ccess-0 (acc%65ss-0)","code":402}}`),
	})
	subs := &accounts{}
	g := newDecisionGateway(t, upstream, subs)

	status, _, body := g.decide(t, g.key, decisionAsk("openrouter/typesafe/jev-1.13"))
	assert.Equal(t, http.StatusPaymentRequired, status)

	var refusal struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &refusal), body)
	shown, err := url.QueryUnescape(refusal.Error.Message)
	require.NoError(t, err)
	assert.NotContains(t, shown, "access-0", "the caller")
	assert.Contains(t, shown, "Insufficient credits")

	u := g.lastUsage(t)
	assert.NotContains(t, unescaped(t, u.Error), "access-0", "the usage row")
	assert.NotContains(t, unescaped(t, subs.lastReason()), "access-0", "the account's rest")
}

// unescaped is a text with its URL escapes decoded.
func unescaped(t *testing.T, text string) string {
	t.Helper()

	out, err := url.QueryUnescape(text)
	require.NoError(t, err)

	return out
}

// Scenario (review round 2 of PR #1713, P2): a safety refusal OpenRouter wraps in a 404, or in a 200 that carries only
// an error, is the request's, whatever the status: it never moves to Jev (issue #1413).
func TestAWrappedSafetyRefusalNeverMovesOn(t *testing.T) {
	t.Parallel()

	const flagged = `{"error":{"message":"Input was flagged: content_policy_violation","code":403}}`

	for name, handle := range map[string]http.HandlerFunc{
		"in a 404":        plain(http.StatusNotFound, flagged),
		"in a 200, alone": plain(http.StatusOK, flagged),
	} {
		upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
			"perplexity/pplx-decider-v1.3:free": handle,
			"typesafe/jev-1.13":                 plain(http.StatusOK, jevAnswer),
		})
		g := newDecisionGateway(t, upstream, &accounts{})

		status, _, body := g.decide(t, g.key, decisionAsk(""))
		assert.NotEqual(t, http.StatusOK, status, "%s: %s", name, body)
		assert.Contains(t, body, "content_policy_violation", name)
		assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free"}, upstream.asked(), name)
	}
}

// freeJevAnswer is OpenCode's answer for jev-1.13-free, as the design's live check saw it: no key, billed free.
const freeJevAnswer = `{"model":"jev-1.13-free","answers":{"status":{"choice":"needs_reply",` +
	`"probabilities":{"needs_reply":0.99,"done":0.01},"confidence":0.99}},` +
	`"usage":{"input_tokens":374,"output_tokens":1,"cost":0,"opencode":{"billing_source":"free"}}}`

// Scenario (decision 8a of issue #1216): with no model, OpenCode's free Jev is asked first, on
// https://opencode.ai/zen/v1/systemone with Bearer public and the gateway's own User-Agent, with no OpenCode client
// header and not through #1706's relay; it needs no account, so it answers with no OpenRouter key at all, and
// OpenRouter is not asked. Its row names no account and costs 0.
func TestTheFreeJevIsAskedFirst(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"typesafe/jev-1.13": plain(http.StatusOK, jevAnswer),
	})
	free := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"jev-1.13-free": plain(http.StatusOK, freeJevAnswer),
	})
	g := newDecisionGatewayWith(t, upstream, free, &accounts{none: true})

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, freeJevAnswer, body)
	assert.Equal(t, []string{"jev-1.13-free"}, free.asked())
	assert.Zero(t, upstream.got.calls(), "OpenRouter is not asked")

	headers, sent := free.got.last(t)
	assert.Equal(t, "Bearer public", headers.Get("Authorization"))
	assert.Equal(t, "hypomnema/"+platform.Version, headers.Get("User-Agent"))
	assert.Empty(t, headers.Get("X-Opencode-Client"), "the gateway names itself, never OpenCode's CLI")
	assert.Empty(t, headers.Get("X-Opencode-Session"))
	assert.Contains(t, sent, `"questions"`)

	u := g.lastUsage(t)
	assert.Equal(t, "opencode-free/jev-1.13-free", u.Model)
	assert.Equal(t, "opencode-free", u.Provider)
	assert.Empty(t, u.AccountID)
	assert.Equal(t, 1, u.Attempts)
	require.NotNil(t, u.CostMicros)
	assert.Zero(t, *u.CostMicros)

	status, _, body = g.decide(t, g.key, decisionAsk("opencode-free/jev-1.13-free"))
	require.Equal(t, http.StatusOK, status, body)
}

// Scenario (decision 8a): the free Jev is limited (OpenCode's FreeUsageLimitError) or fails (a 500): the order moves
// on to OpenRouter's free Perplexity decider. A limited free Jev rests, so the next request goes to OpenRouter at once.
func TestTheFreeJevMovesOnToOpenRouter(t *testing.T) {
	t.Parallel()

	for name, handle := range map[string]http.HandlerFunc{
		"limited": plain(http.StatusTooManyRequests,
			`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Rate limit exceeded. Please try again later."}}`),
		"fails": plain(http.StatusInternalServerError, `{"error":{"message":"internal error"}}`),
	} {
		upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
			"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, pplxAnswer),
		})
		free := newDecisionUpstream(t, map[string]http.HandlerFunc{"jev-1.13-free": handle})
		g := newDecisionGatewayWith(t, upstream, free, &accounts{})

		status, _, body := g.decide(t, g.key, decisionAsk(""))
		require.Equal(t, http.StatusOK, status, "%s: %s", name, body)
		assert.JSONEq(t, pplxAnswer, body, name)
		assert.Equal(t, []string{"jev-1.13-free"}, free.asked(), name)
		assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free"}, upstream.asked(), name)

		u := g.lastUsage(t)
		assert.Equal(t, "openrouter/perplexity/pplx-decider-v1.3:free", u.Model, name)
		assert.Equal(t, 2, u.Attempts, name)

		if name == "limited" {
			status, _, body = g.decide(t, g.key, decisionAsk(""))
			require.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, []string{"jev-1.13-free"}, free.asked(), "the limited free Jev rests")
		}
	}
}

// Scenario (review round 4 of PR #1713, P1): with no model, OpenCode's free Jev sends no headers within the gateway's
// own wait for them, while the caller still waits. That deadline is the upstream's failure, not the caller's: the
// order moves on to OpenRouter's free Perplexity decider and the caller gets its answer, as the chat route stops only
// when its caller's context is done (chat.go, botFallbacks).
func TestAFreeJevThatNeverAnswersMovesOn(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, pplxAnswer),
	})
	free := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"jev-1.13-free": func(_ http.ResponseWriter, r *http.Request) {
			// No headers until the gateway gives up waiting for them and closes the connection.
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		},
	})
	g := newDecisionGatewayWith(t, upstream, free, &accounts{})
	g.server.ShortenProviderHeaderTimeouts(200*time.Millisecond, 200*time.Millisecond)

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, pplxAnswer, body)
	assert.Equal(t, []string{"jev-1.13-free"}, free.asked())
	assert.Equal(t, []string{"perplexity/pplx-decider-v1.3:free"}, upstream.asked())
	assert.Equal(t, 2, g.lastUsage(t).Attempts)
}

// Scenario (review round 4 of PR #1713, P2): the free Jev rests after OpenCode's FreeUsageLimitError. A caller that
// names it is told the model rests (model_resting, with when it is free again), not that no account can be used,
// and its row records no missing account.
func TestARestingFreeJevSaysTheModelRests(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"perplexity/pplx-decider-v1.3:free": plain(http.StatusOK, pplxAnswer),
	})
	free := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"jev-1.13-free": plain(http.StatusTooManyRequests,
			`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Rate limit exceeded. Please try again later."}}`),
	})
	g := newDecisionGatewayWith(t, upstream, free, &accounts{})

	status, _, body := g.decide(t, g.key, decisionAsk(""))
	require.Equal(t, http.StatusOK, status, body)

	status, header, body := g.decide(t, g.key, decisionAsk("opencode-free/jev-1.13-free"))
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, "model_resting")
	assert.NotContains(t, body, "account_unavailable")
	assert.NotEmpty(t, header.Get("Retry-After"))
	assert.Equal(t, []string{"jev-1.13-free"}, free.asked(), "a resting model is not asked")

	u := g.lastUsage(t)
	assert.Equal(t, "opencode-free/jev-1.13-free", u.Model)
	assert.NotEqual(t, modelgateway.OutcomeNoAccount, u.Outcome)
}

// Scenario (issue #1717): no OpenRouter key was added and OpenCode's free Jev rests after a 429 FreeUsageLimitError.
// On the default order, Jev's gateway-synthesized rest answer must not hide the missing OpenRouter key: the caller
// gets 503 no_account with the hint to add a key, while a caller naming Jev directly still gets 429 model_resting.
func TestARestingFreeJevDoesNotHideAMissingOpenRouterKey(t *testing.T) {
	t.Parallel()

	upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{})
	free := newDecisionUpstream(t, map[string]http.HandlerFunc{
		"jev-1.13-free": plain(http.StatusTooManyRequests,
			`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Rate limit exceeded. Please try again later."}}`),
	})
	g := newDecisionGatewayWith(t, upstream, free, &accounts{none: true})

	// First request hits upstream Jev, gets its real 429 refusal, and puts Jev into rest.
	status, _, body := g.decide(t, g.key, decisionAsk(""))
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, "FreeUsageLimitError")
	assert.Equal(t, []string{"jev-1.13-free"}, free.asked())

	// Second request on the default order: Jev rests, OpenRouter has no key -> 503 no_account, not 429 model_resting.
	status, _, body = g.decide(t, g.key, decisionAsk(""))
	assert.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.Contains(t, body, "no_account")
	assert.Contains(t, body, "add an API key on the Models page")
	assert.NotContains(t, body, "model_resting")
	assert.Equal(t, []string{"jev-1.13-free"}, free.asked(), "the resting free Jev is not asked again")

	u := g.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeNoAccount, u.Outcome)
	assert.Equal(t, http.StatusServiceUnavailable, u.Status)

	// Naming the resting free Jev directly still answers 429 model_resting.
	status, header, body := g.decide(t, g.key, decisionAsk("opencode-free/jev-1.13-free"))
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, "model_resting")
	assert.NotEmpty(t, header.Get("Retry-After"))
}

// Scenario (issue #1717): a literal % (such as "100%", "%ZZ", or a trailing "%") in a refusal body must not stop a
// URL-escaped API key elsewhere in the same string from being redacted from the response, usage row, and rest reason.
func TestAPlainPercentDoesNotBypassEscapedKeyRedaction(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		body         string
		wantContains string
	}{
		{
			name:         "JSON with 100% before escaped key",
			body:         `{"error":{"message":"100% failed for key acc%65ss-0","code":402}}`,
			wantContains: "100% failed",
		},
		{
			name:         "JSON with invalid %ZZ and trailing %",
			body:         `{"error":{"message":"%ZZ acc%65ss-0 50%","code":402}}`,
			wantContains: "%ZZ",
		},
		{
			name:         "JSON with double percent before escaped key",
			body:         `{"error":{"message":"quota %%61ccess-0 exceeded","code":402}}`,
			wantContains: "quota",
		},
		{
			name:         "plain text with 100% and escaped key",
			body:         `100% limit for acc%65ss-0`,
			wantContains: "100% limit",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
				"typesafe/jev-1.13": plain(http.StatusPaymentRequired, tc.body),
			})
			subs := &accounts{}
			g := newDecisionGateway(t, upstream, subs)

			status, _, body := g.decide(t, g.key, decisionAsk("openrouter/typesafe/jev-1.13"))
			assert.Equal(t, http.StatusPaymentRequired, status)
			assert.NotContains(t, body, "access-0", "raw key must not reach caller")
			assert.NotContains(t, body, "acc%65ss-0", "escaped key must not reach caller")
			assert.NotContains(t, body, "%61ccess-0", "escaped key must not reach caller")
			assert.Contains(t, body, tc.wantContains)

			u := g.lastUsage(t)
			assert.NotContains(t, u.Error, "access-0", "raw key must not reach usage row")
			assert.NotContains(t, u.Error, "acc%65ss-0", "escaped key must not reach usage row")
			assert.NotContains(t, u.Error, "%61ccess-0", "escaped key must not reach usage row")

			reason := subs.lastReason()
			assert.NotContains(t, reason, "access-0", "raw key must not reach rest reason")
			assert.NotContains(t, reason, "acc%65ss-0", "escaped key must not reach rest reason")
			assert.NotContains(t, reason, "%61ccess-0", "escaped key must not reach rest reason")
		})
	}
}

// Scenario (issue #1717): the caller cancels while an upstream error body is still being read. The usage row records
// client_gone (not upstream_error), and the account is not cooled.
func TestCancelWhileReadingDecisionErrorBodyRecordsClientGone(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		model string
	}{
		{name: "OpenRouter", model: "openrouter/typesafe/jev-1.13"},
		{name: "OpenCode Free", model: "opencode-free/jev-1.13-free"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			started := make(chan struct{})
			slowError := func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"message":"partial`)

				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}

				close(started)
				<-r.Context().Done()
			}

			upstream := newDecisionUpstream(t, map[string]http.HandlerFunc{
				"typesafe/jev-1.13": slowError,
			})
			free := newDecisionUpstream(t, map[string]http.HandlerFunc{
				"jev-1.13-free": slowError,
			})
			subs := &accounts{}
			g := newDecisionGatewayWith(t, upstream, free, subs)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			go func() {
				<-started
				cancel()
			}()

			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/systemone",
				bytes.NewBufferString(decisionAsk(tc.model)))
			req.Header.Set("Authorization", "Bearer "+g.key)
			req.Header.Set("Content-Type", "application/json")

			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, req)

			u := g.lastUsage(t)
			assert.Equal(t, modelgateway.OutcomeClientGone, u.Outcome)
			assert.True(t, subs.cooledUntil().IsZero(), "client cancel must not cool the account")
		})
	}
}
