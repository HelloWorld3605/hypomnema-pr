package modelgateway_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// A client of the HTTP chat route leaving (issue #1621): #1620's rule for Complete, applied to the route. A client
// that leaves after the provider's 200 and before the answer is complete rests no account and leaves its back-off as
// it was; a failure the provider sent still rests it. The tests run on the paths of completePaths, in a synctest
// bubble over an in-memory network, as complete_caller_test.go's.

// askRoute sends body to the chat route under the gateway's key, with the client's context ctx, and returns what the
// client got.
func askRoute(ctx context.Context, t *testing.T, g chatGateway, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+g.key)

	answer := httptest.NewRecorder()
	g.mux.ServeHTTP(answer, req)

	return answer
}

func routeBody(model string, streamed bool) string {
	return `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"stream":` +
		strconv.FormatBool(streamed) + `}`
}

// nothingYet is a start of an answer with nothing to show: the 200 and, for a stream, a comment.
func nothingYet(contentType string) string {
	if contentType == sse {
		return ": opening\n\n"
	}

	return ""
}

// clientLeaves is a client of the route that cancels its request once every goroutine waits: the gateway has what
// the provider sent.
func clientLeaves(t *testing.T) (context.Context, func()) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	return ctx, func() { time.AfterFunc(time.Second, cancel) }
}

// assertClientLeft checks the record of a route's call whose client left: as assertCallerLeft, once tried. A JSON
// answer passed on as the provider sent it keeps today's outcome, which this issue leaves as it is (owner,
// 2026-12-01): the route copies what it could read and records ok (relay, copyBody).
func assertClientLeft(t *testing.T, path completePath, u modelgateway.Usage) {
	t.Helper()

	if path.contentType != jsonType {
		assertCallerLeft(t, u, 1)

		return
	}

	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
	assert.Empty(t, u.CoolingCode)
	assert.Equal(t, 1, u.Attempts)
}

// Scenario (issue #1621): a client of the chat route leaves after the provider has sent 200, either before anything
// could be shown or once part of the text was. On every path, streamed or not, the call is recorded as client_gone,
// once tried, with no provider error, refusal or cooling code (a JSON answer passed on keeps its record, see
// assertClientLeft); no account rests, and the provider's answer is closed. Before the fix, every translated path
// (Codex, Claude, Antigravity, OpenCode Go messages and responses) rested the account for 2 s once nothing had been
// shown, or for an answer not streamed (fail → refusal → the provider's cool).
func TestAClientThatLeavesTheChatRouteAfterTheHeadersRestsNoAccount(t *testing.T) {
	t.Parallel()

	for _, path := range completePaths {
		for _, streamed := range []bool{false, true} {
			for _, start := range []struct{ name, body string }{
				{"nothing yet", nothingYet(path.contentType)}, {"part of the text", path.start},
			} {
				t.Run(path.name+"/stream="+strconv.FormatBool(streamed)+"/"+start.name, func(t *testing.T) {
					t.Parallel()

					synctest.Test(t, func(t *testing.T) {
						ctx, leave := clientLeaves(t)
						backend := &pipeBackend{}
						upstream, network := pipeProvider(t,
							backend.serve(openThenWait(path.contentType, start.body, leave)))
						g, subs := path.gateway(t, upstream)
						g.server.DialProviders(t, network.dial)

						askRoute(ctx, t, g, routeBody(path.model, streamed))

						assertClientLeft(t, path, g.lastUsage(t))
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
}

// Scenario (issue #1621): an account whose back-off two overloads in a row raised keeps its level when the next
// client of the chat route leaves after the headers, before anything is shown or once part of the text was: the
// overload after it rests the account for the next level, 8 s. Before the fix, the 200 forgot the level on every
// path, the OpenCode Go chat wire's too, and a translated path also rested the account at the first level.
func TestAClientThatLeavesTheChatRouteLeavesTheBackOffAsItIs(t *testing.T) {
	t.Parallel()

	for _, path := range completePaths[:6] {
		for _, streamed := range []bool{false, true} {
			for _, start := range []struct{ name, body string }{
				{"nothing yet", nothingYet(path.contentType)}, {"part of the text", path.start},
			} {
				t.Run(path.name+"/stream="+strconv.FormatBool(streamed)+"/"+start.name, func(t *testing.T) {
					t.Parallel()

					synctest.Test(t, func(t *testing.T) {
						ctx, leave := clientLeaves(t)
						backend := &pipeBackend{}
						upstream, network := pipeProvider(t, backend.serve(func(n int, w http.ResponseWriter, r *http.Request) {
							if n == 3 {
								openThenWait(path.contentType, start.body, leave)(n, w, r)

								return
							}

							plain(http.StatusServiceUnavailable, `{"error":{"message":"no"}}`)(w, r)
						}))
						g, subs := path.gateway(t, upstream)
						subs.keepCooling = true
						g.server.DialProviders(t, network.dial)

						body := routeBody(path.model, streamed)
						for range 2 {
							askRoute(t.Context(), t, g, body)
						}

						askRoute(ctx, t, g, body)
						assertClientLeft(t, path, g.lastUsage(t))

						askRoute(t.Context(), t, g, body)

						assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second},
							subs.waited("acc_1"))
					})
				})
			}
		}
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

					answer := askRoute(ctx, t, g, routeBody("sol", streamed))
					if !c.leaves {
						assert.Equal(t, http.StatusBadGateway, answer.Code)
						assert.Equal(t, modelgateway.OutcomeUpstreamError, g.lastUsage(t).Outcome)
					}

					require.Equal(t, []time.Duration{c.wait}, subs.waited("acc_1"))
				})
			})
		}
	}
}

// routePath is a path of another route than the chat route: the route, the body a client sends on it, and the path
// of completePaths whose provider answers.
type routePath struct {
	name, route string
	body        func(model string, streamed bool) string
	path        completePath
	streamed    []bool
	// passedWhole says an answer not streamed is passed on as the provider sent it (passMessagesAnswer), which keeps
	// today's record, ok, as this issue leaves it (owner, 2026-12-01).
	passedWhole bool
}

func messagesBody(model string, streamed bool) string {
	return `{"model":"` + model + `","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":` +
		strconv.FormatBool(streamed) + `}`
}

func responsesBody(model string, _ bool) string {
	return `{"model":"` + model + `","input":"hi","stream":true}`
}

var routePaths = []routePath{
	{"messages/Codex", "/v1/messages", messagesBody, completePaths[0], []bool{false, true}, false},
	{"messages/Claude", "/v1/messages", messagesBody, completePaths[1], []bool{false, true}, true},
	{"messages/Antigravity", "/v1/messages", messagesBody, completePaths[2], []bool{false, true}, false},
	{"messages/OpenCode Go messages", "/v1/messages", messagesBody, completePaths[4], []bool{false, true}, true},
	{"responses/Codex", "/v1/responses", responsesBody, completePaths[0], []bool{true}, false},
	{"responses/OpenCode Go responses", "/v1/responses", responsesBody, completePaths[5], []bool{true}, false},
	{"responses/OpenCode Go chat", "/v1/responses", responsesBody, completePaths[3], []bool{true}, false},
}

// Scenario (issue #1621): the rule of the chat route holds on /v1/messages and /v1/responses, on the paths they
// translate and on those they pass on: an account whose back-off two overloads raised is not rested when the next
// client leaves after the headers, and keeps its level, so the overload after it rests it for 8 s. Before the fix,
// a translated path on /v1/messages rested the account at the first level, and every path forgot the level.
func TestAClientThatLeavesAnotherRouteRestsNoAccountAndKeepsTheBackOff(t *testing.T) {
	t.Parallel()

	for _, rp := range routePaths {
		for _, streamed := range rp.streamed {
			for _, start := range []struct{ name, body string }{
				{"nothing yet", nothingYet(rp.path.contentType)}, {"part of the text", rp.path.start},
			} {
				t.Run(rp.name+"/stream="+strconv.FormatBool(streamed)+"/"+start.name, func(t *testing.T) {
					t.Parallel()

					synctest.Test(t, func(t *testing.T) {
						ctx, leave := clientLeaves(t)
						backend := &pipeBackend{}
						upstream, network := pipeProvider(t, backend.serve(func(n int, w http.ResponseWriter, r *http.Request) {
							if n == 3 {
								openThenWait(rp.path.contentType, start.body, leave)(n, w, r)

								return
							}

							plain(http.StatusServiceUnavailable, `{"error":{"message":"no"}}`)(w, r)
						}))
						g, subs := rp.path.gateway(t, upstream)
						subs.keepCooling = true
						g.server.DialProviders(t, network.dial)

						ask := func(ctx context.Context) {
							req := httptest.NewRequestWithContext(ctx, http.MethodPost, rp.route,
								strings.NewReader(rp.body(rp.path.model, streamed)))
							req.Header.Set("Authorization", "Bearer "+g.key)
							g.mux.ServeHTTP(httptest.NewRecorder(), req)
						}

						for range 2 {
							ask(t.Context())
						}

						ask(ctx)
						u := g.lastUsage(t)
						assert.Empty(t, u.CoolingCode)
						want := modelgateway.OutcomeClientGone
						if rp.passedWhole && !streamed {
							want = modelgateway.OutcomeOK
						}
						assert.Equal(t, want, u.Outcome)

						ask(t.Context())

						assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second},
							subs.waited("acc_1"))
					})
				})
			}
		}
	}
}
