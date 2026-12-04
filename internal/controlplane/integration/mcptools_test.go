package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/safedial"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// toolServer is a remote MCP server of the SDK's over HTTPS, speaking the revisions given (2026-07-28 and older, when
// none; 2025-11-25 alone keeps a session), whose tools/list results are fresh for ttl. It notes the JSON-RPC method of
// each request it was sent.
type toolServer struct {
	*httptest.Server

	mcp *mcp.Server

	mu      sync.Mutex
	methods []string
}

func newToolServer(t *testing.T, versions []string, ttl time.Duration, tools ...string) *toolServer {
	t.Helper()

	ts := &toolServer{}
	ts.mcp = mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, &mcp.ServerOptions{
		SupportedProtocolVersions: versions,
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = int(ttl.Milliseconds())
		},
	})

	for _, name := range tools {
		ts.add(name, "")
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return ts.mcp },
		&mcp.StreamableHTTPOptions{Stateless: versions == nil})

	ts.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))

		var msg struct {
			Method string `json:"method"`
		}

		_ = json.Unmarshal(body, &msg)

		ts.mu.Lock()
		ts.methods = append(ts.methods, msg.Method)
		ts.mu.Unlock()

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	return ts
}

// add gives the server a tool that answers with its name and description; a tool added while a client listens is
// a change of its list.
func (ts *toolServer) add(name, description string) {
	ts.mcp.AddTool(&mcp.Tool{Name: name, Description: description, InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ran " + name}}}, nil
		})
}

// lists is how many tools/list the server was sent.
func (ts *toolServer) lists() int {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	n := 0

	for _, m := range ts.methods {
		if m == "tools/list" {
			n++
		}
	}

	return n
}

func (ts *toolServer) client(t *testing.T) *mcpclient.Client {
	t.Helper()

	base, ok := ts.Client().Transport.(*http.Transport)
	require.True(t, ok)

	return mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32")))
}

// toolWorld is the integration service with the server added as mcp:docs; its sessions close before the server.
func toolWorld(t *testing.T, ts *toolServer, m integration.MCPServer) *integration.Service {
	t.Helper()

	w := newWorld(t)
	svc := integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(ts.client(t))
	t.Cleanup(svc.CloseMCP)

	m.URL = ts.URL
	_, err := svc.ConnectMCP(t.Context(), integration.MCPID, "docs", m)
	require.NoError(t, err)

	return svc
}

func names(tools []integration.MCPTool) []string {
	out := []string{}
	for _, t := range tools {
		out = append(out, t.Name)
	}

	return out
}

// Scenario (#1772, decisions 2 and 9): a server's tools are given to agents as docs__<tool>, in the characters every
// model's API takes, the server's own name kept to call it by. The exclude list takes a tool away; the include list
// gives only its tools; a tool both lists name is not given.
func TestAServersToolsAreNamedForAgentsAndFiltered(t *testing.T) {
	t.Parallel()

	ts := newToolServer(t, nil, time.Hour, "resolve-library-id", "query-docs", "internal.debug", "query-docs#input")
	svc := toolWorld(t, ts, integration.MCPServer{ToolsExclude: &[]string{"query-docs"}})
	ctx := t.Context()

	tools, err := svc.MCPTools(ctx, "docs")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs__internal_debug", "docs__resolve-library-id"}, names(tools), "in the server's order")
	assert.Equal(t, "internal.debug", tools[0].Tool, "the server's own name, to call it by")

	_, err = svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: ts.URL, ToolsInclude: &[]string{"query-docs", "internal.debug"}, ToolsExclude: &[]string{"internal.debug"},
	})
	require.NoError(t, err)

	tools, err = svc.MCPTools(ctx, "docs")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs__query-docs"}, names(tools), "the include list gives only its tools, less those "+
		"the exclude list names")

	all, err := svc.List(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"query-docs", "internal.debug"}, all[0].Connections[0].MCP.ToolsInclude)
	assert.Equal(t, []string{"internal.debug"}, all[0].Connections[0].MCP.ToolsExclude)

	_, err = svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: ts.URL, ToolsInclude: &[]string{}, ToolsExclude: &[]string{},
	})
	require.NoError(t, err)

	tools, err = svc.MCPTools(ctx, "docs")
	require.NoError(t, err)
	assert.Len(t, tools, 3, "empty lists give every tool")

	_, err = svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: ts.URL, ToolsInclude: &[]string{"a", "a"},
	})
	require.ErrorIs(t, err, integration.ErrInvalid, "a tool named twice is refused")
}

// Scenario (#1772, decision 10): a 2026-07-28 server's tools are kept for its ttlMs: an hour's list is listed once
// for two agents' lists; a list fresh for no time is listed again each time.
func TestAServersToolsAreKeptForItsTTL(t *testing.T) {
	t.Parallel()

	for ttl, want := range map[time.Duration]int{time.Hour: 1, 0: 2} {
		t.Run(ttl.String(), func(t *testing.T) {
			t.Parallel()

			ts := newToolServer(t, nil, ttl, "query-docs")
			svc := toolWorld(t, ts, integration.MCPServer{})
			before := ts.lists()

			for range 2 {
				tools, err := svc.MCPTools(t.Context(), "docs")
				require.NoError(t, err)
				assert.Equal(t, []string{"docs__query-docs"}, names(tools))
			}

			assert.Equal(t, want, ts.lists()-before)
		})
	}
}

// Scenario (#1772, decision 10): a server says its tools changed (2026-07-28 on its subscriptions/listen stream, a
// 2025-11-25 server on its own stream): its list is read again though it was fresh for an hour, and has the new tool.
func TestAServerThatSaysItsToolsChangedIsListedAgain(t *testing.T) {
	t.Parallel()

	for name, versions := range map[string][]string{"2026-07-28": nil, "2025-11-25": {"2025-11-25"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ts := newToolServer(t, versions, time.Hour, "query-docs")
			svc := toolWorld(t, ts, integration.MCPServer{})

			tools, err := svc.MCPTools(t.Context(), "docs")
			require.NoError(t, err)
			require.Equal(t, []string{"docs__query-docs"}, names(tools))

			// The session listens once its stream is open, which the SDK opens after the connect returns: a change made
			// before it is heard of at the server's ttlMs. The server changes until one is heard.
			added := 0

			assert.Eventually(t, func() bool {
				added++
				ts.add(fmt.Sprintf("added-%d", added), "")

				tools, err := svc.MCPTools(t.Context(), "docs")

				return err == nil && slices.ContainsFunc(names(tools), func(n string) bool {
					return strings.HasPrefix(n, "docs__added-")
				})
			}, 10*time.Second, 50*time.Millisecond)
		})
	}
}

// Scenario (#1772, decision 2): a tool is called from the control plane with the header the vault keeps; what the
// server repeats of it, in a description or a result, is hidden from the agent.
func TestACallGoesOutWithTheKeptHeaderWhichTheAgentNeverSees(t *testing.T) {
	t.Parallel()

	const key = "Bearer ctx7-secret-0123456789"

	ts := newToolServer(t, nil, time.Hour)
	ts.mcp.AddTool(&mcp.Tool{Name: "whoami", Description: "says " + key, InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
				Text: "you sent " + req.Extra.Header.Get("Authorization"),
			}}}, nil
		})

	svc := toolWorld(t, ts, integration.MCPServer{Headers: map[string]string{"Authorization": key}})

	tools, err := svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, "says [REDACTED]", tools[0].Description)

	res, err := svc.CallMCP(t.Context(), "docs", mcpclient.Call{Tool: "whoami", Arguments: json.RawMessage(`{}`)})
	require.NoError(t, err)
	require.NotNil(t, res.Tool)

	text := res.Tool.Content[0].(*mcp.TextContent).Text //nolint:forcetypeassert // test
	assert.Equal(t, "you sent [REDACTED]", text, "the server was sent the key, and its answer does not show it")
	assert.NotContains(t, text, "ctx7-secret")
}

// Scenario (#1819): while a hanging MCP server stalls one refresh, concurrent listings return the cached tools
// immediately instead of queueing on the lock; after the refresh times out, subsequent listings back off until the
// retry window elapses and recover once the server answers again.
func TestAHangingServerServesCachedToolsWhileRefreshingAndBacksOff(t *testing.T) {
	t.Parallel()

	var (
		hanging     atomic.Bool
		hangCalls   atomic.Int32
		hangEntered = make(chan struct{}, 4)
		release     = make(chan struct{})
	)

	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, &mcp.ServerOptions{
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = 0
		},
	})
	mcpSrv.AddTool(&mcp.Tool{Name: "query-docs", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv },
		&mcp.StreamableHTTPOptions{Stateless: true})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))

		var msg struct {
			Method string `json:"method"`
		}

		_ = json.Unmarshal(body, &msg)

		if hanging.Load() && msg.Method == "tools/list" {
			hangCalls.Add(1)
			select {
			case hangEntered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}

			return
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	base, ok := srv.Client().Transport.(*http.Transport)
	require.True(t, ok)

	w := newWorld(t)
	svc := integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32"))))
	t.Cleanup(svc.CloseMCP)

	_, err := svc.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{URL: srv.URL})
	require.NoError(t, err)

	// Warm the cache.
	tools, err := svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	require.Equal(t, []string{"docs__query-docs"}, names(tools))

	// Make the server hang on the next listing.
	hanging.Store(true)

	// Start one refresh that will block on the hanging server until its own deadline expires.
	refreshCtx, cancelRefresh := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancelRefresh()

	refreshDone := make(chan []integration.MCPTool, 1)
	go func() {
		got, gotErr := svc.MCPTools(refreshCtx, "docs")
		if gotErr == nil {
			refreshDone <- got
		} else {
			refreshDone <- nil
		}
	}()

	select {
	case <-hangEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh never reached the hanging server")
	}

	// While the refresh is stuck on the hanging server, a concurrent caller gets the cached list immediately without
	// hitting the server again.
	concurrentCtx, cancelConcurrent := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelConcurrent()

	got, err := svc.MCPTools(concurrentCtx, "docs")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs__query-docs"}, names(got))
	assert.Equal(t, int32(1), hangCalls.Load(), "concurrent caller must not start a second refresh")

	// Wait for the stalled refresh to time out and return the stale cached list.
	select {
	case refreshed := <-refreshDone:
		assert.Equal(t, []string{"docs__query-docs"}, names(refreshed))
	case <-time.After(5 * time.Second):
		t.Fatal("stalled refresh did not finish")
	}

	// During the backoff window, subsequent listings return the cached list immediately without hitting the server.
	got, err = svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs__query-docs"}, names(got))
	assert.Equal(t, int32(1), hangCalls.Load(), "listing during backoff must not hit the server")

	// Once the server recovers and the backoff window passes, listing refreshes and picks up new tools.
	hanging.Store(false)
	mcpSrv.AddTool(&mcp.Tool{Name: "after-recovery", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	w.clock.advance(6 * time.Second)

	got, err = svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	assert.Equal(t, []string{"docs__after-recovery", "docs__query-docs"}, names(got))
}

// Scenario (#1836): a transient relist failure (and the subsequent backoff window) keeps the last known server
// capabilities (resources, prompts) alongside the cached native tools instead of dropping them.
func TestTransientRelistFailureKeepsLastKnownCapabilities(t *testing.T) {
	t.Parallel()

	var failList atomic.Bool

	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, &mcp.ServerOptions{
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs = 0
		},
	})
	mcpSrv.AddTool(&mcp.Tool{Name: "query-docs", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	mcpSrv.AddResource(&mcp.Resource{URI: "docs://guide", Name: "guide"},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: "text/plain", Text: "guide"},
			}}, nil
		})
	mcpSrv.AddPrompt(&mcp.Prompt{Name: "example"},
		func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{}, nil
		})
	mcpSrv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if failList.Load() && method == "tools/list" {
				return nil, errors.New("transient relist failure")
			}

			return next(ctx, method, req)
		}
	})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv },
		&mcp.StreamableHTTPOptions{Stateless: true})
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)

	base, ok := srv.Client().Transport.(*http.Transport)
	require.True(t, ok)

	w := newWorld(t)
	svc := integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32"))))
	t.Cleanup(svc.CloseMCP)

	_, err := svc.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{URL: srv.URL})
	require.NoError(t, err)

	want := []string{
		"docs__query-docs",
		"docs__list_resources",
		"docs__read_resource",
		"docs__list_prompts",
		"docs__get_prompt",
	}

	// Warm the cache.
	got, err := svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	assert.ElementsMatch(t, want, names(got))

	// Trigger a transient relist failure; both native tools and capabilities must stay available.
	failList.Store(true)
	got, err = svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	assert.ElementsMatch(t, want, names(got), "transient relist failure must keep last known capabilities")

	// During the backoff window, cached capabilities must still be returned.
	got, err = svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	assert.ElementsMatch(t, want, names(got), "backoff window must keep last known capabilities")

	// After recovery and backoff expiry, relist succeeds again.
	failList.Store(false)
	w.clock.advance(6 * time.Second)
	got, err = svc.MCPTools(t.Context(), "docs")
	require.NoError(t, err)
	assert.ElementsMatch(t, want, names(got))
}
