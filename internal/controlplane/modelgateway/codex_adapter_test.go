package modelgateway_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// accounts stands in for the accounts logged in on the control plane: one
// account unless ids names several, taken in that order. A token can be
// refused, and an account can cool down.
type accounts struct {
	mu sync.Mutex
	// none says no account is logged in.
	none bool
	// ids are the accounts, in order; empty means the one account "acc_1".
	ids []string
	// keepCooling makes a cooling account still be given, so a test can see
	// what its next failure does.
	keepCooling bool
	// quota is what the vendor says is left of each account's quota per model.
	quota map[string]map[string]float64

	refreshes  int
	refreshErr error
	// cooling, code and reason are the last cooldown; cooled holds each
	// account's, codes why each rests, and waits how long each one was, in
	// order.
	cooling   time.Time
	code      modelgateway.CoolingCode
	reason    string
	cooled    map[string]time.Time
	codes     map[string]modelgateway.CoolingCode
	reasons   map[string]string
	waits     map[string][]time.Duration
	quotaAsks map[string]int
	// noted is what the gateway said is left of each account's whole quota.
	noted map[string]float64
	// answers is what NoteAnswer was given last, by account.
	answers map[string]string
	// off are the accounts whose workspace was taken out of use (issue #1414), and offReasons why, in order.
	off        []string
	offReasons []string
	// refused are the accounts taken out of use because the vendor refused them for good (issue #1763), and
	// refusedReasons why, in order.
	refused        []string
	refusedReasons []string
	// onAnswer, when given, is called once the gateway has an answer's headers (NoteAnswer), such as for its caller
	// to leave then (issue #1620).
	onAnswer func()
	// appeals are the appeal links the gateway kept per account (issue #1841), and appealClears the accounts whose
	// link it cleared once a call worked.
	appeals      map[string]string
	appealClears []string
}

// Appeal records the link Google gave to appeal a suspended account (issue #1841).
func (a *accounts) Appeal(_ context.Context, token modelgateway.AccountToken, url string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.appeals == nil {
		a.appeals = map[string]string{}
	}

	a.appeals[token.AccountID] = url

	return nil
}

// AppealCleared records an account whose appeal link was forgotten (issue #1841).
func (a *accounts) AppealCleared(_ context.Context, token modelgateway.AccountToken) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.appealClears = append(a.appealClears, token.AccountID)

	return nil
}

// appeal is the link kept for an account, and whether one was.
func (a *accounts) appeal(id string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	url, ok := a.appeals[id]

	return url, ok
}

// TakeWorkspaceOff records an account whose workspace the vendor deactivated (issue #1414).
func (a *accounts) TakeWorkspaceOff(_ context.Context, _, id, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.off, a.offReasons = append(a.off, id), append(a.offReasons, reason)

	return nil
}

// workspacesOff are the accounts whose workspace was taken out of use, and why, in order.
func (a *accounts) workspacesOff() ([]string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Clone(a.off), slices.Clone(a.offReasons)
}

// TakeAccountOff records an account the vendor refused for good (issue #1763).
func (a *accounts) TakeAccountOff(
	_ context.Context, _ string, token modelgateway.AccountToken, reason string,
) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.refused, a.refusedReasons = append(a.refused, token.AccountID), append(a.refusedReasons, reason)

	return true, nil
}

// accountsRefused are the accounts taken out of use as refused for good, and why, in order.
func (a *accounts) accountsRefused() ([]string, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Clone(a.refused), slices.Clone(a.refusedReasons)
}

func (a *accounts) Token(ctx context.Context, _, _ string, skip ...string) (modelgateway.AccountToken, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.none {
		return modelgateway.AccountToken{}, modelgateway.ErrNoAccount
	}

	ids := a.ids
	if len(ids) == 0 {
		ids = []string{"acc_1"}
	}

	var free modelgateway.Rest

	for _, id := range ids {
		if slices.Contains(skip, id) {
			continue
		}

		if until := a.cooled[id]; until.After(time.Now()) && !a.keepCooling && !a.paidOnly(ctx, id) {
			if free.Until.IsZero() || until.Before(free.Until) {
				free = modelgateway.Rest{Until: until, Code: a.codes[id], Reason: a.reasons[id]}
			}

			continue
		}

		token := "access-" + strconv.Itoa(a.refreshes)
		if id != "acc_1" {
			token = id + "-" + token
		}

		return modelgateway.AccountToken{
			AccountID: id, ExternalID: "chatgpt-account", AccessToken: token, Version: a.refreshes + 1,
		}, nil
	}

	if !free.Until.IsZero() {
		return modelgateway.AccountToken{}, &modelgateway.CoolingError{
			Until: free.Until, Code: free.Code, Reason: free.Reason,
		}
	}

	return modelgateway.AccountToken{}, modelgateway.ErrNoAccount
}

func (a *accounts) TokenAfterRefusal(
	ctx context.Context, refused modelgateway.AccountToken,
) (modelgateway.AccountToken, error) {
	a.mu.Lock()
	a.refreshes++
	a.mu.Unlock()
	if a.refreshErr != nil {
		return modelgateway.AccountToken{}, a.refreshErr
	}

	// The same account, whatever comes before it.
	all := a.ids
	if len(all) == 0 {
		all = []string{"acc_1"}
	}

	others := slices.DeleteFunc(slices.Clone(all), func(id string) bool { return id == refused.AccountID })

	return a.Token(ctx, "", "", others...)
}

func (a *accounts) FirstFree(
	ctx context.Context, _ string, modelReset func(string) modelgateway.Rest,
) (modelgateway.Rest, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ids := a.ids
	if len(ids) == 0 {
		ids = []string{"acc_1"}
	}
	var first modelgateway.Rest
	for _, id := range ids {
		rest := modelgateway.Rest{Until: a.cooled[id], Code: a.codes[id], Reason: a.reasons[id]}
		if a.paidOnly(ctx, id) {
			rest = modelgateway.Rest{}
		}
		if modelReset != nil && modelReset(id).Until.After(rest.Until) {
			rest = modelReset(id)
		}
		if !rest.Until.After(time.Now()) || a.keepCooling || a.none {
			return modelgateway.Rest{}, nil
		}
		if first.Until.IsZero() || rest.Until.Before(first.Until) {
			first = rest
		}
	}
	return first, nil
}

// paidOnly says an account's rest does not hold the request of ctx: one for a model Go gives free, while the
// account rests on a used-up Go allowance, as subscription.Service reads it (issue #1424). The caller holds a.mu.
func (a *accounts) paidOnly(ctx context.Context, id string) bool {
	return modelgateway.FreeModel(ctx) && a.codes[id] == modelgateway.CoolingUsageLimit
}

func (a *accounts) MarkTokenRefused(context.Context, modelgateway.AccountToken) error { return nil }

func (a *accounts) CoolDown(
	_ context.Context, _, id string, until time.Time, code modelgateway.CoolingCode, reason string,
) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.cooled == nil {
		a.cooled, a.waits = map[string]time.Time{}, map[string][]time.Duration{}
		a.codes, a.reasons = map[string]modelgateway.CoolingCode{}, map[string]string{}
	}

	a.cooling, a.code, a.reason = until, code, reason
	a.cooled[id], a.codes[id], a.reasons[id] = until, code, reason
	a.waits[id] = append(a.waits[id], time.Until(until).Round(time.Second))

	return nil
}

func (a *accounts) Quota(_ context.Context, id string) (map[string]float64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.quotaAsks == nil {
		a.quotaAsks = map[string]int{}
	}

	a.quotaAsks[id]++

	return a.quota[id], nil
}

// NoteAnswer keeps the 5-hour window an answer's headers named, by account.
func (a *accounts) NoteAnswer(runtime, id string, h http.Header) {
	if a.onAnswer != nil {
		a.onAnswer()
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.answers == nil {
		a.answers = map[string]string{}
	}

	a.answers[id] = runtime + " " + h.Get("Anthropic-Ratelimit-Unified-5h-Utilization")
}

func (a *accounts) answerNoted(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.answers[id]
}

func (a *accounts) NoteQuota(id string, left float64) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.noted == nil {
		a.noted = map[string]float64{}
	}

	a.noted[id] = left
}

// quotaNoted is what was last said to be left of an account's whole quota.
func (a *accounts) quotaNoted(id string) (float64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	left, ok := a.noted[id]

	return left, ok
}

func (a *accounts) cooledUntil() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cooling
}

// lastReason is what the last cooldown said, in the provider's words.
func (a *accounts) lastReason() string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.reason
}

// lastCode is why the last cooldown rests its account (issue #1305).
func (a *accounts) lastCode() modelgateway.CoolingCode {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.code
}

// codeOf is why an account rests.
func (a *accounts) codeOf(id string) modelgateway.CoolingCode {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.codes[id]
}

// waited returns how long each cooldown of an account was, in order.
// refreshCount is how many times an account's sign-in was refreshed.
func (a *accounts) refreshCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.refreshes
}

func (a *accounts) waited(id string) []time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Clone(a.waits[id])
}

func (a *accounts) asked(id string) int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.quotaAsks[id]
}

// codexBackend starts a stand-in for chatgpt.com/backend-api/codex that
// records what it gets and answers with handle.
func codexBackend(t *testing.T, handle http.HandlerFunc) (*httptest.Server, *seen) {
	t.Helper()

	got := &seen{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" || r.Method != http.MethodPost {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)

			return
		}

		got.add(r)
		handle(w, r)
	}))
	t.Cleanup(srv.Close)

	return srv, got
}

// newCodexGateway returns a gateway whose model `sol` is served from the
// built-in Codex provider, then from the given OpenAI-compatible providers.
func newCodexGateway(
	t *testing.T, backend *httptest.Server, subs modelgateway.Subscriptions, fallbacks ...*httptest.Server,
) chatGateway {
	t.Helper()

	return newCodexGatewayWithConfig(t, backend, modelgateway.Config{Subscriptions: subs}, fallbacks...)
}

func newCodexGatewayWithConfig(
	t *testing.T, backend *httptest.Server, cfg modelgateway.Config, fallbacks ...*httptest.Server,
) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	model := "name: sol\ntargets:\n  - {provider: codex-subscription, model: gpt-6.1-sol}\n"

	for i, p := range fallbacks {
		_, err := orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
			"name: p%d\nkind: openai_compatible\nbase_url: %s/v1\napi_key_ref: vault:p%d\nmodels: [up]\n", i, p.URL, i))
		require.NoError(t, err)

		model += fmt.Sprintf("  - {provider: p%d, model: up}\n", i)
	}

	svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).WithAllowPrivateProviders(true)

	_, err = svc.ApplyModel(t.Context(), model)
	require.NoError(t, err, "the provider is built in: no one declared it")

	_, key, err := svc.AddKey(t.Context(), "pi", []string{"sol"}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	cfg.CodexBaseURL = backend.URL
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"), cfg)
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}
}

func event(payload string) string { return "event: x\ndata: " + payload + "\n\n" }

var helloEvents = []string{
	event(`{"type":"response.created","response":{"id":"resp_1"}}`),
	event(`{"type":"response.output_text.delta","item_id":"msg_1","delta":"hel"}`),
	event(`{"type":"response.output_text.delta","item_id":"msg_1","delta":"lo"}`),
	event(`{"type":"response.completed","response":{"usage":{"input_tokens":30,"output_tokens":7,"total_tokens":37,` +
		`"input_tokens_details":{"cached_tokens":20},"output_tokens_details":{"reasoning_tokens":4}}}}`),
}

const askSol = `{"model":"sol","temperature":1,"messages":[{"role":"system","content":"Be brief."},` +
	`{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"read"}}]`

// dataLines are the payloads of an event stream's data lines.
func dataLines(body string) []string {
	var out []string

	for line := range strings.SplitSeq(body, "\n") {
		if payload, ok := strings.CutPrefix(line, "data: "); ok {
			out = append(out, payload)
		}
	}

	return out
}

// Scenario: pi streams a chat with the model the gateway serves from the
// owner's Codex subscription. The backend is called as the Codex CLI calls
// it, under the account logged in on the control plane, with the request in
// the shape a gpt-6 model takes; pi gets OpenAI's chunks and the end mark,
// without the usage frame it did not ask for; the tokens are recorded.
func TestAChatIsServedFromTheCodexSubscription(t *testing.T) {
	t.Parallel()

	backend, got := codexBackend(t, stream(helloEvents...))
	g := newCodexGateway(t, backend, &accounts{})

	status, headers, body := g.call(t, g.key, askSol+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "text/event-stream", headers.Get("Content-Type"))

	sentHeaders, sent := got.last(t)
	assert.Equal(t, "Bearer access-0", sentHeaders.Get("Authorization"))
	assert.Equal(t, "chatgpt-account", sentHeaders.Get("Chatgpt-Account-Id"))
	assert.Equal(t, "codex_cli_rs", sentHeaders.Get("Originator"))
	assert.Equal(t, "codex_cli_rs/0.169.1", sentHeaders.Get("User-Agent"), "Codex's latest release (issue #795)")
	assert.Equal(t, "0.169.1", sentHeaders.Get("Version"))
	assert.Equal(t, "true", sentHeaders.Get("X-Openai-Internal-Codex-Responses-Lite"))
	assert.Empty(t, sentHeaders.Get("X-Client-Header"))

	var request map[string]any
	require.NoError(t, json.Unmarshal([]byte(sent), &request))
	assert.Equal(t, "gpt-6.1-sol", request["model"])
	assert.Equal(t, true, request["stream"])
	assert.NotContains(t, request, "temperature")
	assert.Equal(t, sentHeaders.Get("Session_id"), request["prompt_cache_key"])
	assert.Len(t, request["input"], 3, "the tools, the instructions and the user's message")

	lines := dataLines(body)
	require.Len(t, lines, 4, body)
	assert.JSONEq(t, `{"role":"assistant","content":"hel"}`, deltaOf(t, lines[0]))
	assert.JSONEq(t, `{"content":"lo"}`, deltaOf(t, lines[1]))
	assert.Contains(t, lines[2], `"finish_reason":"stop"`)
	assert.Contains(t, lines[2], `"model":"sol"`)
	assert.Equal(t, "[DONE]", lines[3])

	u := g.lastUsage(t)
	assert.Equal(t, "codex-subscription", u.Provider)
	assert.Equal(t, "gpt-6.1-sol", u.UpstreamModel)
	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
	assert.EqualValues(t, 30, u.Tokens.Prompt)
	assert.EqualValues(t, 20, u.Tokens.Cached)
	assert.EqualValues(t, 7, u.Tokens.Completion)
	assert.EqualValues(t, 4, u.Tokens.Reasoning)
	assert.False(t, u.Tokens.Estimated)

	_, _, body = g.call(t, g.key, askSol+`,"stream":true,"stream_options":{"include_usage":true}}`)
	lines = dataLines(body)
	require.Len(t, lines, 5, "a client that asks for the usage gets its frame")
	assert.Contains(t, lines[3], `"usage":{"prompt_tokens":30`)
}

func deltaOf(t *testing.T, chunk string) string {
	t.Helper()

	var parsed struct {
		Choices []struct {
			Delta json.RawMessage `json:"delta"`
		} `json:"choices"`
	}

	require.NoError(t, json.Unmarshal([]byte(chunk), &parsed), chunk)
	require.Len(t, parsed.Choices, 1, chunk)

	return string(parsed.Choices[0].Delta)
}

// Scenario: a client that does not stream. The backend only streams, so the
// gateway reads its whole answer and gives one chat completion.
func TestAClientThatDoesNotStreamGetsOneCompletion(t *testing.T) {
	t.Parallel()

	backend, got := codexBackend(t, stream(helloEvents...))
	g := newCodexGateway(t, backend, &accounts{})

	status, headers, body := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "application/json", headers.Get("Content-Type"))

	var answer struct {
		Object  string `json:"object"`
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}

	require.NoError(t, json.Unmarshal([]byte(body), &answer), body)
	assert.Equal(t, "chat.completion", answer.Object)
	assert.Equal(t, "sol", answer.Model)
	require.Len(t, answer.Choices, 1)
	assert.Equal(t, "hello", answer.Choices[0].Message.Content)
	assert.Equal(t, "stop", answer.Choices[0].FinishReason)
	assert.EqualValues(t, 30, g.lastUsage(t).Tokens.Prompt)

	sentHeaders, _ := got.last(t)
	assert.Equal(t, "text/event-stream", sentHeaders.Get("Accept"))
}

// Scenario: the access token ended between two refreshes. The backend
// answers 401 once; the account's tokens are refreshed and the request is
// sent again under the new one. The client sees only the answer.
func TestARefusedTokenIsRefreshedAndTheRequestSentAgain(t *testing.T) {
	t.Parallel()

	backend, got := codexBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer access-0" {
			plain(http.StatusUnauthorized, `{"error":{"code":"token_expired"}}`)(w, r)

			return
		}

		stream(helloEvents...)(w, r)
	})
	subs := &accounts{}
	g := newCodexGateway(t, backend, subs)

	status, _, body := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 2, got.calls())
	assert.Equal(t, 1, subs.refreshes)

	sentHeaders, _ := got.last(t)
	assert.Equal(t, "Bearer access-1", sentHeaders.Get("Authorization"))
}

// Scenario: the subscription's usage limit is reached. The account cools
// down until the time the backend names and the client gets a 429 with
// Retry-After; while it cools the backend is not called. With a second
// target the model is served from it instead.
func TestAUsageLimitCoolsTheAccountDownAndTheNextTargetServes(t *testing.T) {
	t.Parallel()

	resets := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	limit := plain(http.StatusTooManyRequests, fmt.Sprintf(
		`{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_at":%d}}`,
		resets.Unix()))

	backend, got := codexBackend(t, limit)
	subs := &accounts{}
	g := newCodexGateway(t, backend, subs)

	status, headers, body := g.call(t, g.key, askSol+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "account_unavailable")
	assert.NotEmpty(t, headers.Get("Retry-After"))
	assert.Equal(t, resets, subs.cooledUntil())
	assert.Equal(t, modelgateway.CoolingUsageLimit, subs.lastCode())
	assert.Equal(t, "The usage limit has been reached", subs.lastReason(), "the backend's own words (issue #1305)")

	status, headers, body = g.call(t, g.key, askSol+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "account_unavailable")
	// The backend's own shape for a used-up plan, so the Codex CLI ends its turn (issue #756).
	assert.Contains(t, body, `"type":"rate_limit_error"`)
	assert.Contains(t, body, fmt.Sprintf(`"resets_at":%d`, resets.Unix()))
	assert.NotEmpty(t, headers.Get("Retry-After"))
	assert.Equal(t, 1, got.calls(), "a cooling account is not sent to the backend")

	second, secondGot := provider(t, plain(http.StatusOK, answer))
	withFallback := newCodexGateway(t, backend, &accounts{}, second)

	status, _, body = withFallback.call(t, withFallback.key, askSol+`}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded
	assert.Equal(t, 1, secondGot.calls())
	assert.Equal(t, 2, withFallback.lastUsage(t).Attempts)
}

// Scenario: the backend accepts the request and then fails inside its
// stream. Before any text, the client gets an error status, or the next
// target's answer. After some text, the stream ends with the gateway's
// notice that the answer was cut, and no end mark.
func TestAFailureInsideTheStream(t *testing.T) {
	t.Parallel()

	early, _ := codexBackend(t, stream(
		event(`{"type":"response.created","response":{}}`),
		event(`{"type":"response.failed","response":{"error":{"code":"server_error","message":"The model is overloaded"}}}`)))
	g := newCodexGateway(t, early, &accounts{})

	status, _, body := g.call(t, g.key, askSol+`,"stream":true}`)
	assert.Equal(t, http.StatusTooManyRequests, status, "the only account is overloaded: the gateway's own 429 (#1794)")
	assert.Contains(t, body, "overloaded")
	assert.Equal(t, modelgateway.OutcomeNoAccount, g.lastUsage(t).Outcome)

	second, _ := provider(t, plain(http.StatusOK, answer))
	withFallback := newCodexGateway(t, early, &accounts{}, second)

	status, _, body = withFallback.call(t, withFallback.key, askSol+`,"stream":true}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded

	late, _ := codexBackend(t, stream(helloEvents[1],
		event(`{"type":"error","code":"server_error","message":"lost"}`)))
	cut := newCodexGateway(t, late, &accounts{})

	status, _, body = cut.call(t, cut.key, askSol+`,"stream":true}`)
	assert.Equal(t, http.StatusOK, status)

	lines := dataLines(body)
	require.Len(t, lines, 2, body)
	assert.Contains(t, lines[0], `"content":"hel"`)
	assert.Contains(t, lines[1], "upstream_truncated")
	usage := cut.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeTruncated, usage.Outcome)
	assert.Equal(t, "server_error: lost", usage.Error)

	closed, _ := codexBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, event(`{"type":"response.created","response":{}}`))
	})
	empty := newCodexGateway(t, closed, &accounts{})

	status, _, body = empty.call(t, empty.key, askSol+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "overloaded")
}

// Scenario: no Codex account is logged in. The provider cannot answer, so
// the model's other target does; with none, the client is told no provider
// could be reached, and the backend is never called.
func TestWithNoAccountTheProviderIsSkipped(t *testing.T) {
	t.Parallel()

	backend, got := codexBackend(t, stream(helloEvents...))
	g := newCodexGateway(t, backend, &accounts{none: true})

	status, _, body := g.call(t, g.key, askSol+`}`)
	assert.Equal(t, http.StatusBadGateway, status)
	assert.Contains(t, body, "upstream_unavailable")
	assert.Zero(t, got.calls())

	second, _ := provider(t, plain(http.StatusOK, answer))
	withFallback := newCodexGateway(t, backend, &accounts{none: true}, second)

	status, _, _ = withFallback.call(t, withFallback.key, askSol+`}`)
	assert.Equal(t, http.StatusOK, status)
}

// Scenario: two Codex accounts are logged in and the first is rate limited.
// The same request is served by the second, and the client sees only the
// answer. The first cools down two seconds; limited again it cools four; once
// it has answered, the count starts over. With both limited the client gets
// the last refusal.
func TestTheNextAccountServesWhenOneIsLimited(t *testing.T) {
	t.Parallel()

	limited := map[string]bool{"Bearer access-0": true}

	var mu sync.Mutex

	backend, got := codexBackend(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		refuse := limited[r.Header.Get("Authorization")]
		mu.Unlock()

		if refuse {
			plain(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_exceeded","message":"slow down"}}`)(w, r)

			return
		}

		stream(helloEvents...)(w, r)
	})
	subs := &accounts{ids: []string{"acc_1", "acc_2"}, keepCooling: true}
	g := newCodexGateway(t, backend, subs)

	status, _, body := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 2, got.calls())

	sentHeaders, _ := got.last(t)
	assert.Equal(t, "Bearer acc_2-access-0", sentHeaders.Get("Authorization"))
	assert.Equal(t, []time.Duration{2 * time.Second}, subs.waited("acc_1"))
	assert.Empty(t, subs.waited("acc_2"))
	assert.Equal(t, modelgateway.CoolingRateLimit, subs.lastCode(), "the cooldown names the refusal (issue #1305)")
	assert.Equal(t, "slow down", subs.lastReason())

	status, _, _ = g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second}, subs.waited("acc_1"))

	mu.Lock()
	limited = map[string]bool{}
	mu.Unlock()

	status, _, _ = g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusOK, status)

	mu.Lock()
	limited = map[string]bool{"Bearer access-0": true, "Bearer acc_2-access-0": true}
	mu.Unlock()

	status, _, body = g.call(t, g.key, askSol+`}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Contains(t, body, "slow down")
	assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 2 * time.Second}, subs.waited("acc_1"),
		"an answer in between starts the count over")
	assert.Equal(t, []time.Duration{2 * time.Second}, subs.waited("acc_2"))
}

// Scenario: what each kind of refusal costs an account. A payment or
// permission refusal cools it for the usage wait, an hour, since only the
// owner can end it (issue #1335, row 4), and the next account is tried; a
// server error that is no overload cools it thirty seconds and reaches the
// client, since another account would not help; a request the backend finds
// wrong costs nothing. A cooldown says why by its status when the backend
// gave no code, beside the backend's words (issue #1305).
func TestARefusalCoolsTheAccountByItsKind(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		status int
		// want is what the client gets: the refusal as it is, or, once every account rests on an account-level
		// refusal, the gateway's own 429 (issue #1794).
		want  int
		wait  []time.Duration
		calls int
		code  modelgateway.CoolingCode
	}{
		"forbidden": {http.StatusForbidden, http.StatusTooManyRequests, []time.Duration{time.Hour}, 2,
			modelgateway.CoolingAuth},
		"server error": {http.StatusInternalServerError, http.StatusInternalServerError,
			[]time.Duration{30 * time.Second}, 1, "overloaded"},
		"bad request": {http.StatusBadRequest, http.StatusBadRequest, nil, 1, ""},
		"overloaded 503": {http.StatusServiceUnavailable, http.StatusTooManyRequests,
			[]time.Duration{2 * time.Second}, 2, "overloaded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			backend, got := codexBackend(t, plain(c.status, `{"error":{"message":"no"}}`))
			subs := &accounts{ids: []string{"acc_1", "acc_2"}}
			g := newCodexGateway(t, backend, subs)

			status, _, _ := g.call(t, g.key, askSol+`}`)
			assert.Equal(t, c.want, status)
			assert.Equal(t, c.wait, subs.waited("acc_1"))
			assert.Equal(t, c.calls, got.calls())

			assert.Equal(t, c.code, subs.lastCode())

			if c.wait != nil {
				assert.Equal(t, "no", subs.lastReason())
			}
		})
	}
}

// Scenario: the Codex backend says on every answer what percentage of the
// account's primary and secondary windows is used. The
// gateway passes on what is left under the fuller of the two.
func TestACodexAnswerSaysWhatIsLeftOfTheAccount(t *testing.T) {
	t.Parallel()

	backend, _ := codexBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Codex-Primary-Used-Percent", "20")
		w.Header().Set("X-Codex-Secondary-Used-Percent", "95.5")
		stream(helloEvents...)(w, r)
	})

	acc := &accounts{}
	g := newCodexGateway(t, backend, acc)

	status, _, body := g.call(t, g.key, askSol+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)

	left, said := acc.quotaNoted("acc_1")
	require.True(t, said)
	assert.InDelta(t, 0.045, left, 1e-9, "one minus the fuller window")
}
