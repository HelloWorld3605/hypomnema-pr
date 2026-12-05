package modelgateway_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// googleAccount is the Antigravity account logged in on the control plane.
type googleAccount struct {
	accounts
}

func (a *googleAccount) Token(
	ctx context.Context, runtime, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	token, err := a.accounts.Token(ctx, runtime, session, skip...)
	token.Project = "bright-wave-1234"

	return token, err
}

func (a *googleAccount) parked() (time.Time, string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cooling, a.reason
}

// cloudCode starts a stand-in for Google's Cloud Code backend.
func cloudCode(t *testing.T, handle http.HandlerFunc) (*httptest.Server, *seen) {
	t.Helper()

	got := &seen{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1internal:streamGenerateContent" || r.URL.Query().Get("alt") != "sse" {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.String(), http.StatusNotFound)

			return
		}

		got.add(r)
		handle(w, r)
	}))
	t.Cleanup(srv.Close)

	return srv, got
}

// newAntigravityGateway returns a gateway whose models `flash` and `pro` are
// served from the built-in Antigravity provider, then from the fallbacks.
func newAntigravityGateway(
	t *testing.T, backend *httptest.Server, subs modelgateway.Subscriptions, fallbacks ...*httptest.Server,
) chatGateway {
	t.Helper()

	return newAntigravityGatewayWithConfig(t, backend, modelgateway.Config{Subscriptions: subs}, fallbacks...)
}

// newAntigravityGatewayWithConfig is newAntigravityGateway with the server's config; the IDE's manifest is asked of
// the backend unless cfg names another address.
func newAntigravityGatewayWithConfig(
	t *testing.T, backend *httptest.Server, cfg modelgateway.Config, fallbacks ...*httptest.Server,
) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	flash := "name: flash\ntargets:\n  - {provider: antigravity-subscription, model: gemini-3.8-flash-high}\n"

	for i, p := range fallbacks {
		_, err := orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
			"name: p%d\nkind: openai_compatible\nbase_url: %s/v1\napi_key_ref: vault:p%d\nmodels: [up]\n", i, p.URL, i))
		require.NoError(t, err)

		flash += fmt.Sprintf("  - {provider: p%d, model: up}\n", i)
	}

	svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
				Admits: func(model string) bool { return !p.BelowFloor(model) },
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).WithAllowPrivateProviders(true)

	for _, model := range []string{
		flash, "name: pro\ntargets: [{provider: antigravity-subscription, model: gemini-3.1-pro-high}]\n",
	} {
		_, err = svc.ApplyModel(t.Context(), model)
		require.NoError(t, err, "the provider is built in: no one declared it")
	}

	_, key, err := svc.AddKey(t.Context(), "tool", nil, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	cfg.AntigravityBaseURL = backend.URL
	if cfg.AntigravityManifestURL == "" {
		cfg.AntigravityManifestURL = backend.URL + "/manifest"
	}
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"), cfg)
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}
}

var geminiEvents = []string{
	event(`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"hel"}]}}]}}`),
	event(`{"response":{"candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":30,"candidatesTokenCount":7,"thoughtsTokenCount":4,"totalTokenCount":41}}}`),
}

const askFlash = `{"model":"flash","messages":[{"role":"system","content":"Be brief."},` +
	`{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read"}}]`

// Scenario: a tool of the owner's asks for a model the gateway serves from
// the Antigravity account. The backend is called under the account's project
// with the IDE's user agent and none of Google's other headers, the request
// in Gemini's shape with the client's own tools and nothing else; the client
// gets OpenAI's chunks, or one completion when it does not stream; the tokens
// are recorded.
func TestAChatIsServedFromTheAntigravitySubscription(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, stream(geminiEvents...))
	g := newAntigravityGateway(t, backend, &googleAccount{})

	status, _, body := g.call(t, g.key, askFlash+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)

	sentHeaders, sent := got.last(t)
	assert.Equal(t, "Bearer access-0", sentHeaders.Get("Authorization"))
	assert.Regexp(t, `^antigravity/hub/\d+\.\d+\.\d+ \(aidev_client; os_type=darwin; arch=arm64`,
		sentHeaders.Get("User-Agent"))
	assert.Empty(t, sentHeaders.Get("X-Goog-Api-Client"))
	assert.Empty(t, sentHeaders.Get("Client-Metadata"))
	assert.Empty(t, sentHeaders.Get("X-Client-Header"))

	var envelope struct {
		Project     string  `json:"project"`
		Model       string  `json:"model"`
		RequestType *string `json:"requestType"`
		Request     struct {
			Tools []struct {
				FunctionDeclarations []json.RawMessage `json:"functionDeclarations"`
			} `json:"tools"`
		} `json:"request"`
	}

	require.NoError(t, json.Unmarshal([]byte(sent), &envelope))
	assert.Equal(t, "bright-wave-1234", envelope.Project)
	assert.Equal(t, "gemini-3.8-flash-high", envelope.Model)
	assert.Nil(t, envelope.RequestType)
	require.Len(t, envelope.Request.Tools, 1)
	assert.Len(t, envelope.Request.Tools[0].FunctionDeclarations, 1, "the client's tool and no other")

	lines := dataLines(body)
	require.Len(t, lines, 4, body)
	assert.JSONEq(t, `{"role":"assistant","content":"hel"}`, deltaOf(t, lines[0]))
	assert.Contains(t, lines[2], `"finish_reason":"stop"`)
	assert.Equal(t, "[DONE]", lines[3])

	u := g.lastUsage(t)
	assert.Equal(t, "antigravity-subscription", u.Provider)
	assert.EqualValues(t, 30, u.Tokens.Prompt)
	assert.EqualValues(t, 11, u.Tokens.Completion)
	assert.EqualValues(t, 4, u.Tokens.Reasoning)
	assert.Equal(t, "gemini-3.8-flash-high", u.UpstreamModel)
	assert.Equal(t, "gemini-3.8-flash", u.PricedModel)
	require.NotNil(t, u.CostMicros)
	assert.EqualValues(t, 64, *u.CostMicros)

	status, headers, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "application/json", headers.Get("Content-Type"))
	assert.Contains(t, body, `"content":"hello"`)
	assert.Contains(t, body, `"object":"chat.completion"`)
}

// Scenario: the account's quota for one model's group is used up. The client
// gets a 429 with the wait Google named; until then that model and siblings in
// the same quota group (gemini) are not sent to the backend again, while a
// model in the other quota group (3p, Claude/GPT) of the same account still is.
// With a second target the model is served from it.
func TestAModelWhoseQuotaIsUsedUpWaitsAndTheOthersDoNot(t *testing.T) {
	t.Parallel()

	exhausted := plain(http.StatusTooManyRequests, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED",
	  "message":"You have exhausted your capacity on this model.","details":[
	  {"reason":"QUOTA_EXHAUSTED","metadata":{"quotaResetDelay":"2h0m0s"}}]}}`)

	var got *seen

	backend, requests := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if _, body := got.last(t); containsModel(body, "claude-sonnet-5-5-high") {
			stream(geminiEvents...)(w, r)

			return
		}

		exhausted(w, r)
	})
	got = requests
	g := newAntigravityGateway(t, backend, &googleAccount{})
	_, err := g.svc.ApplyModel(t.Context(),
		"name: sonnet\ntargets: [{provider: antigravity-subscription, model: claude-sonnet-5-5-high}]\n")
	require.NoError(t, err)

	status, headers, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "account_unavailable")
	assert.Equal(t, "7200", headers.Get("Retry-After"))

	status, headers, _ = g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.NotEmpty(t, headers.Get("Retry-After"))
	assert.Equal(t, 1, got.calls(), "a model that waits is not sent to the backend")

	// Sibling in the same gemini quota group also waits without hitting upstream.
	status, headers, _ = g.call(t, g.key, `{"model":"pro","messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.NotEmpty(t, headers.Get("Retry-After"))
	assert.Equal(t, 1, got.calls(), "a sibling in the same gemini quota group also waits")

	// Model in the 3p quota group is unaffected and served by the same account.
	status, _, body = g.call(t, g.key, `{"model":"sonnet","messages":[{"role":"user","content":"hi"}]}`)
	assert.Equal(t, http.StatusOK, status, body)

	second, _ := provider(t, plain(http.StatusOK, answer))
	withFallback := newAntigravityGateway(t, backend, &googleAccount{}, second)

	status, _, body = withFallback.call(t, withFallback.key, askFlash+`}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded
}

// groupUsedUp is an account whose limits say a group's window is used up until a time (issue #576).
type groupUsedUp struct {
	googleAccount

	until time.Time
	asked []string
}

func (a *groupUsedUp) UsedUpUntil(_ context.Context, _, model string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.asked = append(a.asked, model)

	return a.until
}

// Scenario: Google answers a bare RESOURCE_EXHAUSTED with no wait, and the account's limits say the model's group
// has used up a window that resets in three hours (issue #576). The model waits until then, not the short wait of a
// rate limit, and is not sent to the backend again meanwhile.
func TestAModelWhoseGroupIsUsedUpWaitsUntilTheWindowResets(t *testing.T) {
	t.Parallel()

	backend, requests := cloudCode(t, plain(http.StatusTooManyRequests,
		`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"Resource has been exhausted (e.g. check quota)."}}`))
	account := &groupUsedUp{until: time.Now().Add(3 * time.Hour)}
	g := newAntigravityGateway(t, backend, account)

	status, headers, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "account_unavailable")

	wait, err := strconv.Atoi(headers.Get("Retry-After"))
	require.NoError(t, err)
	assert.Greater(t, wait, 3*3600-60, "until the window resets")
	assert.Equal(t, []string{"gemini-3.8-flash-high"}, account.asked, "the model as Google names it")

	status, _, _ = g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Equal(t, 1, requests.calls(), "a model that waits is not sent to the backend")
}

func containsModel(body, model string) bool {
	var envelope struct {
		Model string `json:"model"`
	}

	return json.Unmarshal([]byte(body), &envelope) == nil && envelope.Model == model
}

// Scenario: Google suspends the account for its terms, or has no capacity
// for the model. A suspended account is taken out of use until the owner turns
// it on again (CLIProxyAPI keeps the credential disabled, issue #1841), with
// its appeal link kept on it, and the request is served by the model's next
// target. A model with no capacity makes nothing wait: the next request goes
// to the backend again.
func TestASuspendedAccountIsTakenOutOfUseAndNoCapacityIsNot(t *testing.T) {
	t.Parallel()

	suspended, _ := cloudCode(t, plain(http.StatusForbidden, `{"error":{"code":403,"status":"PERMISSION_DENIED",
	  "message":"This service has been disabled in this account for violation of Terms of Service.","details":[
	  {"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TOS_VIOLATION",
	   "metadata":{"appeal_url":"https://forms.gle/appeal"}}]}}`))
	account := &googleAccount{}
	second, _ := provider(t, plain(http.StatusOK, answer))
	g := newAntigravityGateway(t, suspended, account, second)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded

	off, reasons := account.accountsRefused()
	assert.Equal(t, []string{"acc_1"}, off, "the account is out of use until the owner turns it on")
	require.Len(t, reasons, 1)
	assert.Contains(t, reasons[0], "suspended by Google")
	assert.NotContains(t, reasons[0], "forms.gle",
		"the appeal link is kept on the account, never in the reason or a log")

	until, _ := account.parked()
	assert.True(t, until.IsZero(), "nothing rests it for a time: it is off")

	appeal, kept := account.appeal("acc_1")
	assert.True(t, kept, "the appeal link is kept on the account")
	assert.Equal(t, "https://forms.gle/appeal", appeal)

	alone := newAntigravityGateway(t, suspended, &googleAccount{})

	status, _, body = alone.call(t, alone.key, askFlash+`}`)
	assert.Equal(t, http.StatusServiceUnavailable, status, "the only account is off")
	assert.Contains(t, body, "account_suspended")

	busy, got := cloudCode(t, plain(http.StatusServiceUnavailable, `{"error":{"code":503,"status":"UNAVAILABLE",
	  "message":"No capacity available for model","details":[{"reason":"MODEL_CAPACITY_EXHAUSTED"}]}}`))
	crowded := newAntigravityGateway(t, busy, &googleAccount{})

	for range 2 {
		status, _, body = crowded.call(t, crowded.key, askFlash+`}`)
		assert.Equal(t, http.StatusServiceUnavailable, status)
		assert.Contains(t, body, "No capacity")
	}

	assert.Equal(t, 2, got.calls())
}

// Scenario (ported from CLIProxyAPI's untyped 403 TOS case, issue #1841): a legacy detail names TOS_VIOLATION with
// no google.rpc.ErrorInfo type. The refusal stops the request without trying the next account, and nothing of the
// account changes: no cooldown, no appeal link, and the error is not the gateway's tos_violation.
func TestAnUntypedLegacyTermsRefusalChangesNothingOfTheAccount(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, plain(http.StatusForbidden, `{"error":{"code":403,"status":"PERMISSION_DENIED",
	  "message":"This service has been disabled in this account for violation of Terms of Service.","details":[
	  {"reason":"TOS_VIOLATION"}]}}`))
	account := &googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}}
	g := newAntigravityGateway(t, backend, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, `"cooling_code":"unknown"`, "a verdict on the request, not the account")
	assert.NotContains(t, body, "tos_violation")
	assert.Equal(t, 1, got.calls(), "the next account is not tried")

	account.mu.Lock()
	cooled := account.cooled
	account.mu.Unlock()
	assert.Empty(t, cooled, "nothing of the account changes")

	_, kept := account.appeal("acc_1")
	assert.False(t, kept, "a legacy detail's metadata is not trusted")
}

// quotaNear is an account whose limits say a window of a model's group is nearly used up until a time (issue #1841).
type quotaNear struct {
	googleAccount

	until time.Time
	asked []string
}

func (a *quotaNear) QuotaCutoffUntil(_ context.Context, _, model string) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.asked = append(a.asked, model)

	return a.until
}

// Scenario (issue #1841, OmniRoute's quota cutoff): Google refuses with a bare 429 and the account's limits say a
// window of the model's group is nearly used up, so the model rests until that window resets rather than for the
// short wait of a rate limit; it is not sent to the backend again meanwhile.
func TestAnAccountNearItsQuotaCutoffRestsUntilTheWindowResets(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, plain(http.StatusTooManyRequests,
		`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"You have exhausted your capacity on this model."}}`))
	account := &quotaNear{until: time.Now().Add(3 * time.Hour).Truncate(time.Second)}
	g := newAntigravityGateway(t, backend, account)

	status, headers, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "account_unavailable")
	assert.Equal(t, []string{"gemini-3.8-flash-high"}, account.asked)

	wait, err := strconv.Atoi(headers.Get("Retry-After"))
	require.NoError(t, err)
	assert.Greater(t, wait, 2*3600, "until the window resets")

	status, _, _ = g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Equal(t, 1, got.calls(), "a model that waits until its window resets is not sent again")
}

// Scenario (ported from OmniRoute's antigravity429Guard.ts, issue #1841): a request spends two upstream 429s across
// the accounts, then the refusal goes back to the caller instead of a third account being tried; the local answer
// is a verdict on the request, so no account is cooled for it.
func TestTwoUpstream429sEndTheRequestsFailover(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, plain(http.StatusTooManyRequests,
		`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"Resource has been exhausted (e.g. check quota)."}}`))
	account := &googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2", "acc_3"}}}
	g := newAntigravityGateway(t, backend, account)

	status, headers, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, `"code":"antigravity_request_refused"`)
	assert.Contains(t, body, `"cooling_code":"unknown"`)
	assert.NotEmpty(t, headers.Get("Retry-After"))
	assert.Equal(t, 2, got.calls(), "the third account is not tried")
}

// Scenario (issue #1959): an agent fires several requests at once. The account runs one; the others wait their
// turn and are answered after it, none refused (9router-go antigravity_connlimit.go).
func TestAnAccountRunsOneRequestAtATimeAndTheRestWait(t *testing.T) {
	t.Parallel()

	arrived, release := make(chan struct{}, 8), make(chan struct{})

	backend, got := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}

		select {
		case <-release:
		case <-r.Context().Done():
		}

		stream(geminiEvents...)(w, r)
	})
	g := newAntigravityGateway(t, backend, &googleAccount{})

	var running sync.WaitGroup

	for range 3 {
		running.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
		})
	}

	<-arrived
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, 1, got.calls(), "the others wait, they are not sent")

	for range 3 {
		release <- struct{}{}
	}

	running.Wait()
	assert.Equal(t, 3, got.calls())
}

// Scenario: two Antigravity accounts, the first with a twentieth of its
// quota for the model left. Until the gateway has read the quota the first
// account serves; a successful request makes it ask, once; from then on the
// second account serves that model while it can, and the first is kept for
// when it cannot. A single account near its quota is still used.
func TestAnAccountNearItsQuotaIsUsedLast(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, stream(geminiEvents...))
	subs := &googleAccount{accounts: accounts{
		ids:   []string{"acc_1", "acc_2"},
		quota: map[string]map[string]float64{"acc_1": {"gemini-3.8-flash-high": 0.05}, "acc_2": {}},
	}}
	g := newAntigravityGateway(t, backend, subs)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)

	sentHeaders, _ := got.last(t)
	assert.Equal(t, "Bearer access-0", sentHeaders.Get("Authorization"))
	require.Eventually(t, func() bool { return subs.asked("acc_1") == 1 }, 5*time.Second, 10*time.Millisecond)

	// The reading is stored just after it is asked for.
	require.Eventually(t, func() bool {
		g.call(t, g.key, askFlash+`}`)
		h, _ := got.last(t)

		return h.Get("Authorization") == "Bearer acc_2-access-0"
	}, 5*time.Second, 20*time.Millisecond)

	for range 3 {
		g.call(t, g.key, askFlash+`}`)
	}

	assert.Equal(t, 1, subs.asked("acc_1"), "a quota is read at most every fifteen minutes")

	alone := &googleAccount{accounts: accounts{
		quota: map[string]map[string]float64{"acc_1": {"gemini-3.8-flash-high": 0}},
	}}
	single := newAntigravityGateway(t, backend, alone)

	single.call(t, single.key, askFlash+`}`)
	require.Eventually(t, func() bool { return alone.asked("acc_1") == 1 }, 5*time.Second, 10*time.Millisecond)

	status, _, body = single.call(t, single.key, askFlash+`}`)
	assert.Equal(t, http.StatusOK, status, body)
}

// Scenario: the owner has set a rewrite for the Antigravity system instruction (issue #591). A request whose
// system prompt carries the found phrase is sent to the backend with it replaced, while a gateway with no rules
// sends it unchanged.
func TestTheOwnersRewritesAreAppliedToTheSentSystemPrompt(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, stream(geminiEvents...))
	g := newAntigravityGateway(t, backend, &googleAccount{})

	ask := `{"model":"flash","messages":[{"role":"system","content":"You are Hermes Agent. Be brief."},` +
		`{"role":"user","content":"hi"}]}`

	status, _, body := g.call(t, g.key, ask)
	require.Equal(t, http.StatusOK, status, body)
	_, sent := got.last(t)
	assert.Contains(t, sent, "You are Hermes Agent.", "no rules yet: unchanged")

	require.NoError(t, g.svc.SetAntigravityRewrites(t.Context(), []modelgateway.Rewrite{
		{Find: "You are Hermes Agent.", With: "You are a coding assistant."},
	}))

	status, _, body = g.call(t, g.key, ask)
	require.Equal(t, http.StatusOK, status, body)
	_, sent = got.last(t)
	assert.Contains(t, sent, "You are a coding assistant.")
	assert.NotContains(t, sent, "You are Hermes Agent.")

	rules, err := g.svc.AntigravityRewrites(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []modelgateway.Rewrite{{Find: "You are Hermes Agent.", With: "You are a coding assistant."}}, rules)

	require.ErrorIs(t, g.svc.SetAntigravityRewrites(t.Context(), []modelgateway.Rewrite{{Find: "  "}}),
		modelgateway.ErrInvalid)
}

// slowUsedUp is a pair of accounts whose limits are read slowly: the read of the first account's group says it is
// used up, but only once the test lets it.
type slowUsedUp struct {
	googleAccount

	asked   chan struct{}
	proceed chan struct{}
}

func (a *slowUsedUp) UsedUpUntil(_ context.Context, _, _ string) time.Time {
	a.asked <- struct{}{}
	<-a.proceed

	return time.Now().Add(3 * time.Hour)
}

// Scenario (review of PR #1978): the first request is refused for a used-up quota while the account's limits are
// still being read. The request waiting behind it takes the account's place only once the model's wait is recorded,
// so it goes to the second account, not again to the one that is used up.
func TestAWaitingRequestSeesTheQuotaWaitTheRefusedOneRecords(t *testing.T) {
	t.Parallel()

	var first atomic.Int32

	backend, _ := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer access-0" {
			first.Add(1)
			plain(http.StatusTooManyRequests,
				`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"Resource has been exhausted (e.g. check quota)."}}`)(w, r)

			return
		}

		stream(geminiEvents...)(w, r)
	})
	account := &slowUsedUp{
		googleAccount: googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}},
		asked:         make(chan struct{}, 4), proceed: make(chan struct{}),
	}
	g := newAntigravityGateway(t, backend, account)

	var wg sync.WaitGroup

	call := func() {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
		})
	}

	call()
	<-account.asked
	call()
	waitForQueued(t, g.server, "acc_1", 1)
	close(account.proceed)
	wg.Wait()

	assert.Equal(t, int32(1), first.Load(), "the waiting request does not go to the account that is used up")
}

// waitForQueued waits until n requests wait their turn on the account.
func waitForQueued(t *testing.T, server *modelgateway.Server, account string, n int) {
	t.Helper()

	require.Eventually(t, func() bool { return server.AntigravityQueued(account) == n },
		10*time.Second, time.Millisecond, "requests never queued on %s", account)
}

// Scenario (review of PR #1978): the queue of an account is full, and a request that waited its whole time is not
// the same answer: the first is queue_full, the second queue_timeout.
func TestAFullQueueAndAWaitTooLongAreAnsweredApart(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	backend, _ := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}

		stream(geminiEvents...)(w, r)
	})
	g := newAntigravityGateway(t, backend, &googleAccount{})

	var wg sync.WaitGroup

	// Registered before any wait that can stop the test, so no request outlives the database.
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}

		wg.Wait()
	})

	// One runs and eight wait; the tenth is refused at once.
	wg.Go(func() { g.call(t, g.key, askFlash+`}`) })

	for range 8 {
		wg.Go(func() { g.call(t, g.key, askFlash+`}`) })
	}

	waitForQueued(t, g.server, "acc_1", 8)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, `"code":"queue_full"`)

}

// Scenario (review of PR #1978): a request that waits its whole time for the account's place is answered 429
// queue_timeout, which is not a full queue.
func TestAWaitTooLongIsAnsweredQueueTimeout(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	backend, _ := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}

		stream(geminiEvents...)(w, r)
	})
	g := newAntigravityGateway(t, backend, &googleAccount{})
	g.server.SetAntigravityQueueWait(50 * time.Millisecond)

	var wg sync.WaitGroup

	wg.Go(func() { g.call(t, g.key, askFlash+`}`) })
	// The first holds the place: it is in the backend when the second asks.
	require.Eventually(t, func() bool { return g.server.AntigravityHeld("acc_1") }, 10*time.Second, time.Millisecond)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, `"code":"queue_timeout"`)
	assert.NotContains(t, body, "queue_full")

	close(release)
	wg.Wait()
}

// Scenario (review of PR #1978): seven requests share one account; the first five end in the model's 503 "no
// capacity" and open the model's circuit breaker. The two still waiting for the account's place are refused by the
// open breaker, not sent to Google.
func TestQueuedAntigravityHonorsOpenModelBreaker(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	backend, got := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}

		plain(http.StatusServiceUnavailable, `{"error":{"code":503,"status":"UNAVAILABLE",
		  "message":"No capacity available for model","details":[{"reason":"MODEL_CAPACITY_EXHAUSTED"}]}}`)(w, r)
	})
	g := newAntigravityGateway(t, backend, &googleAccount{})

	var wg sync.WaitGroup

	t.Cleanup(wg.Wait)

	wg.Go(func() { g.call(t, g.key, askFlash+`}`) })
	require.Eventually(t, func() bool { return g.server.AntigravityHeld("acc_1") }, 10*time.Second, time.Millisecond)

	for range 6 {
		wg.Go(func() { g.call(t, g.key, askFlash+`}`) })
	}

	waitForQueued(t, g.server, "acc_1", 6)
	close(release)
	wg.Wait()

	assert.Equal(t, 5, got.calls(), "a queued request must see the open breaker before it goes to Google")
}

// crossedAccounts starts the first request on acc_1 and the second on acc_2; each moves on to the other account.
type crossedAccounts struct {
	googleAccount

	starts atomic.Int32
}

func (a *crossedAccounts) Token(
	ctx context.Context, runtime, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	if len(skip) == 0 && a.starts.Add(1) == 2 {
		skip = []string{"acc_1"}
	}

	return a.googleAccount.Token(ctx, runtime, session, skip...)
}

// Scenario (review of PR #1978, P1): two requests start at once on two accounts, and Google answers both 503 "no
// capacity". Each moves on to the other account while the other request still holds it: neither waits for the other
// to its queue timeout, and both are served by the second account they try.
func TestTwoRequestsMovingOnToEachOthersAccountDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()

	var (
		firsts sync.Map // the account's Authorization to whether its first request was answered
		count  atomic.Int32
		both   = make(chan struct{})
	)

	backend, got := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if _, seen := firsts.LoadOrStore(r.Header.Get("Authorization"), true); !seen {
			// Each account's first request is answered once both are in the backend, so each holds its account.
			if count.Add(1) == 2 {
				close(both)
			}

			select {
			case <-both:
			case <-r.Context().Done():
			}

			plain(http.StatusServiceUnavailable, `{"error":{"code":503,"status":"UNAVAILABLE",
			  "message":"No capacity available for model","details":[{"reason":"MODEL_CAPACITY_EXHAUSTED"}]}}`)(w, r)

			return
		}

		stream(geminiEvents...)(w, r)
	})
	account := &crossedAccounts{googleAccount: googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}}}
	g := newAntigravityGateway(t, backend, account)

	const wait = 3 * time.Second

	g.server.SetAntigravityQueueWait(wait)

	var wg sync.WaitGroup

	started := time.Now()

	for range 2 {
		wg.Go(func() {
			status, _, body := g.call(t, g.key, askFlash+`}`)
			assert.Equal(t, http.StatusOK, status, body)
		})
	}

	wg.Wait()

	assert.Less(t, time.Since(started), wait, "neither request waited for the other's account to its timeout")
	assert.Equal(t, 4, got.calls(), "each request tried both accounts")
	assert.False(t, g.server.AntigravityHeld("acc_1"), "acc_1's place is free")
	assert.False(t, g.server.AntigravityHeld("acc_2"), "acc_2's place is free")
}
