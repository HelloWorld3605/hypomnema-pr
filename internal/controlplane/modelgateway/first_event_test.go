package modelgateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Issues #1550 (part 2) and #1916: any streamed attempt that another target or fallback follows waits one minute for
// its first event, then moves on; the last attempt is never cut, and nothing changes model once an event reached the
// client. Each test runs in a synctest bubble, whose clock moves only when every goroutine waits, so the minute takes
// no time.

const (
	askPrimaryStream = `{"model":"primary","stream":true,"messages":[]}`
	firstEventLimit  = time.Minute
)

// whole is a stream with an answer and its end.
var whole = []string{frame(chunkRole), frame(chunkText), frame(chunkFinish), frameDone}

// byProvider answers each provider of a shared pipe server with its own handler, told apart by the key the gateway
// sends: p1's is vault:p1.
func byProvider(handlers map[string]http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for name, handle := range handlers {
			if strings.HasSuffix(r.Header.Get("Authorization"), "vault:"+name) {
				handle(w, r)

				return
			}
		}

		http.Error(w, "no provider", http.StatusTeapot)
	}
}

// silentAfter sends the headers and the given frames, then nothing until the gateway cancels the request, which it
// reports by closing canceled, or the test ends.
func silentAfter(t *testing.T, canceled chan<- struct{}, frames ...string) http.HandlerFunc {
	t.Helper()

	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })

	return func(w http.ResponseWriter, r *http.Request) {
		stream(frames...)(w, r)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}

		select {
		case <-r.Context().Done():
			close(canceled)
		case <-ended:
		}
	}
}

// answersAfter streams a whole answer once wait has passed.
func answersAfter(wait time.Duration, called *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}

		select {
		case <-time.After(wait):
		case <-r.Context().Done():
			return
		}

		stream(whole...)(w, r)
	}
}

// pipeBotGateway is botTransportGateway on an in-memory network: every model's target is a provider of upstream.
func pipeBotGateway(
	t *testing.T, handle http.HandlerFunc, primary string, backups ...string,
) (chatGateway, string) {
	t.Helper()

	upstream, network := pipeProvider(t, handle)
	providers := []*httptest.Server{upstream, upstream, upstream}
	g, key := botTransportGateway(t, primary, backups, providers...)
	g.server.DialProviders(t, network.dial)

	return g, key
}

func TestBotStreamSilentBeforeItsFirstEventMovesToTheFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		canceled := make(chan struct{})
		var backupCalls atomic.Int32
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			// Headers and a keep-alive comment are not an event.
			"p1": silentAfter(t, canceled, frameComment),
			"p2": answersAfter(0, &backupCalls),
		}), primaryTarget, backupTarget)

		start := time.Now()
		status, _, body := g.call(t, key, askPrimaryStream)
		assert.Equal(t, firstEventLimit, time.Since(start), "the fallback is asked at the deadline")
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, strings.Join(whole, ""), body, "the client sees only the fallback's stream")
		assert.EqualValues(t, 1, backupCalls.Load())

		synctest.Wait()
		select {
		case <-canceled:
		default:
			t.Fatal("the first attempt was not canceled upstream")
		}

		usage := g.lastUsage(t)
		assert.Equal(t, "backup", usage.Model)
		assert.Equal(t, "p2", usage.Provider)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Equal(t, 2, usage.Attempts)
		assert.Empty(t, usage.CoolingCode, "a missed deadline rests nothing and names no rest, as a timeout")
	})
}

func TestBotMissedFirstEventIsTheRecordedOutcomeWhenNothingElseAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		canceled := make(chan struct{})
		// backup's only target is a subscription with no account: it is skipped, and cannot replace the miss.
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{"p1": silentAfter(t, canceled)}),
			primaryTarget, "name: backup\ntargets: [{provider: codex-subscription, model: gpt-6.1-sol}]\n")

		status, _, body := g.call(t, key, askPrimaryStream)
		assert.Equal(t, http.StatusBadGateway, status, body)
		assert.Contains(t, body, "no first event for 1m")

		usage := g.lastUsage(t)
		assert.Equal(t, "primary", usage.Model)
		assert.Equal(t, "p1", usage.Provider)
		assert.Equal(t, modelgateway.OutcomeTransportError, usage.Outcome)
		assert.Equal(t, `provider of model "primary": no first event for 1m`, usage.Error)
		assert.Equal(t, 2, usage.Attempts)
	})
}

func TestBotLastAttemptIsNeverCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		canceled := make(chan struct{})
		var backupCalls atomic.Int32
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": silentAfter(t, canceled),
			"p2": answersAfter(4*time.Minute, &backupCalls),
		}), primaryTarget, backupTarget)

		start := time.Now()
		status, _, body := g.call(t, key, askPrimaryStream)
		assert.Equal(t, firstEventLimit+4*time.Minute, time.Since(start))
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, frame(chunkText))
		assert.Contains(t, body, frameDone)

		usage := g.lastUsage(t)
		assert.Equal(t, "backup", usage.Model)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Equal(t, 2, usage.Attempts)
	})
}

func TestBotWithoutFallbackIsNeverCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": answersAfter(4*time.Minute, &calls),
		}), primaryTarget)

		status, _, body := g.call(t, key, askPrimaryStream)
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, strings.Join(whole, ""), body)
		assert.EqualValues(t, 1, calls.Load())
		assert.Equal(t, modelgateway.OutcomeOK, g.lastUsage(t).Outcome)
	})
}

// The stream's idle limit is not reached here: in a bubble, net/http's drain of a body closed mid-read waits on a
// mutex, which never lets the clock move; TestBotDoesNotChangeModelAfterFirstStreamText covers a stream cut after text.
func TestBotStreamThatSentTextThenGoesSilentNeverChangesModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var backupCalls atomic.Int32
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": func(w http.ResponseWriter, r *http.Request) {
				stream(frame(chunkText))(w, r)

				select {
				case <-time.After(4 * time.Minute):
				case <-r.Context().Done():
					return
				}

				stream(frame(chunkFinish), frameDone)(w, r)
			},
			"p2": answersAfter(0, &backupCalls),
		}), primaryTarget, backupTarget)

		start := time.Now()
		status, _, body := g.call(t, key, askPrimaryStream)
		assert.Equal(t, 4*time.Minute, time.Since(start), "silence after the first event is not cut")
		assert.Equal(t, http.StatusOK, status)
		assert.Equal(t, frame(chunkText)+frame(chunkFinish)+frameDone, body)
		assert.Zero(t, backupCalls.Load())

		usage := g.lastUsage(t)
		assert.Equal(t, "primary", usage.Model)
		assert.Equal(t, 1, usage.Attempts)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
	})
}

func TestBotClientCancelBeforeTheFirstEventStopsWithoutFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		canceled := make(chan struct{})
		var backupCalls atomic.Int32
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": silentAfter(t, canceled),
			"p2": answersAfter(0, &backupCalls),
		}), primaryTarget, backupTarget)

		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(30*time.Second, cancel)

		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions",
			strings.NewReader(askPrimaryStream))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		g.mux.ServeHTTP(rec, req)

		synctest.Wait()
		select {
		case <-canceled:
		default:
			t.Fatal("the attempt was not canceled upstream")
		}

		assert.Empty(t, rec.Body.String())
		assert.Zero(t, backupCalls.Load())

		usage := g.lastUsage(t)
		assert.Equal(t, modelgateway.OutcomeClientGone, usage.Outcome)
		assert.Equal(t, 1, usage.Attempts)
	})
}

func TestWorkerKeyHasNoFirstEventDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var primaryCalls, backupCalls atomic.Int32
		g, _ := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": answersAfter(4*time.Minute, &primaryCalls),
			"p2": answersAfter(0, &backupCalls),
		}), primaryTarget, backupTarget)

		_, workerKey, err := g.svc.AddKey(t.Context(), "worker", []string{"primary"}, nil)
		require.NoError(t, err)

		status, _, body := g.call(t, workerKey, askPrimaryStream)
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, strings.Join(whole, ""), body)
		assert.EqualValues(t, 1, primaryCalls.Load())
		assert.Zero(t, backupCalls.Load())

		usage := g.lastUsage(t)
		assert.Equal(t, "primary", usage.Model)
		assert.Equal(t, 1, usage.Attempts)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
	})
}

// A whole answer has no first event before its end, so it has no first event deadline, as Bifrost gives one only to
// a stream (core/bifrost.go:6438-6448): it waits for its headers as before (wholeChatHeaderTimeout).
func TestBotWholeAnswerHasNoFirstEventDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var primaryCalls, backupCalls atomic.Int32
		slow := func(w http.ResponseWriter, r *http.Request) {
			primaryCalls.Add(1)

			select {
			case <-time.After(4 * time.Minute):
			case <-r.Context().Done():
				return
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
		}
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": slow,
			"p2": answersAfter(0, &backupCalls),
		}), primaryTarget, backupTarget)

		status, _, body := g.call(t, key, askPrimary)
		require.Equal(t, http.StatusOK, status, body)
		assert.JSONEq(t, answer, body)
		assert.EqualValues(t, 1, primaryCalls.Load())
		assert.Zero(t, backupCalls.Load())
		assert.Equal(t, "primary", g.lastUsage(t).Model)
	})
}

// subscriptionBotGateway is a Bot whose model `primary` is served by a built-in subscription target, with the
// OpenAI-compatible model `backup` as its fallback, every provider on one in-memory network served by handle.
func subscriptionBotGateway(t *testing.T, target string, handle http.HandlerFunc) (chatGateway, string) {
	t.Helper()

	upstream, network := pipeProvider(t, handle)
	g := newCodexGatewayWithConfig(t, upstream, modelgateway.Config{
		Subscriptions: &accounts{ids: []string{"acc_1"}},
		ClaudeBaseURL: upstream.URL,
		ChatFallbacks: func(context.Context, string, string) ([]string, error) { return []string{"backup"}, nil },
	}, upstream)
	g.server.DialProviders(t, network.dial)

	_, err := g.svc.ApplyModel(t.Context(), "name: primary\ntargets: ["+target+"]\n")
	require.NoError(t, err)
	_, err = g.svc.ApplyModel(t.Context(), "name: backup\ntargets: [{provider: p0, model: up}]\n")
	require.NoError(t, err)

	g.chat(t, "chat_bot", "")
	_, key, err := g.svc.AddChatKey(t.Context(), "chat_bot", "", "primary")
	require.NoError(t, err)

	return g, key
}

// Review round 1 of PR #1760, P1: a translated stream (Claude, Codex) reaches its first event when the provider
// sends its first data frame, such as Claude's message_start or Codex's response.created, not when the gateway
// has translated a first chunk: text that comes after 3 minutes stays on the primary.
func TestReviewTranslatedFirstDataFrameDisarmsDeadline(t *testing.T) {
	for _, tc := range []struct {
		name, target, path string
		first, rest        []string
	}{
		{
			"claude", "{provider: claude-subscription, model: claude-sonnet-5-5}", "/v1/messages",
			claudeHello[:1], claudeHello[1:],
		},
		{
			"codex", "{provider: codex-subscription, model: gpt-6.1-sol}", "/responses",
			helloEvents[:1], helloEvents[1:],
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var backupCalls atomic.Int32
				g, key := subscriptionBotGateway(t, tc.target, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != tc.path {
						backupCalls.Add(1)
						stream(whole...)(w, r)

						return
					}

					stream(tc.first...)(w, r)

					select {
					case <-time.After(3 * time.Minute):
					case <-r.Context().Done():
						return
					}

					stream(tc.rest...)(w, r)
				})

				start := time.Now()
				status, _, body := g.call(t, key, `{"model":"primary","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
				assert.Equal(t, 3*time.Minute, time.Since(start))
				require.Equal(t, http.StatusOK, status, body)
				assert.Contains(t, body, "hel")
				assert.Zero(t, backupCalls.Load())

				usage := g.lastUsage(t)
				assert.Equal(t, "primary", usage.Model)
				assert.Equal(t, 1, usage.Attempts)
				assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
			})
		})
	}
}

// Review round 1 of PR #1760, P1: a fallback that answers after a missed first event leaves both in the request's
// usage row: the fallback's result, and the miss it moved on from.
func TestReviewUsageKeepsDeadlineAfterSuccessfulFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		canceled := make(chan struct{})
		var backupCalls atomic.Int32
		g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": silentAfter(t, canceled),
			"p2": answersAfter(0, &backupCalls),
		}), primaryTarget, backupTarget)

		status, _, body := g.call(t, key, askPrimaryStream)
		require.Equal(t, http.StatusOK, status, body)

		rows, err := g.svc.ListUsage(t.Context(), 10)
		require.NoError(t, err)
		require.Len(t, rows, 1, "one request, one row")

		usage := rows[0]
		assert.Equal(t, "backup", usage.Model)
		assert.Equal(t, 2, usage.Attempts)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Empty(t, usage.Error)
		assert.Equal(t, `provider of model "primary": no first event for 1m`, usage.MovedOnReason)
	})
}

// Review round 2 of PR #1760, P1: a Bot with two fallbacks keeps, in its one usage row, what each attempt it moved on
// from ended on, in order: the primary's missed first event is not lost to the first fallback's failure.
func TestRoundTwoUsageRetainsPrimaryDeadlineAcrossTwoFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		backup func(t *testing.T) http.HandlerFunc
		reason string
	}{
		{"backup misses too", func(t *testing.T) http.HandlerFunc {
			return silentAfter(t, make(chan struct{}))
		}, `provider of model "backup": no first event for 1m`},
		{"backup closes the connection", func(*testing.T) http.HandlerFunc {
			return func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
		}, `provider of model "backup": connection closed`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var lastCalls atomic.Int32
				g, key := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
					"p1": silentAfter(t, make(chan struct{})),
					"p2": tc.backup(t),
					"p3": answersAfter(0, &lastCalls),
				}), primaryTarget, backupTarget, lastTarget)

				status, _, body := g.call(t, key, askPrimaryStream)
				require.Equal(t, http.StatusOK, status, body)
				assert.EqualValues(t, 1, lastCalls.Load())

				usage := g.lastUsage(t)
				assert.Equal(t, "last", usage.Model)
				assert.Equal(t, 3, usage.Attempts)
				assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
				assert.Equal(t, `provider of model "primary": no first event for 1m; `+tc.reason, usage.MovedOnReason)
			})
		})
	}
}

// Issue #1916: a worker/external key on a multi-target model gets the first-event deadline on non-last targets so a
// stalled upstream fails over to the next target instead of hanging until responseHeaderTimeout.
func TestWorkerKeyWithSecondTargetMovesOnAtFirstEventDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		canceled := make(chan struct{})
		var secondCalls atomic.Int32
		multiTarget := "name: primary\ntargets:\n  - {provider: p1, model: up-1}\n  - {provider: p2, model: up-2}\n"
		g, _ := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
			"p1": silentAfter(t, canceled, frameComment),
			"p2": answersAfter(0, &secondCalls),
		}), multiTarget)

		_, workerKey, err := g.svc.AddKey(t.Context(), "worker", []string{"primary"}, nil)
		require.NoError(t, err)

		start := time.Now()
		status, _, body := g.call(t, workerKey, askPrimaryStream)
		assert.Equal(t, firstEventLimit, time.Since(start))
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, strings.Join(whole, ""), body)
		assert.EqualValues(t, 1, secondCalls.Load())

		synctest.Wait()
		select {
		case <-canceled:
		default:
			t.Fatal("the first target was not canceled upstream")
		}

		usage := g.lastUsage(t)
		assert.Equal(t, "primary", usage.Model)
		assert.Equal(t, "p2", usage.Provider)
		assert.Equal(t, 2, usage.Attempts)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Equal(t, `provider of model "primary": no first event for 1m`, usage.MovedOnReason)
	})
}

// Issue #1916: /v1/responses and /v1/messages streamed requests with a second target fail over at the first-event
// deadline instead of hanging.
func TestResponsesAndMessagesMoveOnAtFirstEventDeadline(t *testing.T) {
	t.Run("responses", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			canceled := make(chan struct{})
			var secondCalls atomic.Int32
			multiTarget := "name: primary\ntargets:\n  - {provider: p1, model: up-1}\n  - {provider: p2, model: up-2}\n"
			g, _ := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
				"p1": silentAfter(t, canceled, frameComment),
				"p2": answersAfter(0, &secondCalls),
			}), multiTarget)

			_, workerKey, err := g.svc.AddKey(t.Context(), "worker", []string{"primary"}, nil)
			require.NoError(t, err)

			start := time.Now()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses",
				strings.NewReader(`{"model":"primary","input":"hi"}`))
			req.Header.Set("Authorization", "Bearer "+workerKey)
			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, req)

			assert.Equal(t, firstEventLimit, time.Since(start))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "response.completed")
			assert.EqualValues(t, 1, secondCalls.Load())

			synctest.Wait()
			select {
			case <-canceled:
			default:
				t.Fatal("the first target was not canceled upstream")
			}

			usage := g.lastUsage(t)
			assert.Equal(t, "p2", usage.Provider)
			assert.Equal(t, 2, usage.Attempts)
			assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
			assert.Equal(t, `provider of model "primary": no first event for 1m`, usage.MovedOnReason)
		})
	})

	t.Run("messages", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			canceled := make(chan struct{})
			var secondCalls atomic.Int32
			multiTarget := "name: primary\ntargets:\n  - {provider: p1, model: up-1}\n  - {provider: p2, model: up-2}\n"
			g, _ := pipeBotGateway(t, byProvider(map[string]http.HandlerFunc{
				"p1": silentAfter(t, canceled, frameComment),
				"p2": answersAfter(0, &secondCalls),
			}), multiTarget)

			_, workerKey, err := g.svc.AddKey(t.Context(), "worker", []string{"primary"}, nil)
			require.NoError(t, err)

			start := time.Now()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages",
				strings.NewReader(`{"model":"primary","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Authorization", "Bearer "+workerKey)
			rec := httptest.NewRecorder()
			g.mux.ServeHTTP(rec, req)

			assert.Equal(t, firstEventLimit, time.Since(start))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "message_stop")
			assert.EqualValues(t, 1, secondCalls.Load())

			synctest.Wait()
			select {
			case <-canceled:
			default:
				t.Fatal("the first target was not canceled upstream")
			}

			usage := g.lastUsage(t)
			assert.Equal(t, "p2", usage.Provider)
			assert.Equal(t, 2, usage.Attempts)
			assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
			assert.Equal(t, `provider of model "primary": no first event for 1m`, usage.MovedOnReason)
		})
	})
}

// Issue #1916: Codex upstream_truncated (200 SSE closed with no output) stops cycling accounts after 2 accounts so the
// gateway fails over to the next target or fallback model instead of walking the entire account pool.
func TestCodexUpstreamTruncatedCapsAccountCycling(t *testing.T) {
	t.Run("fails over to bot fallback after two accounts", func(t *testing.T) {
		var codexCalls, backupCalls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/responses" {
				codexCalls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				// Stream closes with no chunks -> upstream_truncated.
				return
			}
			backupCalls.Add(1)
			stream(whole...)(w, r)
		}))
		t.Cleanup(upstream.Close)

		g := newCodexGatewayWithConfig(t, upstream, modelgateway.Config{
			Subscriptions: &accounts{ids: []string{"acc_1", "acc_2", "acc_3", "acc_4"}},
			ChatFallbacks: func(context.Context, string, string) ([]string, error) { return []string{"backup"}, nil },
		}, upstream)

		_, err := g.svc.ApplyModel(t.Context(),
			"name: primary\ntargets: [{provider: codex-subscription, model: gpt-6-luna}]\n")
		require.NoError(t, err)
		_, err = g.svc.ApplyModel(t.Context(), "name: backup\ntargets: [{provider: p0, model: up}]\n")
		require.NoError(t, err)

		g.chat(t, "chat_bot", "")
		_, key, err := g.svc.AddChatKey(t.Context(), "chat_bot", "", "primary")
		require.NoError(t, err)

		status, _, body := g.call(t, key, `{"model":"primary","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusOK, status, body)
		assert.Equal(t, strings.Join(whole, ""), body)
		assert.EqualValues(t, 2, codexCalls.Load(), "must stop cycling Codex accounts after 2 upstream_truncated attempts")
		assert.EqualValues(t, 1, backupCalls.Load(), "must fail over to the fallback model")

		usage := g.lastUsage(t)
		assert.Equal(t, "backup", usage.Model)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Equal(t, 2, usage.Attempts)
	})

	t.Run("stops after two accounts when no fallback exists", func(t *testing.T) {
		var codexCalls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			codexCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(upstream.Close)

		g := newCodexGatewayWithConfig(t, upstream, modelgateway.Config{
			Subscriptions: &accounts{ids: []string{"acc_1", "acc_2", "acc_3", "acc_4"}},
		}, upstream)

		_, err := g.svc.ApplyModel(t.Context(),
			"name: primary\ntargets: [{provider: codex-subscription, model: gpt-6-luna}]\n")
		require.NoError(t, err)

		_, key, err := g.svc.AddKey(t.Context(), "worker", []string{"primary"}, nil)
		require.NoError(t, err)

		status, _, body := g.call(t, key, `{"model":"primary","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		assert.Equal(t, http.StatusBadGateway, status, body)
		assert.Contains(t, body, "upstream_truncated")
		assert.EqualValues(t, 2, codexCalls.Load(), "must cap upstream_truncated cycling at 2 accounts")
	})

	t.Run("rate limit does not consume truncated cap", func(t *testing.T) {
		var codexCalls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch codexCalls.Add(1) {
			case 1:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"slow down"}}`)
			case 2:
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
			default:
				stream(helloEvents...)(w, r)
			}
		}))
		t.Cleanup(upstream.Close)

		g := newCodexGatewayWithConfig(t, upstream, modelgateway.Config{
			Subscriptions: &accounts{ids: []string{"acc_1", "acc_2", "acc_3"}},
		}, upstream)

		_, err := g.svc.ApplyModel(t.Context(),
			"name: primary\ntargets: [{provider: codex-subscription, model: gpt-6-luna}]\n")
		require.NoError(t, err)

		_, key, err := g.svc.AddKey(t.Context(), "worker", []string{"primary"}, nil)
		require.NoError(t, err)

		status, _, body := g.call(t, key, `{"model":"primary","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, "hel")
		assert.EqualValues(t, 3, codexCalls.Load(), "429 + 1 truncated should still try the 3rd account")
	})
}
