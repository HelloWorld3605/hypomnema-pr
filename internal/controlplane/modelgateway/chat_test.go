package modelgateway_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

// seen is what a provider received.
type seen struct {
	mu      sync.Mutex
	headers []http.Header
	bodies  []string
}

func (s *seen) add(r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	s.mu.Lock()
	defer s.mu.Unlock()

	s.headers = append(s.headers, r.Header.Clone())
	s.bodies = append(s.bodies, string(body))
}

func (s *seen) last(t *testing.T) (http.Header, string) {
	t.Helper()

	s.mu.Lock()
	defer s.mu.Unlock()

	require.NotEmpty(t, s.bodies, "the provider was not called")

	return s.headers[len(s.headers)-1], s.bodies[len(s.bodies)-1]
}

func (s *seen) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.bodies)
}

// provider starts an OpenAI-compatible provider that records what it gets
// and answers with handle.
func provider(t *testing.T, handle http.HandlerFunc) (*httptest.Server, *seen) {
	t.Helper()

	got := &seen{}

	srv := httptest.NewServer(providerHandler(got, handle))
	t.Cleanup(srv.Close)

	return srv, got
}

// providerHandler is what provider serves: the chat endpoint, recorded in got and answered with handle.
func providerHandler(got *seen, handle http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusTeapot)

			return
		}

		got.add(r)
		handle(w, r)
	})
}

// stream answers with the given event stream frames, flushing each.
func stream(frames ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		for _, f := range frames {
			_, _ = io.WriteString(w, f)

			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
	}
}

func plain(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

type chatGateway struct {
	db     *sql.DB
	svc    *modelgateway.Service
	server *modelgateway.Server
	mux    *http.ServeMux
	key    string
}

// newChatGateway returns a gateway that serves the model `gpt` from the
// given providers in order, as providers p1, p2, …, each offering `up-N`
// with its key in the vault as `vault:pN`, and a key that may use `gpt` only.
func newChatGateway(t *testing.T, cfg modelgateway.Config, providers ...*httptest.Server) chatGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	model := "name: gpt\ntargets:\n"

	for i, p := range providers {
		n := i + 1

		_, err := orch.Profiles().ApplyProvider(t.Context(), "", fmt.Sprintf(
			"name: p%d\nkind: openai_compatible\nbase_url: %s/v1\napi_key_ref: vault:p%d\nmodels: [up-%d]\n",
			n, p.URL, n, n))
		require.NoError(t, err)

		model += fmt.Sprintf("  - {provider: p%d, model: up-%d}\n", n, n)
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
	require.NoError(t, err)

	_, key, err := svc.AddKey(t.Context(), "pi", []string{"gpt"}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"), cfg)
	server.Register(mux)

	return chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}
}

// call sends a chat request with the gateway's key and returns the status,
// the headers and the body.
func (g chatGateway) call(t *testing.T, key, body string) (int, http.Header, string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("X-Client-Header", "must not reach the provider")

	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)

	return rec.Code, rec.Header(), rec.Body.String()
}

// lastUsage returns the record of the latest request.
func (g chatGateway) lastUsage(t *testing.T) modelgateway.Usage {
	t.Helper()

	rows, err := g.svc.ListUsage(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	return rows[0]
}

const answer = `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":` +
	`{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,` +
	`"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":4},` +
	`"completion_tokens_details":{"reasoning_tokens":2}},"provider_field":{"kept":true}}`

// Scenario: pi asks for a model by its public name. The provider gets the
// request as pi sent it, fields the gateway does not know and a number too
// large for a float included, under the provider's name for the model and
// the provider's key; pi gets the provider's answer as it was; the tokens the
// provider reported are recorded.
func TestAChatRequestIsForwardedAsItCame(t *testing.T) {
	t.Parallel()

	upstream, got := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	status, headers, body := g.call(t, g.key, `{"model":"gpt","messages":[{"role":"user","content":"hi",`+
		`"a_field_inside":1}],"seed":9007199254740993,"reasoning_effort":"high","a_new_parameter":{"b":[1,2]}}`)

	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "application/json", headers.Get("Content-Type"))
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded

	sentHeaders, sent := got.last(t)
	assert.JSONEq(t, `{"model":"up-1","messages":[{"role":"user","content":"hi","a_field_inside":1}],`+
		`"seed":9007199254740993,"reasoning_effort":"high","a_new_parameter":{"b":[1,2]}}`, sent)
	assert.Contains(t, sent, "9007199254740993", "a large integer must not pass through a float")
	assert.Equal(t, "Bearer sk-of-vault:p1", sentHeaders.Get("Authorization"))
	assert.Empty(t, sentHeaders.Get("X-Client-Header"))

	u := g.lastUsage(t)
	assert.Equal(t, "pi", u.KeyName)
	assert.Equal(t, "gpt", u.Model)
	assert.Equal(t, "p1", u.Provider)
	assert.Equal(t, "up-1", u.UpstreamModel)
	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
	assert.Equal(t, http.StatusOK, u.Status)
	assert.Equal(t, 1, u.Attempts)
	assert.False(t, u.Stream)
	assert.Equal(t, modelgateway.Tokens{Prompt: 12, Completion: 5, Cached: 4, Reasoning: 2}, u.Tokens)

	// The Gateway keys page shows when a key was last used (issue #199, step 6).
	keys, err := g.svc.ListKeys(t.Context())
	require.NoError(t, err)
	require.Len(t, keys, 1)
	require.NotNil(t, keys[0].LastUsedAt)
	assert.Equal(t, u.CreatedAt, *keys[0].LastUsedAt)
}

const (
	chunkRole   = `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant"}}]}`
	chunkText   = `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hi"}}],"x":1}`
	chunkFinish = `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	chunkUsage  = `{"id":"c1","object":"chat.completion.chunk","choices":[],` +
		`"usage":{"prompt_tokens":30,"completion_tokens":7}}`
	frameDone    = "data: [DONE]\n\n"
	frameComment = ": keep-alive\n\n"
)

func frame(payload string) string { return "data: " + payload + "\n\n" }

// Scenario: pi streams and did not ask for usage. The gateway asks the
// provider for it, records it, and keeps the usage-only frame from pi; every
// other frame reaches pi as the provider sent it, and comments do not.
func TestAStreamIsAskedForItsUsageWhichTheClientDoesNotSee(t *testing.T) {
	t.Parallel()

	upstream, got := provider(t, stream(
		frameComment, frame(chunkRole), frame(chunkText), frame(chunkFinish), frame(chunkUsage), frameDone))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	status, headers, body := g.call(t, g.key, `{"model":"gpt","stream":true,"messages":[]}`)

	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "text/event-stream", headers.Get("Content-Type"))
	assert.Equal(t, frame(chunkRole)+frame(chunkText)+frame(chunkFinish)+frameDone, body)

	_, sent := got.last(t)
	assert.JSONEq(t, `{"model":"up-1","stream":true,"messages":[],"stream_options":{"include_usage":true}}`, sent)

	u := g.lastUsage(t)
	assert.True(t, u.Stream)
	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
	assert.Equal(t, modelgateway.Tokens{Prompt: 30, Completion: 7}, u.Tokens)
}

// Scenario: a client streams and asked for usage, with another stream option
// beside it. It gets the usage frame, and its other option reaches the
// provider.
func TestAClientThatAskedForUsageGetsTheUsageFrame(t *testing.T) {
	t.Parallel()

	upstream, got := provider(t, stream(frame(chunkText), frame(chunkFinish), frame(chunkUsage), frameDone))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	_, _, body := g.call(t, g.key,
		`{"model":"gpt","stream":true,"stream_options":{"include_usage":true,"include_obfuscation":false}}`)

	assert.Equal(t, frame(chunkText)+frame(chunkFinish)+frame(chunkUsage)+frameDone, body)

	_, sent := got.last(t)
	assert.JSONEq(t, `{"model":"up-1","stream":true,`+
		`"stream_options":{"include_usage":true,"include_obfuscation":false}}`, sent)
}

// Scenario: the first provider is overloaded, then unreachable. Each time
// the next target answers instead, under its own name for the model and its
// own key, and the client sees only that answer.
func TestTheNextTargetAnswersWhenTheFirstCannot(t *testing.T) {
	t.Parallel()

	overloaded, firstGot := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`))
	healthy, secondGot := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, overloaded, healthy)

	status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded
	assert.Equal(t, 1, firstGot.calls())

	sentHeaders, sent := secondGot.last(t)
	assert.JSONEq(t, `{"model":"up-2","messages":[]}`, sent)
	assert.Equal(t, "Bearer sk-of-vault:p2", sentHeaders.Get("Authorization"))

	u := g.lastUsage(t)
	assert.Equal(t, 2, u.Attempts)
	assert.Equal(t, "p2", u.Provider)
	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)

	overloaded.Close()

	status, _, body = g.call(t, g.key, `{"model":"gpt","messages":[]}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded
	assert.Equal(t, 2, g.lastUsage(t).Attempts)
}

func TestBotFallbacksSkipRestingAccountsAndKeepTheirOrder(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	primary, primaryCalls := provider(t, plain(http.StatusForbidden, `{"error":{"message":"refused"}}`))
	backup, backupCalls := provider(t, plain(http.StatusOK, answer))
	remaining, remainingCalls := provider(t, plain(http.StatusOK, answer))
	resting, restingCalls := codexBackend(t, plain(http.StatusOK, answer))
	accounts := &accounts{cooled: map[string]time.Time{"acc_1": time.Now().Add(time.Hour)}}
	g := newChatGateway(t, modelgateway.Config{
		Subscriptions: accounts,
		CodexBaseURL:  resting.URL,
		ChatFallbacks: func(_ context.Context, chat, model string) ([]string, error) {
			assert.Equal(t, "chat_inherited", chat)
			assert.Contains(t, []string{"primary", "gpt"}, model)
			return []string{"resting", "backup", "remaining"}, nil
		},
	}, primary, backup, remaining)

	for _, source := range []string{
		"name: primary\ntargets: [{provider: p1, model: up-1}]\n",
		"name: resting\ntargets: [{provider: codex-subscription, model: gpt-6.1-sol}]\n",
		"name: backup\ntargets: [{provider: p2, model: up-2}]\n",
		"name: remaining\ntargets: [{provider: p3, model: up-3}]\n",
	} {
		_, err := g.svc.ApplyModel(ctx, source)
		require.NoError(t, err)
	}

	g.chat(t, "chat_inherited", "")
	_, key, err := g.svc.AddChatKey(ctx, "chat_inherited", "", "primary")
	require.NoError(t, err)
	status, _, _ := g.call(t, key, `{"model":"backup","messages":[]}`)
	assert.Equal(t, http.StatusForbidden, status, "the fallback cannot be requested directly with this key")
	status, _, body := g.call(t, key, `{"model":"primary","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, answer, body)
	assert.Equal(t, 1, primaryCalls.calls())
	assert.Equal(t, 1, backupCalls.calls())
	assert.Zero(t, restingCalls.calls())
	assert.Zero(t, remainingCalls.calls())
	usage := g.lastUsage(t)
	assert.Equal(t, "backup", usage.Model)
	assert.Equal(t, 3, usage.Attempts)

	// A refused key moves on to the model's next target (issue #1335, row 1); a key of no chat has no Bot to fall
	// back to.
	status, _, body = g.call(t, g.key, `{"model":"gpt","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "gpt", g.lastUsage(t).Model, "a non-chat key does not use the Bot's fallbacks")
	assert.Equal(t, 2, backupCalls.calls(), "p2 is gpt's own next target")
	assert.Zero(t, remainingCalls.calls())

	_, key, err = g.svc.AddChatKey(ctx, "chat_inherited", "", "gpt")
	require.NoError(t, err)
	status, _, body = g.call(t, key, `{"model":"gpt","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "gpt", g.lastUsage(t).Model, "a healthy target of the primary is tried before the Bot's fallbacks")
}

func TestBotFallbacksWaitForEveryRefusedAccount(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	backend, refused := codexBackend(t, plain(http.StatusUnauthorized, `{"error":{"code":"token_expired"}}`))
	backup, used := provider(t, plain(http.StatusOK, answer))
	accounts := &accounts{ids: []string{"acc_1", "acc_2"}, refreshErr: errors.New("refresh refused")}
	g := newChatGateway(t, modelgateway.Config{
		Subscriptions: accounts,
		CodexBaseURL:  backend.URL,
		ChatFallbacks: func(context.Context, string, string) ([]string, error) {
			assert.Equal(t, 2, refused.calls())
			return []string{"gpt"}, nil
		},
	}, backup)
	_, err := g.svc.ApplyModel(ctx, "name: primary\ntargets: [{provider: codex-subscription, model: gpt-6.1-sol}]\n")
	require.NoError(t, err)
	g.chat(t, "chat_inherited", "")
	_, key, err := g.svc.AddChatKey(ctx, "chat_inherited", "", "primary")
	require.NoError(t, err)
	status, _, body := g.call(t, key, `{"model":"primary","messages":[{"role":"user","content":"Hi"}]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, used.calls())
}

// Scenario: the provider refuses the request, or the last target is
// limiting. The client gets the provider's own status and body, with its
// Retry-After, and the record says the provider answered with an error. A
// refusal is not tried on the next target: another provider would refuse the
// same request.
func TestAProvidersErrorReachesTheClientAsItIs(t *testing.T) {
	t.Parallel()

	refusal := `{"error":{"message":"messages is too long","type":"invalid_request_error"}}`
	refusing, _ := provider(t, plain(http.StatusBadRequest, refusal))
	never, neverGot := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, refusing, never)

	status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, refusal, body)
	assert.Zero(t, neverGot.calls())

	u := g.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeUpstreamError, u.Outcome)
	assert.Equal(t, http.StatusBadRequest, u.Status)
	assert.Equal(t, modelgateway.Tokens{}, u.Tokens)

	limiting, _ := provider(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "17")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down"}}`)
	})
	only := newChatGateway(t, modelgateway.Config{}, limiting)

	status, headers, body := only.call(t, only.key, `{"model":"gpt","messages":[]}`)
	assert.Equal(t, http.StatusTooManyRequests, status)
	assert.Equal(t, "17", headers.Get("Retry-After"))
	assert.JSONEq(t, `{"error":{"message":"slow down"}}`, body)
}

// Scenario: a chat full of phone screenshots (issue #675). A request of 20 MiB, twice the gateway's old limit, is
// forwarded; one over 32 MiB, the limit pi's catalog and Hermes state for Anthropic, is refused with a 413 the
// provider never sees, which pi takes as a context overflow.
func TestARequestFullOfImagesIsForwardedUpTo32MiB(t *testing.T) {
	t.Parallel()

	upstream, got := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	withImage := func(size int) string {
		return `{"model":"gpt","messages":[{"role":"user","content":[{"type":"image_url","image_url":` +
			`{"url":"data:image/jpeg;base64,` + strings.Repeat("A", size) + `"}}]}]}`
	}

	status, _, body := g.call(t, g.key, withImage(20<<20))
	assert.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, got.calls())

	status, _, body = g.call(t, g.key, withImage(32<<20))
	assert.Equal(t, http.StatusRequestEntityTooLarge, status)
	assert.JSONEq(t, `{"error":{"message":"the request is over 33554432 bytes","type":"invalid_request_error",`+
		`"code":"request_too_large"}}`, body)
	assert.Equal(t, 1, got.calls(), "a refused request does not reach the provider")
}

// Scenario: no provider can be reached. The client gets a 502 in OpenAI's
// error shape, which a client retries, and the record says so.
func TestNoProviderReachableIsABadGateway(t *testing.T) {
	t.Parallel()

	gone, _ := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, gone)
	gone.Close()

	status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
	assert.Equal(t, http.StatusBadGateway, status)
	assert.JSONEq(t, `{"error":{"message":"no provider of model \"gpt\" could be reached",`+
		`"type":"server_error","code":"upstream_unavailable"}}`, body)

	u := g.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeTransportError, u.Outcome)
	assert.Zero(t, u.Status)
}

// Scenario: a request the gateway itself refuses. Each gets OpenAI's error
// shape with its status, the provider is not called, and nothing is recorded.
func TestTheGatewayRefusesWhatItCannotServe(t *testing.T) {
	t.Parallel()

	upstream, got := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	_, other, err := g.svc.AddKey(t.Context(), "laptop", []string{"another-model"}, nil)
	require.NoError(t, err)

	cases := map[string]struct {
		key, body string
		status    int
		code      string
	}{
		"no key":                      {"", `{"model":"gpt"}`, http.StatusUnauthorized, "missing_api_key"},
		"an unknown key":              {"sk-wrong", `{"model":"gpt"}`, http.StatusUnauthorized, "invalid_api_key"},
		"a model the key may not use": {other, `{"model":"gpt"}`, http.StatusForbidden, "model_not_allowed"},
		"a model nobody declared": {
			other, `{"model":"another-model"}`, http.StatusBadRequest, "model_not_found",
		},
		"a body that is not JSON":  {g.key, `model=gpt`, http.StatusBadRequest, "invalid_request"},
		"a body without its model": {g.key, `{"messages":[]}`, http.StatusBadRequest, "invalid_request"},
		"a stream that is not a boolean": {
			g.key, `{"model":"gpt","stream":"yes"}`, http.StatusBadRequest, "invalid_request",
		},
	}

	for name, c := range cases {
		status, _, body := g.call(t, c.key, c.body)
		assert.Equal(t, c.status, status, name)

		var parsed struct {
			Error struct {
				Message, Type, Code string
			}
		}

		require.NoError(t, json.Unmarshal([]byte(body), &parsed), name)
		assert.Equal(t, c.code, parsed.Error.Code, name)
		assert.NotEmpty(t, parsed.Error.Message, name)
	}

	assert.Zero(t, got.calls())

	rows, err := g.svc.ListUsage(t.Context(), 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// Scenario: a provider that reports no usage. The record holds rough counts
// from the sizes sent and received and says they are estimates, for a plain
// answer and for a stream.
func TestUsageIsEstimatedWhenTheProviderReportsNone(t *testing.T) {
	t.Parallel()

	silent, _ := provider(t, plain(http.StatusOK, `{"choices":[{"message":{"content":"hello there"}}]}`))
	g := newChatGateway(t, modelgateway.Config{}, silent)

	request := `{"model":"gpt","messages":[{"role":"user","content":"a question of some length"}]}`

	_, _, body := g.call(t, g.key, request)

	u := g.lastUsage(t)
	assert.True(t, u.Tokens.Estimated)
	assert.Equal(t, int64(len(request)/4), u.Tokens.Prompt)
	assert.Equal(t, int64(len(body)/4), u.Tokens.Completion)

	silentStream, _ := provider(t, stream(frame(chunkText), frame(chunkFinish), frameDone))
	s := newChatGateway(t, modelgateway.Config{}, silentStream)

	s.call(t, s.key, `{"model":"gpt","stream":true}`)

	u = s.lastUsage(t)
	assert.True(t, u.Tokens.Estimated)
	assert.Positive(t, u.Tokens.Prompt)
	assert.Equal(t, int64((len(chunkText)+len(chunkFinish))/4), u.Tokens.Completion)
}

// Scenario (PR #2136 review): an OpenAI-compatible provider that is not agy ends its stream with a usage of zeros,
// as LocalAI v4.2.6 does for a request with tools (mudler/LocalAI#9927). The zeros are not a count: the record is
// estimated from the bytes, as before issue #2106, and a priced alias gets a cost, through chat completions and
// through Messages translated to chat. Only agy's reported zeros are kept (TestAgyTurnReportingAZeroCountIsNotEstimated).
func TestAnAllZeroUsageFromAProviderThatIsNotAgyIsEstimated(t *testing.T) {
	t.Parallel()

	zeros := `{"id":"c1","object":"chat.completion.chunk","choices":[],` +
		`"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`
	p, _ := provider(t, stream(frame(chunkText), frame(chunkFinish), frame(zeros), frameDone))
	g := newChatGateway(t, modelgateway.Config{}, p)

	// gpt-4o is in the price book, so the alias's request is priced.
	_, err := g.svc.ApplyModel(t.Context(), "name: gpt-4o\ntargets:\n  - {provider: p1, model: up-1}\n")
	require.NoError(t, err)

	_, key, err := g.svc.AddKey(t.Context(), "priced", []string{"gpt-4o"}, nil)
	require.NoError(t, err)

	for _, ask := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/messages", `{"model":"gpt-4o","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, ask.path, strings.NewReader(ask.body))
		req.Header.Set("Authorization", "Bearer "+key)

		rec := httptest.NewRecorder()
		g.mux.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		u := g.lastUsage(t)
		assert.True(t, u.Tokens.Estimated, ask.path)
		assert.Equal(t, int64(len(ask.body)/4), u.Tokens.Prompt, ask.path)
		assert.Positive(t, u.Tokens.Completion, ask.path)

		if assert.NotNil(t, u.CostMicros, ask.path) {
			assert.Positive(t, *u.CostMicros, ask.path)
		}
	}
}

// Scenario: the provider's stream stops without a finish reason or an end
// mark (it crashed), or goes silent. The client is told the answer ended
// early instead of taking half an answer for a whole one, and the record says
// truncated.
func TestAStreamThatEndsEarlyIsReportedAsTruncated(t *testing.T) {
	t.Parallel()

	crashed, _ := provider(t, stream(frame(chunkRole), frame(chunkText)))
	g := newChatGateway(t, modelgateway.Config{}, crashed)

	status, _, body := g.call(t, g.key, `{"model":"gpt","stream":true}`)
	assert.Equal(t, http.StatusOK, status)
	assert.True(t, strings.HasPrefix(body, frame(chunkRole)+frame(chunkText)), body)
	assert.Contains(t, body, `"code":"upstream_truncated"`)
	assert.NotContains(t, body, "[DONE]")
	usage := g.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeTruncated, usage.Outcome)
	assert.Equal(t, "upstream closed before a finish reason or [DONE]", usage.Error)

	// After one frame the provider says nothing more, until the gateway
	// gives up on it and closes the connection.
	silent, _ := provider(t, func(w http.ResponseWriter, r *http.Request) {
		stream(frame(chunkText))(w, r)
		<-r.Context().Done()
	})
	quick := newChatGateway(t, modelgateway.Config{StreamIdleTimeout: 150 * time.Millisecond}, silent)

	started := time.Now()
	_, _, body = quick.call(t, quick.key, `{"model":"gpt","stream":true}`)

	assert.Less(t, time.Since(started), 5*time.Second, "a silent provider must not hold the client")
	assert.Contains(t, body, `"code":"upstream_truncated"`)
	usage = quick.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeTruncated, usage.Outcome)
	assert.Equal(t, "no event for 150ms", usage.Error)
}

func TestChatRecordsAnErrorInTheStream(t *testing.T) {
	t.Parallel()

	const failure = `{"error":{"code":503,"message":"overloaded"}}`
	upstream, _ := provider(t, stream(frame(chunkText), frame(failure)))
	g := newChatGateway(t, modelgateway.Config{}, upstream)
	status, _, body := g.call(t, g.key, `{"model":"gpt","stream":true}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, failure)
	usage := g.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeTruncated, usage.Outcome)
	assert.Equal(t, "503: overloaded", usage.Error)
}

// Scenario: a provider closes right after its finish reason, without the end
// mark. The answer is whole, so the client gets the end mark from the gateway.
func TestAStreamThatFinishedWithoutItsEndMarkIsWhole(t *testing.T) {
	t.Parallel()

	upstream, _ := provider(t, stream(frame(chunkText), frame(chunkFinish)))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	_, _, body := g.call(t, g.key, `{"model":"gpt","stream":true}`)
	assert.Equal(t, frame(chunkText)+frame(chunkFinish)+frameDone, body)
	assert.Equal(t, modelgateway.OutcomeOK, g.lastUsage(t).Outcome)
}

// Scenario: a stream was asked for and the provider answers with plain JSON
// (some compatible providers do for short answers or errors with status 200).
// The client gets that JSON, not an event stream wrapped around it.
func TestAPlainAnswerToAStreamRequestIsPassedAsPlain(t *testing.T) {
	t.Parallel()

	upstream, _ := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	_, headers, body := g.call(t, g.key, `{"model":"gpt","stream":true}`)
	assert.Equal(t, "application/json", headers.Get("Content-Type"))
	assert.Equal(t, answer, body) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded
	assert.Equal(t, modelgateway.Tokens{Prompt: 12, Completion: 5, Cached: 4, Reasoning: 2}, g.lastUsage(t).Tokens)
}

// Scenario: the control plane's server ends every response after its write
// timeout (30 s on zm). A model that answers for longer than that streams
// through the gateway to the end: the gateway lifts the deadline for its
// answers, as the client API does for its streams.
func TestAnAnswerLongerThanTheServersWriteTimeoutArrivesWhole(t *testing.T) {
	t.Parallel()

	p, _ := provider(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		for _, f := range []string{frame(chunkRole), frame(chunkText), frame(chunkFinish), frameDone} {
			_, _ = io.WriteString(w, f)

			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}

			time.Sleep(150 * time.Millisecond)
		}
	})
	g := newChatGateway(t, modelgateway.Config{}, p)

	srv := httptest.NewUnstartedServer(g.mux)
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+g.key)

	res, err := srv.Client().Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = res.Body.Close() })

	body, err := io.ReadAll(res.Body)
	require.NoError(t, err, "the answer was cut: %s", body)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(body), `"finish_reason":"stop"`)
	assert.Contains(t, string(body), "[DONE]")
}

// Scenario: an offline benchmark key calling /v1/chat/completions suppresses upstream error text in gateway_usage
// (keeping only status and outcome), while regular keys continue to record upstream error messages (issue #2008).
func TestBenchmarkKeyOmitsChatErrorText(t *testing.T) {
	t.Parallel()

	const marker = "BENCH-CHAT-ERROR-MARKER-44221"

	p, _ := provider(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"echoed prompt: `+marker+`"}}`)
	})
	g := newChatGateway(t, modelgateway.Config{}, p)

	_, _, err := g.svc.AddBenchmarkKey(t.Context(), "bad-wildcard", []string{modelgateway.AllModels}, nil)
	require.ErrorIs(t, err, modelgateway.ErrInvalid)

	benchKey, benchSecret, err := g.svc.AddBenchmarkKey(t.Context(), "router-bench-chat", []string{"gpt"}, nil)
	require.NoError(t, err)
	assert.True(t, benchKey.OmitErrorText)
	assert.False(t, benchKey.OwnerMade())

	status, _, _ := g.call(t, benchSecret, `{"model":"gpt","messages":[{"role":"user","content":"`+marker+`"}]}`)
	assert.Equal(t, http.StatusBadRequest, status)

	var benchStatus int
	var benchOutcome, benchErr, benchMovedOn string
	err = g.db.QueryRowContext(t.Context(),
		`SELECT status, outcome, error, moved_on_reason FROM gateway_usage WHERE key_id = ? LIMIT 1`, benchKey.ID).
		Scan(&benchStatus, &benchOutcome, &benchErr, &benchMovedOn)
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, benchStatus)
	assert.Equal(t, string(modelgateway.OutcomeUpstreamError), benchOutcome)
	assert.Empty(t, benchErr)
	assert.Empty(t, benchMovedOn)

	// Control: normal owner key still records upstream error text.
	status, _, _ = g.call(t, g.key, `{"model":"gpt","messages":[{"role":"user","content":"`+marker+`"}]}`)
	assert.Equal(t, http.StatusBadRequest, status)

	var ownerErr string
	err = g.db.QueryRowContext(t.Context(),
		`SELECT error FROM gateway_usage WHERE key_id != ? LIMIT 1`, benchKey.ID).Scan(&ownerErr)
	require.NoError(t, err)
	assert.Contains(t, ownerErr, marker)
}
