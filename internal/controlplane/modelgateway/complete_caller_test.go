package modelgateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// The caller of Complete leaving (issue #1620): its own deadline or its cancel ends the call, not the provider. The
// tests run in a synctest bubble over an in-memory network, so a deadline falls at an exact moment of a fake clock
// and the order of what the provider sends and what the caller does is certain.

// callerEnd is a way the caller of Complete leaves: start gives its context and leave, what the provider calls once
// the caller is to have left; a deadline is left to the clock.
type callerEnd struct {
	name  string
	want  error
	start func(t *testing.T) (context.Context, func())
}

// callerDeadline is the search's own limit that #1607 found the calls ending on.
const callerDeadline = 30 * time.Second

var callerEnds = []callerEnd{
	{"deadline", context.DeadlineExceeded, func(t *testing.T) (context.Context, func()) {
		ctx, cancel := context.WithTimeout(t.Context(), callerDeadline)
		t.Cleanup(cancel)

		return ctx, func() {}
	}},
	{"cancel", context.Canceled, func(t *testing.T) (context.Context, func()) {
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)

		return ctx, cancel
	}},
}

// pipeBackend counts the requests a provider on the in-memory network got, and those whose handler has returned:
// one returns once the gateway has closed the answer, or the provider has ended it.
type pipeBackend struct {
	mu            sync.Mutex
	paths         []string
	ended, called int
}

func (b *pipeBackend) serve(handle func(n int, w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)

		b.mu.Lock()
		b.called++
		n := b.called
		b.paths = append(b.paths, r.URL.Path)
		b.mu.Unlock()

		defer func() {
			b.mu.Lock()
			b.ended++
			b.mu.Unlock()
		}()

		handle(n, w, r)
	}
}

func (b *pipeBackend) counts() (called, ended int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.called, b.ended
}

func (b *pipeBackend) asked(path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()

	n := 0

	for _, p := range b.paths {
		if p == path {
			n++
		}
	}

	return n
}

// openThenWait answers 200 with the start of an answer, calls leave, and holds the rest until the gateway closes the
// connection.
func openThenWait(contentType, start string, leave func()) func(int, http.ResponseWriter, *http.Request) {
	return func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, start)
		w.(http.Flusher).Flush() //nolint:forcetypeassert // httptest's writer flushes

		leave()
		<-r.Context().Done()
	}
}

// waitBeforeHeaders sends nothing: it calls leave and holds the request until the gateway closes the connection.
func waitBeforeHeaders(leave func()) func(int, http.ResponseWriter, *http.Request) {
	return func(_ int, _ http.ResponseWriter, r *http.Request) {
		leave()
		<-r.Context().Done()
	}
}

// completePath is one way Complete reaches a provider (issue #1620, item 3).
type completePath struct {
	name, model string
	// contentType and start are the start of an answer the provider sends before the caller leaves.
	contentType, start string
	// gateway builds a gateway over the backend; its accounts are nil for a provider without them.
	gateway func(t *testing.T, backend *httptest.Server) (chatGateway, *accounts)
}

const (
	sse      = "text/event-stream"
	jsonType = "application/json"
	// partialJSON is a chat completion cut short.
	partialJSON = `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant",`
)

var completePaths = []completePath{
	{"Codex", "sol", sse, helloEvents[0] + helloEvents[1],
		func(t *testing.T, backend *httptest.Server) (chatGateway, *accounts) {
			subs := &accounts{}

			return newCodexGateway(t, backend, subs), subs
		}},
	{"Claude", "sol", sse, strings.Join(claudeHello[:3], ""),
		func(t *testing.T, backend *httptest.Server) (chatGateway, *accounts) {
			subs := &accounts{}

			return newClaudeGateway(t, backend, subs), subs
		}},
	{"Antigravity", "flash", sse, geminiEvents[0],
		func(t *testing.T, backend *httptest.Server) (chatGateway, *accounts) {
			subs := &googleAccount{}
			// The IDE's manifest is not on the in-memory network: an address no client can call fails at once.
			cfg := modelgateway.Config{Subscriptions: subs, AntigravityManifestURL: "nohttp://manifest"}

			return newAntigravityGatewayWithConfig(t, backend, cfg), &subs.accounts
		}},
	{"OpenCode Go chat", "opencode-go/glm-5.3", jsonType, partialJSON, openCodeGateway},
	{"OpenCode Go messages", "opencode-go/minimax-m3", sse, strings.Join(claudeHello[:3], ""), openCodeGateway},
	{"OpenCode Go responses", "opencode-go/gpt-6-luna", sse, helloEvents[0] + helloEvents[1], openCodeGateway},
	{"OpenAI-compatible", "gpt", jsonType, partialJSON,
		func(t *testing.T, backend *httptest.Server) (chatGateway, *accounts) {
			return newChatGateway(t, modelgateway.Config{}, backend), nil
		}},
}

func openCodeGateway(t *testing.T, backend *httptest.Server) (chatGateway, *accounts) {
	t.Helper()

	subs := &accounts{}

	return newGoGateway(t, &goBackend{Server: backend}, subs), subs
}

// keyOf is the key a call of Complete is recorded on: one with no secret, as the meetings' is.
func keyOf(t *testing.T, g chatGateway) string {
	t.Helper()

	id, err := g.svc.MeetingsKey(t.Context())
	require.NoError(t, err)

	return id
}

func askModel(model string) []byte {
	return []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`)
}

// assertNotRested checks that no account rested, whole or for a model.
func assertNotRested(t *testing.T, subs *accounts, ids ...string) {
	t.Helper()

	if subs == nil {
		return
	}

	assert.True(t, subs.cooledUntil().IsZero(), "no account rests")

	for _, id := range ids {
		assert.Empty(t, subs.waited(id), "account %s rests", id)
	}
}

// assertCallerLeft checks the record of a call whose caller left: client_gone, with no provider error, refusal or
// move on it.
func assertCallerLeft(t *testing.T, u modelgateway.Usage, attempts int) {
	t.Helper()

	assert.Equal(t, modelgateway.OutcomeClientGone, u.Outcome)
	assert.Empty(t, u.Error)
	assert.Empty(t, u.Refusal)
	assert.Empty(t, u.CoolingCode)
	assert.Equal(t, attempts, u.Attempts)
}

// Scenario (issue #1620): a caller of Complete, such as a listening search with its 30-second limit, leaves after
// the provider has sent 200 and the start of its answer. On every path Complete takes, the call ends with the
// caller's own context error and is recorded as client_gone, once tried; no account rests, and the provider's answer
// is closed. Before the fix, the Codex call was a 502 upstream_truncated and rested the account for 2 s (#1607).
func TestACallerThatLeavesAfterTheHeadersIsNotTheProvidersFailure(t *testing.T) {
	t.Parallel()

	for _, path := range completePaths {
		for _, end := range callerEnds {
			t.Run(path.name+"/"+end.name, func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					ctx, leave := end.start(t)
					backend := &pipeBackend{}
					upstream, network := pipeProvider(t, backend.serve(openThenWait(path.contentType, path.start, leave)))
					g, subs := path.gateway(t, upstream)
					g.server.DialProviders(t, network.dial)

					started := time.Now()
					_, err := g.server.Complete(ctx, keyOf(t, g), askModel(path.model))
					assert.ErrorIs(t, err, end.want)

					if end.want == context.DeadlineExceeded {
						assert.Equal(t, callerDeadline, time.Since(started), "the caller's own limit ends the call")
					}

					assertCallerLeft(t, g.lastUsage(t), 1)
					assertNotRested(t, subs, "acc_1")

					synctest.Wait()

					called, ended := backend.counts()
					assert.Equal(t, 1, called, "nothing more is tried")
					assert.Equal(t, 1, ended, "the provider's answer is closed")
				})
			})
		}
	}
}

// Scenario (issue #1620): the caller leaves while the provider has not yet sent its headers, with a second account
// and a second target to go to. Nothing more is tried: the call ends with the caller's error, recorded as
// client_gone, and no account rests.
func TestACallerThatLeavesBeforeTheHeadersEndsTheCall(t *testing.T) {
	t.Parallel()

	for _, end := range callerEnds {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, leave := end.start(t)
				backend := &pipeBackend{}
				upstream, network := pipeProvider(t, backend.serve(waitBeforeHeaders(leave)))
				subs := &accounts{ids: []string{"acc_1", "acc_2"}}
				g := newCodexGateway(t, upstream, subs, upstream)
				g.server.DialProviders(t, network.dial)

				_, err := g.server.Complete(ctx, keyOf(t, g), askModel("sol"))
				require.ErrorIs(t, err, end.want)

				assertCallerLeft(t, g.lastUsage(t), 1)
				assertNotRested(t, subs, "acc_1", "acc_2")

				synctest.Wait()
				assert.Equal(t, 1, backend.asked("/responses"), "no other account is tried")
				assert.Zero(t, backend.asked("/v1/chat/completions"), "no other target is tried")
			})
		})
	}
}

// Scenario (issue #1620): an account whose back-off is raised by two overloads in a row keeps its level when a
// caller's deadline ends the next call after the headers: the overload after it rests the account for the next
// level, 8 s. Before the fix, the 200 forgot the level and the deadline rested the account for 2 s.
func TestACallersDeadlineLeavesTheBackOffAsItIs(t *testing.T) {
	t.Parallel()

	for _, path := range completePaths[:2] { // Codex and Claude rest a whole account on an overload.
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				backend := &pipeBackend{}
				upstream, network := pipeProvider(t, backend.serve(func(n int, w http.ResponseWriter, r *http.Request) {
					if n == 3 {
						openThenWait(path.contentType, path.start, func() {})(n, w, r)

						return
					}

					plain(http.StatusServiceUnavailable, `{"error":{"message":"no"}}`)(w, r)
				}))
				g, subs := path.gateway(t, upstream)
				subs.keepCooling = true
				g.server.DialProviders(t, network.dial)

				for range 2 {
					_, err := g.server.Complete(t.Context(), keyOf(t, g), askModel(path.model))
					require.Error(t, err)
				}

				ctx, cancel := context.WithTimeout(t.Context(), callerDeadline)
				defer cancel()

				_, err := g.server.Complete(ctx, keyOf(t, g), askModel(path.model))
				assert.ErrorIs(t, err, context.DeadlineExceeded)

				_, err = g.server.Complete(t.Context(), keyOf(t, g), askModel(path.model))
				require.Error(t, err)

				assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, subs.waited("acc_1"))
			})
		})
	}
}

// Scenario (issue #1620): a real failure of the provider keeps its outcome and its rest when the caller's context is
// still alive, and also when the caller leaves right after the failure was read: each status the issue names, the
// model's capacity, a used-up quota, a stream the provider really cut short, a failure inside the stream and a
// refusal whose status was read before the caller cancelled.
func TestARealFailureKeepsItsOutcomeAndItsRest(t *testing.T) {
	t.Parallel()

	refusal := func(status int, body string) func(context.CancelFunc) func(int, http.ResponseWriter, *http.Request) {
		return func(context.CancelFunc) func(int, http.ResponseWriter, *http.Request) {
			return func(_ int, w http.ResponseWriter, r *http.Request) { plain(status, body)(w, r) }
		}
	}

	failed := event(`{"type":"response.failed","response":{"error":{"code":"server_error","message":"lost"}}}`)

	for _, c := range []struct {
		name   string
		handle func(cancel context.CancelFunc) func(int, http.ResponseWriter, *http.Request)
		status int
		// wait is the account's rest; modelRests says the model of the account rests instead.
		wait       []time.Duration
		modelRests bool
		// outcome is upstream_error unless named: a 429 rests the only account, so no account is left to answer.
		outcome modelgateway.Outcome
	}{
		{"401", refusal(http.StatusUnauthorized, `{"error":{"message":"no"}}`), http.StatusUnauthorized,
			[]time.Duration{time.Hour}, false, ""},
		{"402", refusal(http.StatusPaymentRequired, `{"error":{"message":"no"}}`), http.StatusPaymentRequired,
			[]time.Duration{time.Hour}, false, ""},
		{"403", refusal(http.StatusForbidden, `{"error":{"message":"no"}}`), http.StatusForbidden,
			[]time.Duration{time.Hour}, false, ""},
		{"429", refusal(http.StatusTooManyRequests, `{"error":{"message":"no"}}`), http.StatusTooManyRequests,
			[]time.Duration{2 * time.Second}, false, modelgateway.OutcomeNoAccount},
		{"500", refusal(http.StatusInternalServerError, `{"error":{"message":"no"}}`),
			http.StatusInternalServerError, []time.Duration{30 * time.Second}, false, ""},
		{"503", refusal(http.StatusServiceUnavailable, `{"error":{"message":"no"}}`), http.StatusServiceUnavailable,
			[]time.Duration{2 * time.Second}, false, ""},
		{"capacity", refusal(http.StatusServiceUnavailable, `{"error":{"type":"service_unavailable_error",`+
			`"code":"server_is_overloaded","message":"Our servers are currently overloaded."}}`),
			http.StatusServiceUnavailable, nil, true, ""},
		{"quota used up", refusal(http.StatusTooManyRequests, `{"error":{"type":"usage_limit_reached",`+
			`"message":"The usage limit has been reached","resets_in_seconds":600}}`), http.StatusTooManyRequests,
			[]time.Duration{600 * time.Second}, false, modelgateway.OutcomeNoAccount},
		{"cut short", func(context.CancelFunc) func(int, http.ResponseWriter, *http.Request) {
			return func(_ int, w http.ResponseWriter, r *http.Request) { stream(helloEvents[:2]...)(w, r) }
		}, http.StatusBadGateway, []time.Duration{2 * time.Second}, false, ""},
		{"failure read, then the caller cancels", func(cancel context.CancelFunc) func(int, http.ResponseWriter, *http.Request) {
			return openThenWait(sse, helloEvents[0]+failed, cancel)
		}, http.StatusBadGateway, []time.Duration{2 * time.Second}, false, ""},
		{"refusal read, then the caller cancels", func(cancel context.CancelFunc) func(int, http.ResponseWriter, *http.Request) {
			return func(_ int, w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", jsonType)
				w.Header().Set("Content-Length", "26")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"message":"no"}}`)
				w.(http.Flusher).Flush() //nolint:forcetypeassert // httptest's writer flushes
				cancel()
			}
		}, http.StatusInternalServerError, []time.Duration{30 * time.Second}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), callerDeadline)
				defer cancel()

				backend := &pipeBackend{}
				upstream, network := pipeProvider(t, backend.serve(c.handle(cancel)))
				subs := &accounts{}
				g := newCodexGateway(t, upstream, subs)
				g.server.DialProviders(t, network.dial)

				_, err := g.server.Complete(ctx, keyOf(t, g), askModel("sol"))

				var answered *modelgateway.CompletionError
				require.ErrorAs(t, err, &answered)
				assert.Equal(t, c.status, answered.Status)

				u := g.lastUsage(t)
				outcome := c.outcome
				if outcome == "" {
					outcome = modelgateway.OutcomeUpstreamError
				}
				assert.Equal(t, outcome, u.Outcome)
				assert.Equal(t, c.status, u.Status)
				assert.NotEmpty(t, u.Error)
				assert.Equal(t, c.wait, subs.waited("acc_1"))

				if c.modelRests {
					called, _ := backend.counts()
					_, err := g.server.Complete(t.Context(), keyOf(t, g), askModel("sol"))
					require.Error(t, err)

					again, _ := backend.counts()
					assert.Equal(t, called, again, "the model of the account rests: Codex is not asked")
				}
			})
		})
	}
}

// Scenario (issue #1620): an answer read whole before the caller leaves stays a success, translated or passed on as
// the provider sent it.
func TestAnAnswerReadBeforeTheCallerLeftIsOK(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		handle func(cancel context.CancelFunc) func(int, http.ResponseWriter, *http.Request)
		path   completePath
	}{
		{"Codex", func(cancel context.CancelFunc) func(int, http.ResponseWriter, *http.Request) {
			return openThenWait(sse, strings.Join(helloEvents, ""), cancel)
		}, completePaths[0]},
		{"OpenAI-compatible", func(cancel context.CancelFunc) func(int, http.ResponseWriter, *http.Request) {
			return func(_ int, w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", jsonType)
				w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
				_, _ = io.WriteString(w, answer)
				w.(http.Flusher).Flush() //nolint:forcetypeassert // httptest's writer flushes
				cancel()
			}
		}, completePaths[len(completePaths)-1]},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				backend := &pipeBackend{}
				upstream, network := pipeProvider(t, backend.serve(c.handle(cancel)))
				g, subs := c.path.gateway(t, upstream)
				g.server.DialProviders(t, network.dial)

				body, err := g.server.Complete(ctx, keyOf(t, g), askModel(c.path.model))
				require.NoError(t, err)
				assert.Contains(t, string(body), `"chat.completion"`)
				assert.Equal(t, modelgateway.OutcomeOK, g.lastUsage(t).Outcome)
				assertNotRested(t, subs, "acc_1")
			})
		})
	}
}

// Scenario (issue #1620): the gateway's own wait for the provider's headers is not the caller leaving. The call
// still ends as before: no provider could be reached, a transport error on the record.
func TestTheGatewaysOwnHeaderLimitIsNotTheCallerLeaving(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		backend := &pipeBackend{}
		upstream, network := pipeProvider(t, backend.serve(waitBeforeHeaders(func() {})))
		subs := &accounts{}
		g := newCodexGateway(t, upstream, subs)
		g.server.DialProviders(t, network.dial)
		g.server.ShortenProviderHeaderTimeouts(time.Second, time.Second)

		_, err := g.server.Complete(t.Context(), keyOf(t, g), askModel("sol"))
		require.ErrorContains(t, err, "no provider")
		assert.Equal(t, modelgateway.OutcomeTransportError, g.lastUsage(t).Outcome)
		assertNotRested(t, subs, "acc_1")
	})
}

// Scenario (issue #1620): the HTTP chat route is not changed. A client that leaves after the headers of a Codex
// answer it did not ask to stream is recorded as client_gone, and the account still rests for 2 s, as on main: the
// owner decides apart whether the route changes (reported to the coordinator under #1620).
func TestTheChatRouteStillRestsAnAccountWhenItsClientLeaves(t *testing.T) {
	t.Parallel()

	for _, streamed := range []bool{false, true} {
		t.Run("stream="+strconv.FormatBool(streamed), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				backend := &pipeBackend{}
				// The start sends no text, so a stream has nothing to show the client before it leaves.
				start := event(`{"type":"response.created","response":{"id":"resp_1"}}`)
				upstream, network := pipeProvider(t, backend.serve(openThenWait(sse, start, cancel)))
				subs := &accounts{}
				g := newCodexGateway(t, upstream, subs)
				g.server.DialProviders(t, network.dial)

				body := askSol + `,"stream":` + strconv.FormatBool(streamed) + `}`
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+g.key)
				g.mux.ServeHTTP(httptest.NewRecorder(), req)

				assert.Equal(t, modelgateway.OutcomeClientGone, g.lastUsage(t).Outcome)
				assert.Equal(t, []time.Duration{2 * time.Second}, subs.waited("acc_1"))
			})
		})
	}
}
