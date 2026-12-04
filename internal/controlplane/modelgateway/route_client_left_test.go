package modelgateway_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// A client of an HTTP route leaving (issue #1621): #1620's rule for Complete, applied to the routes. A client that
// leaves after the provider's 200 and before the answer is complete rests no account and leaves its back-off as it
// was; a failure the provider sent still rests it, and the usage record keeps the outcome it had (owner,
// 2026-12-01). The tests run in a synctest bubble over an in-memory network, as complete_caller_test.go's.

// chatPaths are the paths of the chat route: completePaths, whose OpenCode Go paths cover each wire OpenCode Zen's
// did until it was removed (issue #1707).
var chatPaths = completePaths

// chatChunk and chatEnd are a chat stream as a provider passed on as it is sends it: a chunk of text, then its end.
var (
	chatChunk = "data: " + `{"id":"c1","object":"chat.completion.chunk",` +
		`"choices":[{"index":0,"delta":{"content":"hel"}}]}` + "\n\n"
	chatEnd = "data: " + `{"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"lo"},` +
		`"finish_reason":"stop"}]}` + "\n\n" + "data: [DONE]\n\n"
)

// wholeAnswers are each event stream's whole answer, its end event last.
var wholeAnswers = map[string]string{
	sse + "/Codex":     strings.Join(helloEvents, ""),
	sse + "/Claude":    strings.Join(claudeHello, ""),
	sse + "/Gemini":    strings.Join(geminiEvents, ""),
	sse + "/chat":      chatChunk + chatEnd,
	jsonType + "/chat": "",
}

// providerAnswer is what the provider of a path sends a request streamed or not: its content type, the start of an answer
// with part of the text, and the whole answer. A provider passed on as it is (a chat wire) answers a stream with a
// stream.
type providerAnswer struct{ contentType, part, whole string }

func answerOf(path completePath, streamed bool) providerAnswer {
	switch {
	case path.contentType == jsonType && streamed:
		return providerAnswer{sse, chatChunk, wholeAnswers[sse+"/chat"]}
	case path.contentType == jsonType:
		return providerAnswer{jsonType, path.start, ""}
	case strings.Contains(path.name, "Antigravity"):
		return providerAnswer{sse, path.start, wholeAnswers[sse+"/Gemini"]}
	case strings.Contains(path.name, "Claude") || strings.HasSuffix(path.name, "messages"):
		return providerAnswer{sse, path.start, wholeAnswers[sse+"/Claude"]}
	default:
		return providerAnswer{sse, path.start, wholeAnswers[sse+"/Codex"]}
	}
}

// starts are the two moments a client leaves: before anything could be shown (the 200 and, for a stream, a
// comment), and once part of the text was.
func starts(a providerAnswer) []struct{ name, body string } {
	nothing := ""
	if a.contentType == sse {
		nothing = ": opening\n\n"
	}

	return []struct{ name, body string }{{"nothing yet", nothing}, {"part of the text", a.part}}
}

// clientLeaves is a client of a route that cancels its request once every goroutine waits: the gateway has what the
// provider sent.
func clientLeaves(t *testing.T) (context.Context, func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	return ctx, func() { time.AfterFunc(time.Second, cancel) }
}

// routeCase is one path of one route: the route, the body a client sends on it, the path whose provider answers, the
// ways it is asked, and the outcome on the record of a client that leaves, as it was before the fix.
type routeCase struct {
	name, route string
	body        func(model string, streamed bool) string
	path        completePath
	streamed    []bool
	// left is the record's outcome when the client leaves; recorded is false for a route that records no usage.
	left     func(streamed, shown bool) modelgateway.Outcome
	recorded bool
}

func chatBody(model string, streamed bool) string {
	return `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"stream":` +
		strconv.FormatBool(streamed) + `}`
}

func messagesBody(model string, streamed bool) string {
	return `{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":` +
		strconv.FormatBool(streamed) + `}`
}

func responsesBody(model string, _ bool) string {
	return `{"model":"` + model + `","input":"hi","stream":true}`
}

var (
	// clientGone is the chat route's record, and that of a stream passed on.
	clientGone = func(bool, bool) modelgateway.Outcome { return modelgateway.OutcomeClientGone }
	// passedWhole is an answer passed on as the provider sent it: one not streamed is copied as far as it could be
	// read and recorded ok (relay, copyBody; passMessagesAnswer).
	passedWhole = func(streamed, _ bool) modelgateway.Outcome {
		if streamed {
			return modelgateway.OutcomeClientGone
		}

		return modelgateway.OutcomeOK
	}
	// translatedMessages is /v1/messages over a chat answer: the refusal of an answer that ended early is passed on
	// and recorded upstream_error, unless a stream was promised already (passMessages, relayFromChat).
	translatedMessages = func(streamed, shown bool) modelgateway.Outcome {
		if streamed && shown {
			return modelgateway.OutcomeClientGone
		}

		return modelgateway.OutcomeUpstreamError
	}
)

// translatedChat is /v1/messages over a chat answer passed on as the provider sent it (relayFromChat): an answer not
// streamed that cannot be read whole is the provider's error, and a stream the client left is client_gone.
var translatedChat = func(streamed, _ bool) modelgateway.Outcome {
	if streamed {
		return modelgateway.OutcomeClientGone
	}

	return modelgateway.OutcomeUpstreamError
}

func routeCases() []routeCase {
	both, stream := []bool{false, true}, []bool{true}

	var cases []routeCase

	for _, p := range chatPaths {
		left := clientGone
		if p.contentType == jsonType {
			left = passedWhole
		}

		cases = append(cases, routeCase{"chat/" + p.name, "/v1/chat/completions", chatBody, p, both, left, true})
	}

	return append(cases,
		routeCase{"messages/Codex", "/v1/messages", messagesBody, completePaths[0], both, translatedMessages, true},
		routeCase{"messages/Claude", "/v1/messages", messagesBody, completePaths[1], both, passedWhole, true},
		routeCase{"messages/Antigravity", "/v1/messages", messagesBody, completePaths[2], both, translatedMessages, true},
		routeCase{"messages/OpenCode Go messages", "/v1/messages", messagesBody, completePaths[4], both, passedWhole, true},
		routeCase{"messages/OpenCode Go responses", "/v1/messages", messagesBody, completePaths[5], both,
			translatedMessages, true},
		routeCase{"count_tokens/Claude", "/v1/messages/count_tokens", messagesBody, completePaths[1], []bool{false},
			nil, false},
		routeCase{"messages/OpenCode Go chat", "/v1/messages", messagesBody, completePaths[3], both, translatedChat, true},
		routeCase{"responses/Codex", "/v1/responses", responsesBody, completePaths[0], stream, clientGone, true},
		routeCase{"responses/OpenCode Go responses", "/v1/responses", responsesBody, completePaths[5], stream,
			clientGone, true},
		routeCase{"responses/OpenCode Go chat", "/v1/responses", responsesBody, completePaths[3], stream, clientGone, true},
	)
}

// ask sends the case's body to its route under the gateway's key, with the client's context ctx.
func (c routeCase) ask(ctx context.Context, t *testing.T, g chatGateway, streamed bool) *httptest.ResponseRecorder {
	t.Helper()

	got := httptest.NewRecorder()
	c.askInto(ctx, t, g, streamed, got)

	return got
}

// askInto is ask with the client's own writer w.
func (c routeCase) askInto(ctx context.Context, t *testing.T, g chatGateway, streamed bool, w http.ResponseWriter) {
	t.Helper()

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, c.route,
		strings.NewReader(c.body(c.path.model, streamed)))
	req.Header.Set("Authorization", "Bearer "+g.key)

	g.mux.ServeHTTP(w, req)
}

// overloadedThen is a provider that answers 503 to its first two requests and with third to the third.
func overloadedThen(third func(int, http.ResponseWriter, *http.Request)) func(int, http.ResponseWriter, *http.Request) {
	return func(n int, w http.ResponseWriter, r *http.Request) {
		if n == 3 {
			third(n, w, r)

			return
		}

		plain(http.StatusServiceUnavailable, `{"error":{"message":"no"}}`)(w, r)
	}
}

// Scenario (issue #1621): a client of a route leaves after the provider has sent 200, either before anything could
// be shown or once part of the text was, on every path of the chat route, /v1/messages (count_tokens too) and
// /v1/responses, streamed or not. No account rests, and an account whose back-off two overloads in a row raised
// keeps its level: the overload after it rests the account for the next level, 8 s. The record keeps the outcome it
// had before the fix, with no cooling code. Before the fix, every translated path rested the account for 2 s once
// nothing had been shown or for an answer not streamed, and every path forgot the level at the 200.
func TestAClientThatLeavesARouteRestsNoAccountAndKeepsTheBackOff(t *testing.T) {
	t.Parallel()

	for _, c := range routeCases() {
		for _, streamed := range c.streamed {
			a := answerOf(c.path, streamed)

			for _, start := range starts(a) {
				t.Run(c.name+"/stream="+strconv.FormatBool(streamed)+"/"+start.name, func(t *testing.T) {
					t.Parallel()

					synctest.Test(t, func(t *testing.T) {
						ctx, leave := clientLeaves(t)
						backend := &pipeBackend{}
						upstream, network := pipeProvider(t,
							backend.serve(overloadedThen(openThenWait(a.contentType, start.body, leave))))
						g, subs := c.path.gateway(t, upstream)
						g.server.DialProviders(t, network.dial)

						if subs == nil {
							// No accounts: only the record and the provider's answer are checked.
							c.ask(t.Context(), t, g, streamed)
							c.ask(t.Context(), t, g, streamed)
						} else {
							subs.keepCooling = true

							for range 2 {
								c.ask(t.Context(), t, g, streamed)
							}
						}

						c.ask(ctx, t, g, streamed)

						if c.recorded {
							u := g.lastUsage(t)
							assert.Equal(t, c.left(streamed, start.body == a.part), u.Outcome)
							assert.Empty(t, u.CoolingCode)
						}

						synctest.Wait()

						called, ended := backend.counts()
						assert.Equal(t, 3, called, "nothing more is tried")
						assert.Equal(t, 3, ended, "the provider's answer is closed")

						if subs == nil {
							return
						}

						c.ask(t.Context(), t, g, streamed)

						assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second},
							subs.waited("acc_1"))
					})
				})
			}
		}
	}
}

// Scenario (issue #1621, reviews of PR #1627): a client that has the whole answer closes before the provider's body
// ends, as the Codex CLI does once it reads response.completed (and Claude Code message_stop), also when /v1/messages
// translated it from a chat answer, whose message_stop follows the provider's [DONE] (review round 2). The answer was the
// provider's own: the record is ok and the account's failures in a row are forgotten, so the overload after it rests
// it for the first level, 2 s. Before the fix to the review, a stream passed on as it came kept the level, 8 s.
func TestAClientThatClosesAfterTheWholeAnswerClearsTheBackOff(t *testing.T) {
	t.Parallel()

	for _, c := range routeCases() {
		if !c.recorded || !c.streamed[len(c.streamed)-1] {
			continue
		}

		a := answerOf(c.path, true)
		if a.whole == "" {
			continue
		}

		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, leave := clientLeaves(t)
				backend := &pipeBackend{}
				upstream, network := pipeProvider(t,
					backend.serve(overloadedThen(openThenWait(a.contentType, a.whole, leave))))
				g, subs := c.path.gateway(t, upstream)
				if subs == nil {
					t.Skip("no accounts")
				}

				subs.keepCooling = true
				g.server.DialProviders(t, network.dial)

				for range 2 {
					c.ask(t.Context(), t, g, true)
				}

				c.ask(ctx, t, g, true)

				want := modelgateway.OutcomeOK
				if c.name == "messages/OpenCode Go chat" {
					// relayFromChat reads on after the end until the provider's stream ends, so the client's leaving
					// is on the record, as on main.
					want = modelgateway.OutcomeClientGone
				}

				assert.Equal(t, want, g.lastUsage(t).Outcome)

				c.ask(t.Context(), t, g, true)

				assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 2 * time.Second},
					subs.waited("acc_1"))
			})
		})
	}
}

// Scenario (issue #1621, review of PR #1627): an Antigravity account's quota is read at its 200, as before, also
// when the client leaves before the answer is over: it orders the accounts, apart from the back-off.
func TestAnAntigravityQuotaIsReadAtTheHeadersWhenTheClientLeaves(t *testing.T) {
	t.Parallel()

	for _, streamed := range []bool{false, true} {
		t.Run("stream="+strconv.FormatBool(streamed), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, leave := clientLeaves(t)
				upstream, network := pipeProvider(t, (&pipeBackend{}).serve(openThenWait(sse, ": opening\n\n", leave)))
				g, subs := completePaths[2].gateway(t, upstream)
				g.server.DialProviders(t, network.dial)

				routeCase{route: "/v1/chat/completions", body: chatBody, path: completePaths[2]}.ask(ctx, t, g, streamed)
				synctest.Wait()

				assert.Equal(t, modelgateway.OutcomeClientGone, g.lastUsage(t).Outcome)
				assert.Equal(t, 1, subs.asked("acc_1"), "the quota is read once")
			})
		})
	}
}

// Scenario (issue #1621): a failure the provider sent stays its own when the client of the chat route leaves right
// after: a failure inside the stream rests the account for 2 s, and a 500 for 30 s, streamed or not. A client still
// there gets a stream the provider cut short as before, and the account rests for 2 s.
func TestAFailureTheProviderSentStillRestsTheAccountOnTheChatRoute(t *testing.T) {
	t.Parallel()

	failed := event(`{"type":"response.failed","response":{"error":{"code":"server_error","message":"lost"}}}`)

	for _, c := range []struct {
		name   string
		handle func(leave func()) func(int, http.ResponseWriter, *http.Request)
		leaves bool
		wait   time.Duration
	}{
		{"failure, then the client leaves", func(leave func()) func(int, http.ResponseWriter, *http.Request) {
			return openThenWait(sse, helloEvents[0]+failed, leave)
		}, true, 2 * time.Second},
		{"500, then the client leaves", func(leave func()) func(int, http.ResponseWriter, *http.Request) {
			return func(_ int, w http.ResponseWriter, r *http.Request) {
				plain(http.StatusInternalServerError, `{"error":{"message":"no"}}`)(w, r)
				leave()
			}
		}, true, 30 * time.Second},
		{"cut short, the client still there", func(func()) func(int, http.ResponseWriter, *http.Request) {
			return func(_ int, w http.ResponseWriter, r *http.Request) { stream(helloEvents[:1]...)(w, r) }
		}, false, 2 * time.Second},
	} {
		for _, streamed := range []bool{false, true} {
			t.Run(c.name+"/stream="+strconv.FormatBool(streamed), func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					ctx, leave := clientLeaves(t)
					if !c.leaves {
						ctx, leave = t.Context(), func() {}
					}

					backend := &pipeBackend{}
					upstream, network := pipeProvider(t, backend.serve(c.handle(leave)))
					subs := &accounts{}
					g := newCodexGateway(t, upstream, subs)
					g.server.DialProviders(t, network.dial)

					got := routeCase{route: "/v1/chat/completions", body: chatBody, path: completePaths[0]}.
						ask(ctx, t, g, streamed)
					if !c.leaves {
						assert.Equal(t, http.StatusTooManyRequests, got.Code)
						assert.Equal(t, modelgateway.OutcomeNoAccount, g.lastUsage(t).Outcome)
					}

					require.Equal(t, []time.Duration{c.wait}, subs.waited("acc_1"))
				})
			})
		}
	}
}

// caseNamed is the route case of that name.
func caseNamed(t *testing.T, name string) routeCase {
	t.Helper()

	for _, c := range routeCases() {
		if c.name == name {
			return c
		}
	}

	t.Fatalf("no route case %q", name)

	return routeCase{}
}

// keepsTheBackOff runs a provider that answers 503 twice, then 200 with start and holds its stream open, and the
// client's third request, which leaves once the gateway has start, then a fourth overload; it returns the account's
// rests.
func keepsTheBackOff(t *testing.T, c routeCase, start string) []time.Duration {
	t.Helper()

	ctx, leave := clientLeaves(t)
	backend := &pipeBackend{}
	upstream, network := pipeProvider(t, backend.serve(overloadedThen(openThenWait(sse, start, leave))))
	g, subs := c.path.gateway(t, upstream)
	subs.keepCooling = true
	g.server.DialProviders(t, network.dial)

	for range 2 {
		c.ask(t.Context(), t, g, true)
	}

	c.ask(ctx, t, g, true)
	c.ask(t.Context(), t, g, true)

	return subs.waited("acc_1")
}

// Scenario (issue #1621, review round 2 of PR #1627): an answer's text that names its end event is no end. The
// provider sends part of an answer whose text says "message_stop" (or "response.completed", "[DONE]",
// "finish_reason") and holds its stream open, and the client leaves: the account keeps its level, 8 s. Before the fix,
// a Claude text matched message_stop by its words and the level was forgotten, 2 s.
func TestAnEndNamedInTheTextIsNotTheAnswersEnd(t *testing.T) {
	t.Parallel()

	claudeText := event(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"message_stop"}}`)

	for _, c := range []struct{ name, start string }{
		{"messages/Claude", claudeHello[0] + claudeHello[1] + claudeText},
		{"messages/OpenCode Go messages", claudeHello[0] + claudeHello[1] + claudeText},
		{"responses/Codex", helloEvents[0] +
			event(`{"type":"response.output_text.delta","item_id":"msg_1","delta":"response.completed"}`)},
		{"chat/OpenCode Go chat", "data: " + `{"id":"c1","object":"chat.completion.chunk",` +
			`"choices":[{"index":0,"delta":{"content":"[DONE] finish_reason"}}]}` + "\n\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				waits := keepsTheBackOff(t, caseNamed(t, c.name), c.start)

				assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, waits)
			})
		})
	}
}

// leavingWriter is a client that leaves while the frame holding marker is written to it: that write and every one
// after it fail.
type leavingWriter struct {
	*httptest.ResponseRecorder

	marker string
	leave  func()
	gone   bool
}

func (w *leavingWriter) Write(p []byte) (int, error) {
	if !w.gone && strings.Contains(string(p), w.marker) {
		w.gone = true
		w.leave()
	}

	if w.gone {
		return 0, errors.New("the client left")
	}

	return w.ResponseRecorder.Write(p)
}

// Scenario (issue #1621, review round 2 of PR #1627): a client that leaves while the answer's end frame is written to
// it did not get the answer: the account keeps its level, 8 s, and the record is client_gone. Before the fix, the
// relays forgot the level as they read the end event, before writing it.
func TestAClientThatLeavesWhileTheEndIsWrittenKeepsTheBackOff(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ name, whole, marker string }{
		{"responses/Codex", strings.Join(helloEvents, ""), "response.completed"},
		{"messages/Claude", strings.Join(claudeHello, ""), "message_stop"},
		{"chat/OpenCode Go chat", chatChunk + chatEnd, "finish_reason"},
		{"messages/OpenCode Go chat", chatChunk + chatEnd, "message_stop"},
		{"responses/OpenCode Go chat", chatChunk + chatEnd, "response.completed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				rc := caseNamed(t, c.name)
				w := &leavingWriter{ResponseRecorder: httptest.NewRecorder(), marker: c.marker, leave: cancel}

				backend := &pipeBackend{}
				upstream, network := pipeProvider(t, backend.serve(overloadedThen(openThenWait(sse, c.whole, func() {}))))
				g, subs := rc.path.gateway(t, upstream)
				subs.keepCooling = true
				g.server.DialProviders(t, network.dial)

				for range 2 {
					rc.ask(t.Context(), t, g, true)
				}

				rc.askInto(ctx, t, g, true, w)
				require.True(t, w.gone, "the client left on the end frame")
				assert.Equal(t, modelgateway.OutcomeClientGone, g.lastUsage(t).Outcome)

				rc.ask(t.Context(), t, g, true)

				assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second},
					subs.waited("acc_1"))
			})
		})
	}
}

// dyingConn is the gateway's side of a client's connection that dies while the frame holding marker is flushed to
// it: that write fails and the connection closes, as when a client closes its connection at that moment.
type dyingConn struct {
	net.Conn

	marker string
	died   *atomic.Bool
}

func (c *dyingConn) Write(p []byte) (int, error) {
	if c.died.Load() || strings.Contains(string(p), c.marker) {
		c.died.Store(true)
		_ = c.Conn.Close()

		return 0, net.ErrClosed
	}

	return c.Conn.Write(p)
}

// dyingNetwork is the network of a gateway served by net/http on an in-memory network, whose connections die on
// marker.
type dyingNetwork struct {
	*pipeNetwork

	marker string
	died   atomic.Bool
}

func (n *dyingNetwork) Accept() (net.Conn, error) {
	c, err := n.pipeNetwork.Accept()
	if err != nil {
		return nil, err
	}

	return &dyingConn{Conn: c, marker: n.marker, died: &n.died}, nil
}

// Scenario (issue #1621, review round 3 of PR #1627): the gateway is served by net/http, whose writes go to a
// buffer first, and its client closes the connection exactly while the answer's end frame is flushed to it, the
// provider's stream still open. The client did not get the end: the account keeps its level, 8 s. Before the fix, a
// write into the buffer counted as the end delivered and the level was forgotten, 2 s; the translated Responses path
// round 3 added among them.
func TestAClientWhoseConnectionDiesOnTheEndsFlushKeepsTheBackOff(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ name, whole, marker string }{
		{"responses/OpenCode Go chat", chatChunk + chatEnd, "response.completed"},
		{"responses/Codex", strings.Join(helloEvents, ""), "response.completed"},
		{"messages/Claude", strings.Join(claudeHello, ""), "message_stop"},
		{"messages/OpenCode Go chat", chatChunk + chatEnd, "message_stop"},
		{"chat/OpenCode Go chat", chatChunk + chatEnd, "finish_reason"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				rc := caseNamed(t, c.name)
				backend := &pipeBackend{}
				upstream, providers := pipeProvider(t, backend.serve(overloadedThen(openThenWait(sse, c.whole, func() {}))))
				g, subs := rc.path.gateway(t, upstream)
				subs.keepCooling = true
				g.server.DialProviders(t, providers.dial)

				clients := &dyingNetwork{
					pipeNetwork: &pipeNetwork{conns: make(chan net.Conn), closed: make(chan struct{})}, marker: c.marker,
				}
				gateway := httptest.NewUnstartedServer(g.mux)
				require.NoError(t, gateway.Listener.Close())
				gateway.Listener = clients
				gateway.Start()
				t.Cleanup(gateway.Close)

				client := &http.Client{Transport: &http.Transport{DialContext: clients.dial}}
				t.Cleanup(client.CloseIdleConnections)

				for range 2 {
					rc.ask(t.Context(), t, g, true)
				}

				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://gateway.test"+rc.route,
					strings.NewReader(rc.body(rc.path.model, true)))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer "+g.key)

				resp, err := client.Do(req)
				require.NoError(t, err)
				got, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()

				synctest.Wait()
				require.True(t, clients.died.Load(), "the connection died on the end frame")
				assert.NotContains(t, string(got), c.marker, "the client did not get the end")

				rc.ask(t.Context(), t, g, true)

				assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second},
					subs.waited("acc_1"))
			})
		})
	}
}

// askingWriter is a client that, once the frame holding marker is written to it, asks again at once: the relay has
// not read the rest of the answer yet.
type askingWriter struct {
	*httptest.ResponseRecorder

	marker string
	ask    func()
	asked  bool
}

func (w *askingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)

	if !w.asked && strings.Contains(string(p), w.marker) {
		w.asked = true
		w.ask()
	}

	return n, err
}

// Scenario (issue #1747): a client that has the finish reason of a translated answer asks again before the relay reads
// the end of the answer. The account's failures in a row were forgotten already, so the overload rests it for 2 s, not
// 8 s. Before the fix, they were forgotten after the end was handed to the relay, and a request that came first met
// the old level.
func TestARequestAfterTheFinishReasonFindsTheBackOffForgotten(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		rc := caseNamed(t, "chat/Claude")
		backend := &pipeBackend{}
		upstream, network := pipeProvider(t,
			backend.serve(overloadedThen(openThenWait(sse, wholeAnswers[sse+"/Claude"], func() {}))))
		g, subs := rc.path.gateway(t, upstream)
		subs.keepCooling = true
		g.server.DialProviders(t, network.dial)

		for range 2 {
			rc.ask(t.Context(), t, g, true)
		}

		w := &askingWriter{
			ResponseRecorder: httptest.NewRecorder(), marker: `"finish_reason":"`,
			ask: func() { rc.ask(t.Context(), t, g, true) },
		}
		rc.askInto(t.Context(), t, g, true, w)
		require.True(t, w.asked)

		assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 2 * time.Second}, subs.waited("acc_1"))
	})
}
