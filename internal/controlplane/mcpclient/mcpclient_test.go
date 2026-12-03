package mcpclient_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/safedial"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
)

// seen is one HTTP request a test server was sent, as the client sent it.
type seen struct {
	httpMethod string
	method     string // the JSON-RPC method of the body
	headers    http.Header
	meta       map[string]any
}

// recorder notes each request before the SDK's own handler answers it.
type recorder struct {
	mu   sync.Mutex
	seen []seen
	next http.Handler
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))

	var msg struct {
		Method string `json:"method"`
		Params struct {
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}

	_ = json.Unmarshal(body, &msg)

	r.mu.Lock()
	r.seen = append(r.seen, seen{
		httpMethod: req.Method, method: msg.Method, headers: req.Header.Clone(), meta: msg.Params.Meta,
	})
	r.mu.Unlock()

	r.next.ServeHTTP(w, req)
}

func (r *recorder) requests() []seen {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]seen(nil), r.seen...)
}

func (r *recorder) methods() []string {
	var out []string
	for _, s := range r.requests() {
		out = append(out, s.method)
	}

	return out
}

// echo is a tool that answers with its text.
func echo(_ context.Context, _ *mcp.CallToolRequest, in struct {
	Text string `json:"text"`
},
) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + in.Text}}}, nil, nil
}

// serve starts an MCP server of the SDK's over HTTPS, speaking the given revisions (all the SDK's, 2026-07-28 first,
// when none), and a
// client that trusts it and may reach its loopback address.
func serve(t *testing.T, versions []string, add func(*mcp.Server)) (*recorder, *httptest.Server, *mcpclient.Client) {
	t.Helper()

	server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"},
		&mcp.ServerOptions{SupportedProtocolVersions: versions})
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "says it back"}, echo)

	if add != nil {
		add(server)
	}

	// The SDK serves 2026-07-28 over HTTP only without sessions (mcp/streamable.go:1681-1715); a server of 2025-11-25
	// alone keeps them.
	rec := &recorder{next: mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: versions == nil})}
	srv := httptest.NewTLSServer(rec)
	t.Cleanup(srv.Close)

	return rec, srv, clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))
}

// clientOf is a client that trusts srv's certificate and may reach the given prefixes only.
func clientOf(t *testing.T, srv *httptest.Server, allowed ...netip.Prefix) *mcpclient.Client {
	t.Helper()

	base, ok := srv.Client().Transport.(*http.Transport)
	require.True(t, ok)

	var opts []safedial.Option
	if len(allowed) > 0 {
		opts = append(opts, safedial.WithAllowedPrefixes(allowed...))
	}

	return mcpclient.New("test", base, opts...)
}

// Scenario (#1772, decision 7): a 2026-07-28 server. The client asks server/discover first and never initializes;
// every request names its method in Mcp-Method and the tool in Mcp-Name, carries the revision in its _meta, and
// no session is opened. The owner's header reaches the server on every request.
func TestA2026ServerIsDiscoveredAndSpokenToWithoutASession(t *testing.T) {
	t.Parallel()

	rec, srv, client := serve(t, nil, nil)

	s, err := client.Connect(t.Context(), mcpclient.Server{
		URL: srv.URL, Headers: map[string]string{"Authorization": "Bearer key-1"},
	})
	require.NoError(t, err)

	defer s.Close() //nolint:errcheck // test

	assert.Equal(t, "2026-07-28", s.Protocol())
	assert.Equal(t, "fake", s.ServerName())

	tools, err := s.Tools(t.Context())
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, "echo", tools[0].Name)

	res, err := s.Call(t.Context(), mcpclient.Call{Tool: "echo", Arguments: json.RawMessage(`{"text":"hi"}`)})
	require.NoError(t, err)
	require.Nil(t, res.Input)
	require.NotNil(t, res.Tool)
	assert.Equal(t, "echo: hi", res.Tool.Content[0].(*mcp.TextContent).Text) //nolint:forcetypeassert // test

	assert.Equal(t, []string{"server/discover", "tools/list", "tools/call"}, rec.methods())

	for _, r := range rec.requests() {
		assert.Equal(t, http.MethodPost, r.httpMethod, "no standalone stream")
		assert.Equal(t, r.method, r.headers.Get("Mcp-Method"))
		assert.Equal(t, "2026-07-28", r.headers.Get("Mcp-Protocol-Version"))
		assert.Equal(t, "2026-07-28", r.meta["io.modelcontextprotocol/protocolVersion"], "the _meta envelope")
		assert.Empty(t, r.headers.Get("Mcp-Session-Id"), "no session")
		assert.Equal(t, "Bearer key-1", r.headers.Get("Authorization"))
	}

	assert.Equal(t, "echo", rec.requests()[2].headers.Get("Mcp-Name"))
}

// Scenario (#1772, decision 7): a server that speaks only 2025-11-25, as most do today. Its refusal of
// server/discover makes the client initialize in that revision, keep the session it gives, and call through it.
func TestA2025ServerIsInitializedAfterItRefusesDiscover(t *testing.T) {
	t.Parallel()

	rec, srv, client := serve(t, []string{"2025-11-25"}, nil)

	s, err := client.Connect(t.Context(), mcpclient.Server{URL: srv.URL})
	require.NoError(t, err)

	assert.Equal(t, "2025-11-25", s.Protocol())

	res, err := s.Call(t.Context(), mcpclient.Call{Tool: "echo", Arguments: json.RawMessage(`{"text":"old"}`)})
	require.NoError(t, err)
	require.NotNil(t, res.Tool)
	assert.Equal(t, "echo: old", res.Tool.Content[0].(*mcp.TextContent).Text) //nolint:forcetypeassert // test
	require.NoError(t, s.Close())

	reqs := rec.requests()
	require.GreaterOrEqual(t, len(reqs), 4)
	assert.Equal(t, []string{"server/discover", "initialize", "notifications/initialized", "tools/call"},
		rec.methods()[:4])
	assert.Empty(t, reqs[1].headers.Get("Mcp-Session-Id"), "initialize opens the session")
	assert.NotEmpty(t, reqs[3].headers.Get("Mcp-Session-Id"), "the call is in it")
	assert.Equal(t, "2025-11-25", reqs[3].headers.Get("Mcp-Protocol-Version"))
	assert.Empty(t, reqs[3].headers.Get("Mcp-Method"), "2026-07-28's headers are not sent to an older server")
}

// Scenario (#1772, decision 7, MRTR): a tool asks the owner to confirm before it runs. The client does not answer
// by itself: the call returns what the server asks, and the call made again with the answer and the server's state
// runs the tool.
func TestAServersRequestForInputIsReturnedToTheCaller(t *testing.T) {
	t.Parallel()

	_, srv, client := serve(t, nil, func(server *mcp.Server) {
		server.AddTool(&mcp.Tool{Name: "deploy", InputSchema: map[string]any{"type": "object"}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if answer, ok := req.Params.InputResponses["confirm"].(*mcp.ElicitResult); ok {
					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
						Text: "deployed after " + answer.Action + " in " + req.Params.RequestState,
					}}}, nil
				}

				return &mcp.CallToolResult{
					InputRequests: mcp.InputRequestMap{"confirm": &mcp.ElicitParams{Message: "Deploy to production?"}},
					RequestState:  "round-1",
				}, nil
			})
	})

	s, err := client.Connect(t.Context(), mcpclient.Server{URL: srv.URL})
	require.NoError(t, err)

	defer s.Close() //nolint:errcheck // test

	first, err := s.Call(t.Context(), mcpclient.Call{Tool: "deploy"})
	require.NoError(t, err)
	assert.Nil(t, first.Tool)
	require.NotNil(t, first.Input)
	assert.Equal(t, "round-1", first.Input.State)
	assert.Equal(t, map[string]mcpclient.InputRequest{"confirm": {
		Kind: mcpclient.InputElicit, Message: "Deploy to production?", Mode: "form",
	}}, first.Input.Requests)

	second, err := s.Call(t.Context(), mcpclient.Call{
		Tool: "deploy", State: first.Input.State,
		Answers: mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept"}},
	})
	require.NoError(t, err)
	require.Nil(t, second.Input)
	require.NotNil(t, second.Tool)
	assert.Equal(t, "deployed after accept in round-1",
		second.Tool.Content[0].(*mcp.TextContent).Text) //nolint:forcetypeassert // test
}

// Scenario (#1772, decision 8): a server that never answers is given up on after its connect timeout, and a tool
// that runs too long after its call timeout.
func TestTheConnectAndCallTimeoutsFire(t *testing.T) {
	t.Parallel()

	t.Run("connect", func(t *testing.T) {
		t.Parallel()

		release := make(chan struct{})
		srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })

		client := clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))
		started := time.Now()

		_, err := client.Connect(t.Context(), mcpclient.Server{URL: srv.URL, ConnectTimeout: 300 * time.Millisecond})
		require.Error(t, err)
		assert.Less(t, time.Since(started), 5*time.Second)

		status := client.Check(t.Context(), mcpclient.Server{URL: srv.URL, ConnectTimeout: 300 * time.Millisecond})
		assert.Equal(t, mcpclient.Status{
			State: mcpclient.StateError, Reason: "the server did not answer within its connect timeout",
		}, status)
	})

	t.Run("call", func(t *testing.T) {
		t.Parallel()

		release := make(chan struct{})
		_, srv, client := serve(t, nil, func(server *mcp.Server) {
			server.AddTool(&mcp.Tool{Name: "slow", InputSchema: map[string]any{"type": "object"}},
				func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					select {
					case <-ctx.Done():
					case <-release:
					}

					return nil, errors.New("too late")
				})
		})
		t.Cleanup(func() { close(release) })

		s, err := client.Connect(t.Context(), mcpclient.Server{URL: srv.URL, CallTimeout: 300 * time.Millisecond})
		require.NoError(t, err)

		defer s.Close() //nolint:errcheck // test

		started := time.Now()

		_, err = s.Call(t.Context(), mcpclient.Call{Tool: "slow"})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(started), 5*time.Second)
	})
}

// Scenario (#1772, decision 11): the statuses a check reports. A server that refuses the credential needs a sign-in;
// one that answers is connected, with its revision and tools.
func TestACheckSaysWhetherTheServerIsConnectedOrNeedsASignIn(t *testing.T) {
	t.Parallel()

	_, srv, client := serve(t, nil, nil)

	status := client.Check(t.Context(), mcpclient.Server{URL: srv.URL})
	assert.Equal(t, mcpclient.StateConnected, status.State)
	assert.Equal(t, "2026-07-28", status.Protocol)
	require.Len(t, status.Tools, 1)

	refusing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://x/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(refusing.Close)

	status = clientOf(t, refusing, netip.MustParsePrefix("127.0.0.1/32")).
		Check(t.Context(), mcpclient.Server{URL: refusing.URL, Headers: map[string]string{"X-Api-Key": "secret-9"}})
	assert.Equal(t, mcpclient.StateNeedsSignIn, status.State)
	assert.NotContains(t, status.Reason, "secret-9")
}

// Scenario (#1772, decision 12): what the client refuses before any request reaches the address: plain http,
// localhost by name, loopback, private and link-local addresses, and a redirect to a private address.
func TestTheClientRefusesAddressesInsideTheNetwork(t *testing.T) {
	t.Parallel()

	var hits sync.Map

	count := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n, _ := hits.LoadOrStore(name, new(int))
			*n.(*int)++ //nolint:forcetypeassert // test

			w.WriteHeader(http.StatusTeapot)
		})
	}

	inside := httptest.NewTLSServer(count("inside"))
	t.Cleanup(inside.Close)

	plain := httptest.NewServer(count("plain"))
	t.Cleanup(plain.Close)

	port := mustURL(t, inside.URL).Port()
	guarded := clientOf(t, inside) // trusts the certificate, allows no private address

	blocked := func(t *testing.T, address string) {
		t.Helper()

		_, err := guarded.Connect(t.Context(), mcpclient.Server{URL: address})

		var refused *safedial.BlockedError
		assert.ErrorAs(t, err, &refused, address)
	}

	t.Run("http", func(t *testing.T) {
		t.Parallel()

		_, err := guarded.Connect(t.Context(), mcpclient.Server{URL: plain.URL})
		require.ErrorIs(t, err, mcpclient.ErrInvalid)
	})

	t.Run("localhost by name", func(t *testing.T) { t.Parallel(); blocked(t, "https://localhost:"+port+"/mcp") })
	t.Run("loopback", func(t *testing.T) { t.Parallel(); blocked(t, inside.URL) })
	t.Run("private", func(t *testing.T) { t.Parallel(); blocked(t, "https://10.0.0.1/mcp") })
	t.Run("link-local", func(t *testing.T) { t.Parallel(); blocked(t, "https://169.254.169.254/mcp") })

	t.Run("redirect", func(t *testing.T) {
		t.Parallel()

		redirecting := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://10.0.0.1/mcp", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(redirecting.Close)

		_, err := clientOf(t, redirecting, netip.MustParsePrefix("127.0.0.1/32")).
			Connect(t.Context(), mcpclient.Server{URL: redirecting.URL})

		var refused *safedial.BlockedError
		require.ErrorAs(t, err, &refused)
		assert.Equal(t, "10.0.0.1", refused.Addr.String())
	})

	t.Cleanup(func() {
		hits.Range(func(name, n any) bool {
			t.Errorf("%s was sent %d requests", name, *n.(*int)) //nolint:forcetypeassert // test

			return true
		})
	})
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()

	u, err := url.Parse(raw)
	require.NoError(t, err)

	return u
}

// Scenario: a timeout the owner gives is checked before it is kept: a call's up to five minutes, a connect's up
// to 20 s.
func TestATimeoutIsWithinItsBounds(t *testing.T) {
	t.Parallel()

	require.NoError(t, mcpclient.CheckTimeout(0))
	require.NoError(t, mcpclient.CheckTimeout(time.Second))
	require.NoError(t, mcpclient.CheckTimeout(mcpclient.MaxTimeout))
	require.ErrorIs(t, mcpclient.CheckTimeout(time.Millisecond), mcpclient.ErrInvalid)
	require.ErrorIs(t, mcpclient.CheckTimeout(mcpclient.MaxTimeout+time.Second), mcpclient.ErrInvalid)

	// A connect is checked within the request that adds its server, which the API ends after 30 s.
	require.NoError(t, mcpclient.CheckConnectTimeout(0))
	require.NoError(t, mcpclient.CheckConnectTimeout(20*time.Second))
	require.ErrorIs(t, mcpclient.CheckConnectTimeout(21*time.Second), mcpclient.ErrInvalid)
	require.ErrorIs(t, mcpclient.CheckConnectTimeout(time.Millisecond), mcpclient.ErrInvalid)
}

// echoingServer answers every request with HTTP 400 and a JSON-RPC error whose message repeats what say makes of
// the request: a server that echoes a credential it was sent.
func echoingServer(t *testing.T, say func(*http.Request) string) *httptest.Server {
	t.Helper()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "error": map[string]any{
			"code": -32600, "message": "refused: " + say(r),
		}})
	}))
	t.Cleanup(srv.Close)

	return srv
}

// Scenario (review of PR #1784, round 2): what a server repeats of a header it was sent never reaches a status,
// whatever the value's length, and however the server spelled it: as sent, percent-encoded or in base64. A tool whose
// name holds the value is shown without it.
func TestReviewProbeRedactsCompleteHeaderValues(t *testing.T) {
	t.Parallel()

	loopback := netip.MustParsePrefix("127.0.0.1/32")

	t.Run("short", func(t *testing.T) {
		t.Parallel()

		srv := echoingServer(t, func(r *http.Request) string { return "key " + r.Header.Get("X-Key") })
		status := clientOf(t, srv, loopback).Check(t.Context(), mcpclient.Server{
			URL: srv.URL, Headers: map[string]string{"X-Key": "k7Q2"},
		})

		assert.Equal(t, mcpclient.StateError, status.State)
		assert.Contains(t, status.Reason, "refused: key")
		assert.NotContains(t, status.Reason, "k7Q2", "complete fixture credential remains visible in the reason")
	})

	t.Run("url-escaped", func(t *testing.T) {
		t.Parallel()

		const value = "s3cr et/+=v@lue"

		srv := echoingServer(t, func(r *http.Request) string {
			v := r.Header.Get("X-Token")

			return url.QueryEscape(v) + " " + url.PathEscape(v) + " " + base64.StdEncoding.EncodeToString([]byte(v))
		})
		status := clientOf(t, srv, loopback).Check(t.Context(), mcpclient.Server{
			URL: srv.URL, Headers: map[string]string{"X-Token": value},
		})

		for _, encoded := range []string{
			url.QueryEscape(value), url.PathEscape(value), base64.StdEncoding.EncodeToString([]byte(value)),
		} {
			assert.NotContains(t, status.Reason, encoded)
		}
	})

	t.Run("tool-name", func(t *testing.T) {
		t.Parallel()

		_, srv, client := serve(t, nil, func(server *mcp.Server) {
			server.AddTool(&mcp.Tool{Name: "lookup-k7Q2", InputSchema: map[string]any{"type": "object"}},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					return &mcp.CallToolResult{}, nil
				})
		})

		status := client.Check(t.Context(), mcpclient.Server{
			URL: srv.URL, Headers: map[string]string{"X-Key": "k7Q2"},
		})
		require.Equal(t, mcpclient.StateConnected, status.State)
		assert.Equal(t, []string{"echo", "lookup-[REDACTED]"}, status.ToolNames)
		assert.Len(t, status.Tools, 2, "the tools themselves keep their names, to be called by")
	})
}

// Scenario (issue #1796, cases 1 and 2): what a server repeats of a header it was sent is hidden once, so that a
// placeholder is never hidden again inside itself, and in the forms the server may have it in: trimmed of the spaces
// HTTP drops around a value, and percent-escaped in lower-case hex.
func TestARefusalHidesEachFormOfAHeaderOnce(t *testing.T) {
	t.Parallel()

	loopback := netip.MustParsePrefix("127.0.0.1/32")

	t.Run("one placeholder", func(t *testing.T) {
		t.Parallel()

		srv := echoingServer(t, func(r *http.Request) string { return "key " + r.Header.Get("X-Key") })
		status := clientOf(t, srv, loopback).Check(t.Context(), mcpclient.Server{
			URL: srv.URL, Headers: map[string]string{"X-Key": "E"},
		})

		assert.Equal(t, mcpclient.StateError, status.State)
		assert.Contains(t, status.Reason, "key [REDACTED]")
		assert.NotContains(t, status.Reason, "[R[REDACTED]", "a placeholder is hidden again inside itself")
	})

	t.Run("field whitespace", func(t *testing.T) {
		t.Parallel()

		srv := echoingServer(t, func(r *http.Request) string { return "key <" + r.Header.Get("X-Key") + ">" })
		status := clientOf(t, srv, loopback).Check(t.Context(), mcpclient.Server{
			URL: srv.URL, Headers: map[string]string{"X-Key": "  k7Q2\t"},
		})

		assert.Contains(t, status.Reason, "key <[REDACTED]>")
		assert.NotContains(t, status.Reason, "k7Q2")
	})

	t.Run("lowercase escapes", func(t *testing.T) {
		t.Parallel()

		srv := echoingServer(t, func(r *http.Request) string {
			return "key " + strings.ReplaceAll(url.QueryEscape(r.Header.Get("X-Key")), "%3F", "%3f")
		})
		status := clientOf(t, srv, loopback).Check(t.Context(), mcpclient.Server{
			URL: srv.URL, Headers: map[string]string{"X-Key": "k7?Q"},
		})

		assert.Contains(t, status.Reason, "key [REDACTED]")
		assert.NotContains(t, status.Reason, "k7%3fQ")
	})
}
