package modelgateway_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Go's free models (issue #1424): Go's 5-hour, weekly and monthly limits are an allowance of its paid models alone
// (opencode console/go.mdx "Usage limits": "If you reach a limit, you can use a free model"). A model is free when Go's
// own list prices it 0 in and out; one it gives no price is not.

// goPricing is the models of the tests' provider beyond newGoGateway's: two free in Go's live list, two not.
// hungerg-free exercises the case where the live list does not mark a model free even though the Usage price book
// gives it a $0 price. How Go's list is read is subscription's (TestGoSaysWhichOfItsModelsAreFree).
var goPricing = map[string]bool{"beam-free": true, "hy4-flash-free": true, "kimi-k3": false, "hungerg-free": false}

func TestHungergFreeCountsAsPricedAtZero(t *testing.T) {
	t.Parallel()

	backend := newGoBackend(t, stream(
		event(`{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`),
		event(`{"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":10,"total_tokens":40}}`),
		event("[DONE]"),
	))
	g := newGoGatewayPriced(t, backend, &accounts{}, goPricing)

	status, _, body := g.call(t, g.key, fmt.Sprintf(askGo, "hungerg-free"))
	require.Equal(t, http.StatusOK, status, body)

	u := g.lastUsage(t)
	assert.EqualValues(t, 30, u.Tokens.Prompt)
	assert.EqualValues(t, 10, u.Tokens.Completion)
	assert.Equal(t, "hungerg-free", u.PricedModel)
	require.NotNil(t, u.CostMicros)
	assert.Zero(t, *u.CostMicros)

	report, err := g.svc.Usage(t.Context(), "24h", 0)
	require.NoError(t, err)
	assert.EqualValues(t, 1, report.Totals.Requests)
	assert.Zero(t, report.Totals.Unpriced)
}

const (
	goUsedUp = `{"type":"error","error":{"type":"GoUsageLimitError","message":"OpenCode Go usage limit reached ` +
		`(weekly, resets in 1d 17h)."}}`
	goFreeUsedUp = `{"type":"error","error":{"type":"FreeUsageLimitError","message":"Free usage limit reached."}}`
)

// goByModel answers each request as answers names for its model, the others with a short stream. The body is read
// from what goBackend recorded of it, as it reads the request first.
func goByModel(backend **goBackend, answers map[string]http.HandlerFunc) http.HandlerFunc {
	ok := stream("data: "+`{"id":"c1","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`+"\n\n",
		"data: [DONE]\n\n")

	return func(w http.ResponseWriter, r *http.Request) {
		raw := (*backend).got.lastBody()

		var body struct {
			Model string `json:"model"`
		}

		_ = json.Unmarshal([]byte(raw), &body)

		if answer, given := answers[body.Model]; given {
			answer(w, r)

			return
		}

		ok(w, r)
	}
}

// lastBody is the body of the last request seen, empty before any.
func (s *seen) lastBody() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.bodies) == 0 {
		return ""
	}

	return s.bodies[len(s.bodies)-1]
}

// modelCooling is until when the gateway wrote that a model waits on the chat route, which placement holds work by
// (orchestration placeTask); zero when it wrote nothing.
func (g chatGateway) modelCooling(t *testing.T, model string) int64 {
	t.Helper()

	var until int64

	err := g.db.QueryRowContext(t.Context(),
		`SELECT resets_at FROM gateway_model_cooling WHERE route = '/v1/chat/completions' AND model = ?`, model).
		Scan(&until)
	if err != nil {
		return 0
	}

	return until
}

// Scenario: the one Go key uses up its weekly allowance on a paid model. The paid models wait, the one whose price
// is unknown too; the free models are still served under the key, and placement is told nothing of them.
func TestAUsedUpGoAllowanceLeavesTheFreeModelsServed(t *testing.T) {
	t.Parallel()

	var backend *goBackend
	backend = newGoBackend(t, goByModel(&backend, map[string]http.HandlerFunc{
		"glm-5.3": plain(http.StatusTooManyRequests, goUsedUp),
	}))
	subs := &accounts{}
	g := newGoGatewayPriced(t, backend, subs, goPricing)

	status, _, body := g.call(t, g.key, fmt.Sprintf(askGo, "glm-5.3"))
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, modelgateway.CoolingUsageLimit, subs.codeOf("acc_1"))

	for _, free := range []string{"beam-free", "hy4-flash-free"} {
		status, _, body = g.call(t, g.key, fmt.Sprintf(askGo, free))
		require.Equal(t, http.StatusOK, status, "%s: %s", free, body)
		assert.Zero(t, g.modelCooling(t, "opencode-go/"+free), "%s: placement does not hold it", free)
	}

	calls := backend.got.calls()

	for _, paid := range []string{"kimi-k3", "minimax-m3", "hungerg-free"} {
		status, _, body = g.call(t, g.key, fmt.Sprintf(askGo, paid))
		assert.Equal(t, http.StatusTooManyRequests, status, "%s waits: %s", paid, body)
		assert.Positive(t, g.modelCooling(t, "opencode-go/"+paid), "%s: placement holds it", paid)
	}

	assert.Equal(t, calls, backend.got.calls(), "no paid model, nor one of no price, is sent to the resting key")
}

// Scenario: a key that rested on a used-up Go allowance before the upgrade, as the account's rest is kept with its
// code, serves the free models after it.
func TestAGoKeyRestingBeforeTheUpgradeServesTheFreeModels(t *testing.T) {
	t.Parallel()

	var backend *goBackend
	backend = newGoBackend(t, goByModel(&backend, nil))
	subs := &accounts{}
	require.NoError(t, subs.CoolDown(t.Context(), "opencode_go", "acc_1", time.Now().Add(41*time.Hour),
		modelgateway.CoolingUsageLimit, "OpenCode Go usage limit reached (weekly, resets in 1d 17h)."))
	g := newGoGatewayPriced(t, backend, subs, goPricing)

	status, _, body := g.call(t, g.key, fmt.Sprintf(askGo, "beam-free"))
	require.Equal(t, http.StatusOK, status, body)

	status, _, _ = g.call(t, g.key, fmt.Sprintf(askGo, "glm-5.3"))
	assert.Equal(t, http.StatusTooManyRequests, status, "a paid model still waits")
	assert.Equal(t, 1, backend.got.calls())
}

// Scenario: a free model's own limit is used up. That model of the key rests, and the key's other models, free or
// paid, are still served.
func TestAFreeModelsOwnLimitRestsThatModelAlone(t *testing.T) {
	t.Parallel()

	var backend *goBackend
	backend = newGoBackend(t, goByModel(&backend, map[string]http.HandlerFunc{
		"beam-free": plain(http.StatusTooManyRequests, goFreeUsedUp),
	}))
	subs := &accounts{}
	g := newGoGatewayPriced(t, backend, subs, goPricing)

	status, _, body := g.call(t, g.key, fmt.Sprintf(askGo, "beam-free"))
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.True(t, subs.cooledUntil().IsZero(), "the key does not rest")

	status, _, _ = g.call(t, g.key, fmt.Sprintf(askGo, "beam-free"))
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Equal(t, 1, backend.got.calls(), "the resting model is not asked again")
	assert.Positive(t, g.modelCooling(t, "opencode-go/beam-free"), "placement holds the resting model")

	for _, other := range []string{"glm-5.3", "hy4-flash-free"} {
		status, _, body = g.call(t, g.key, fmt.Sprintf(askGo, other))
		assert.Equal(t, http.StatusOK, status, "%s: %s", other, body)
	}
}

// Scenario: Go refuses the key itself on a free model, or on a paid one. The key rests for every model.
func TestARefusedGoKeyRestsItsFreeAndPaidModels(t *testing.T) {
	t.Parallel()

	for first, then := range map[string]string{"beam-free": "glm-5.3", "glm-5.3": "beam-free"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()

			backend := newGoBackend(t, plain(http.StatusUnauthorized, `{"error":{"message":"invalid key"}}`))
			subs := &goRefusalAccounts{}
			g := newGoGatewayPriced(t, backend, subs, goPricing)

			status, _, _ := g.call(t, g.key, fmt.Sprintf(askGo, first))
			require.Equal(t, http.StatusTooManyRequests, status, "the only key rests: the gateway's own 429 (#1794)")
			assert.Equal(t, modelgateway.CoolingAuth, subs.codeOf("acc_1"))

			status, _, _ = g.call(t, g.key, fmt.Sprintf(askGo, then))
			assert.Equal(t, http.StatusTooManyRequests, status)
			assert.Equal(t, 1, backend.got.calls(), "the refused key is not asked again")
		})
	}
}

// Scenario: Go refuses a free model's request for its content. Nothing rests, neither the key nor the model, and the
// request is not tried again on another key (issue #1413).
func TestAContentRefusalOfAFreeGoModelRestsNothing(t *testing.T) {
	t.Parallel()

	var backend *goBackend
	backend = newGoBackend(t, goByModel(&backend, map[string]http.HandlerFunc{
		"beam-free": plain(http.StatusForbidden, `{"error":{"code":"content_filter","message":"filtered"}}`),
	}))
	subs := &accounts{ids: []string{"acc_1", "acc_2"}}
	g := newGoGatewayPriced(t, backend, subs, goPricing)

	status, _, _ := g.call(t, g.key, fmt.Sprintf(askGo, "beam-free"))
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, 1, backend.got.calls(), "the next key is not tried")
	assert.True(t, subs.cooledUntil().IsZero(), "no key rests")

	status, _, body := g.call(t, g.key, fmt.Sprintf(askGo, "hy4-flash-free"))
	require.Equal(t, http.StatusOK, status, body)
	assert.Zero(t, g.modelCooling(t, "opencode-go/beam-free"))
}

// Scenario (issues #1277 and #1424): a key limited to one Go account finds it resting. It is told to wait, and the
// gateway writes no wait for the model, which placement would hold every other key's work by: other accounts may
// serve it. A key that may use every account, refused the same way, writes it.
func TestAKeyLimitedToSomeAccountsWritesNoWaitForTheOthers(t *testing.T) {
	t.Parallel()

	backend := newGoBackend(t, plain(http.StatusTooManyRequests, goUsedUp))
	g := newGoGateway(t, backend, &accounts{})
	own := loginAccount(t, g, "opencode_go", "own")
	_, limited, err := g.svc.AddRoutedKey(t.Context(), "limited", nil, nil,
		modelgateway.KeyRouting{Accounts: []string{own.ID}})
	require.NoError(t, err)

	status, _, body := g.call(t, limited, fmt.Sprintf(askGo, "glm-5.3"))
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Zero(t, g.modelCooling(t, "opencode-go/glm-5.3"), "the limited key speaks for its own account only")

	status, _, body = g.call(t, g.key, fmt.Sprintf(askGo, "glm-5.3"))
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Positive(t, g.modelCooling(t, "opencode-go/glm-5.3"), "a key of every account speaks for them all")
}
