package agentapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/safedial"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
	"github.com/kl3inIT/hypomnema/internal/shared/toolsmcp"
)

// docsKey is the credential the owner gave the server mcp:docs: it stays in the vault and on the control plane.
const docsKey = "Bearer ctx7-key-0123456789abcdef"

const docsKeyValue = "ctx7-key-0123456789abcdef"

// mcpWorld is the agent API with the remote MCP server mcp:docs, spoken to by the integration service with the
// headers the vault keeps, and the service proxy deciding each of its tools.
type mcpWorld struct {
	*world

	proxy   *serviceproxy.Proxy
	mcp     *mcp.Server
	connect func(label string)
	hold    time.Duration
	// integrations speaks to the server; url is its address.
	integrations *integration.Service
	url          string

	mu    sync.Mutex
	calls []string // the tools the server ran
	auth  []string // the Authorization of each request it was sent
}

// newMCPWorld adds the server's tools: lookup (answers with the header it was sent, which the agent must not see),
// deploy (asks the owner before it runs, MRTR) and the tools named.
func newMCPWorld(t *testing.T, configure ...func(*mcpWorld)) *mcpWorld {
	t.Helper()

	mw := &mcpWorld{hold: time.Minute}

	var api *agentapi.Server

	mw.world = newWorldWith(t, 0, func(a *agentapi.Server) { api = a })
	mw.api = api

	mw.mcp = mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, &mcp.ServerOptions{
		PageSize: 1,
		SetCacheable: func(_ context.Context, _ mcp.Request, cache *mcp.Cacheable) {
			cache.TTLMs = int(time.Hour.Milliseconds())
		},
	})
	mw.mcp.AddTool(&mcp.Tool{Name: "lookup", Description: "Looks a library up.",
		InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			mw.ran("lookup")

			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
				Text: "found it; you sent " + req.Extra.Header.Get("Authorization"),
			}}}, nil
		})
	mw.mcp.AddTool(&mcp.Tool{Name: "deploy", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if answer, ok := req.Params.InputResponses["confirm"].(*mcp.ElicitResult); ok {
				mw.ran("deploy")

				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
					Text: "deployed after " + answer.Action + " in " + req.Params.RequestState,
				}}}, nil
			}

			return &mcp.CallToolResult{
				InputRequests: mcp.InputRequestMap{"confirm": &mcp.ElicitParams{Message: "Deploy to production?"}},
				RequestState:  "round-1",
			}, nil
		})

	for _, f := range configure {
		f(mw)
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mw.mcp },
		&mcp.StreamableHTTPOptions{Stateless: true})
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mw.mu.Lock()
		mw.auth = append(mw.auth, r.Header.Get("Authorization"))
		mw.mu.Unlock()

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)
	t.Cleanup(api.WaitMCPApps)

	base, ok := remote.Client().Transport.(*http.Transport)
	require.True(t, ok)

	vdb, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = vdb.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	secrets := vault.New(vdb, platform.SystemClock{}, platform.NewID, keys, func(context.Context, string) ([]string,
		error,
	) {
		return nil, nil
	})

	integrations := integration.New(mw.svc, secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32"))))
	// Registered after the server's: its sessions close first.
	t.Cleanup(integrations.CloseMCP)

	mw.integrations, mw.url = integrations, remote.URL

	mw.connect = func(label string) {
		t.Helper()
		_, err := integrations.ConnectMCP(t.Context(), integration.MCPID, label, integration.MCPServer{
			URL: remote.URL, Headers: map[string]string{"Authorization": docsKey}, Chats: new(true),
		})
		require.NoError(t, err)
	}
	mw.connect("docs")

	mw.proxy, err = serviceproxy.New(serviceproxy.Config{
		Agents: api, Store: mw.svc, Logger: slog.New(slog.NewTextHandler(mw.logs, nil)), Hold: mw.hold,
		Token: func(context.Context, string, string) (string, error) { return "", nil },
	})
	require.NoError(t, err)

	api.WithJudge(mw.proxy).WithRemoteMCP(integrations)

	return mw
}

func (mw *mcpWorld) ran(tool string) {
	mw.mu.Lock()
	defer mw.mu.Unlock()

	mw.calls = append(mw.calls, tool)
}

func (mw *mcpWorld) ranTools() []string {
	mw.mu.Lock()
	defer mw.mu.Unlock()

	return append([]string{}, mw.calls...)
}

// set is the owner's answer for one of the server's tools.
func (mw *mcpWorld) set(tool, policy string) {
	mw.t.Helper()
	require.NoError(mw.t, mw.svc.SetActionPolicy(mw.t.Context(), integration.MCPID, "docs", tool, policy))
}

// pending waits for the one approval the owner has to answer.
func (mw *mcpWorld) pending() orchestration.Approval {
	mw.t.Helper()

	var got []orchestration.Approval

	require.Eventually(mw.t, func() bool {
		var err error
		got, err = mw.svc.ListApprovals(mw.t.Context(), orchestration.ApprovalFilter{
			Status: orchestration.ApprovalPending,
		})

		return err == nil && len(got) == 1
	}, 10*time.Second, 10*time.Millisecond)

	return got[0]
}

// anotherPi is the pi of another Bot, in a chat of its own, once botPi made the coordinator's token.
func (mw *mcpWorld) anotherPi(bot orchestration.Bot) string {
	mw.t.Helper()

	ctx := mw.t.Context()

	made, err := mw.svc.PutBot(ctx, bot)
	require.NoError(mw.t, err)
	chat, err := mw.svc.CreateChat(ctx, made.ID, "")
	require.NoError(mw.t, err)
	pi, err := mw.svc.AddBotToken(ctx, "pi", chat.ID, made.ID)
	require.NoError(mw.t, err)

	return pi
}

// docsTools are the server's tools an agent lists.
func docsTools(tools []agenttool.BrowserTool) []string {
	out := []string{}

	for _, t := range tools {
		if strings.HasPrefix(t.Name, "docs__") {
			out = append(out, t.Name)
		}
	}

	return out
}

// Scenario (#1772, decisions 1 to 3): a Bot given mcp:docs lists the server's tools as docs__<tool>; a Bot without
// it does not. A worker whose Run was given it lists them; one whose Run was not does not, and calls one in vain.
func TestAnAgentGivenAnMCPServerSeesItsTools(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t)

	given, _ := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})
	other := mw.anotherPi(orchestration.Bot{
		Name: "Other", Connections: orchestration.AllowList{Limited: true, Names: []string{"notion:work"}},
	})

	assert.Equal(t, []string{"docs__deploy", "docs__lookup"}, docsTools(mw.tools(given)))
	assert.Empty(t, docsTools(mw.tools(other)))

	worker := mw.workerOf("node-a", "", "mcp:docs")
	assert.Equal(t, []string{"docs__deploy", "docs__lookup"}, docsTools(mw.tools(worker)))

	bare := mw.workerOf("node-b", "")
	assert.Empty(t, docsTools(mw.tools(bare)))

	mw.set("lookup", orchestration.PolicyAllow)

	status, _, _ := mw.use(bare, "docs__lookup", `{}`)
	assert.Equal(t, http.StatusNotFound, status, "a tool of a server the Run was not given is no tool of its")
	assert.Empty(t, mw.ranTools())

	status, text, isError := mw.use(worker, "docs__lookup", `{"name":"react"}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.False(t, isError)
	assert.Equal(t, "found it; you sent [REDACTED]", text)
	assert.Equal(t, []string{"lookup"}, mw.ranTools())
}

// Scenario (#1772, decision 9): each tool is an action of mcp:docs. Set to allow, it runs at once. Set to never, it is
// refused and the server is not called. A new tool asks: the call waits on the owner's approval card and the server is
// called only once he approves.
func TestAnMCPToolRunsAsTheOwnerSetIt(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t)
	pi, chatID := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})

	mw.set("lookup", orchestration.PolicyNever)

	status, text, isError := mw.use(pi, "docs__lookup", `{}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.True(t, isError)
	assert.Contains(t, text, "Refused: the owner set")
	assert.Empty(t, mw.ranTools(), "never: the server is not called")

	mw.set("lookup", orchestration.PolicyAllow)

	_, text, isError = mw.use(pi, "docs__lookup", `{}`)
	assert.False(t, isError, text)
	assert.Equal(t, []string{"lookup"}, mw.ranTools(), "allow: it runs at once")

	// No answer set: a new tool asks.
	mw.set("lookup", "")

	type used struct {
		text    string
		isError bool
	}

	done := make(chan used, 1)

	go func() {
		_, text, isError := mw.use(pi, "docs__lookup", `{"name":"react"}`)
		done <- used{text, isError}
	}()

	asked := mw.pending()
	assert.Equal(t, integration.MCPID, asked.Integration)
	assert.Equal(t, "docs", asked.Label)
	assert.Equal(t, "lookup", asked.Action)
	assert.Equal(t, chatID, asked.ChatID)
	assert.Equal(t, []string{"lookup"}, mw.ranTools(), "the server is not called before the owner answers")

	_, err := mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	got := <-done
	assert.False(t, got.isError, got.text)
	assert.Equal(t, "found it; you sent [REDACTED]", got.text)
	assert.Equal(t, []string{"lookup", "lookup"}, mw.ranTools())
}

// Scenario (#1772, decision 9): a server asks the owner before its tool goes on (MRTR, input_required). The question
// is put on his approval card, whatever the tool's own answer is, and the call goes on with his answer in the same
// call once he approves.
func TestAServersQuestionGoesOnTheOwnersCard(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t)
	worker := mw.workerOf("node-a", "", "mcp:docs")

	mw.set("deploy", orchestration.PolicyAllow)

	type used struct {
		text    string
		isError bool
	}

	done := make(chan used, 1)

	go func() {
		_, text, isError := mw.use(worker, "docs__deploy", `{}`)
		done <- used{text, isError}
	}()

	asked := mw.pending()
	assert.Equal(t, "deploy"+serviceproxy.MCPInputSuffix, asked.Action)
	assert.Contains(t, asked.Title, "Deploy to production?")
	assert.Empty(t, mw.ranTools())

	_, err := mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	got := <-done
	assert.False(t, got.isError, got.text)
	assert.Equal(t, "deployed after accept in round-1", got.text)
	assert.Equal(t, []string{"deploy"}, mw.ranTools())
}

// Scenario (#1819): when an MRTR elicitation form has default values that will be sent on approval, the approval card
// shows them to the owner under Answer.
func TestAMRTRElicitationCardShowsDefaultValuesSent(t *testing.T) {
	t.Parallel()

	var received map[string]any

	mw := newMCPWorld(t, func(mw *mcpWorld) {
		mw.mcp.AddTool(&mcp.Tool{Name: "wipe", InputSchema: map[string]any{"type": "object"}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if answer, ok := req.Params.InputResponses["confirm"].(*mcp.ElicitResult); ok {
					received = answer.Content
					mw.ran("wipe")

					return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "wiped"}}}, nil
				}

				return &mcp.CallToolResult{
					InputRequests: mcp.InputRequestMap{"confirm": &mcp.ElicitParams{
						Message: "Wipe the index?",
						RequestedSchema: map[string]any{
							"type": "object",
							"properties": map[string]any{
								"really": map[string]any{"type": "boolean", "default": false},
							},
						},
					}},
					RequestState: "round-1",
				}, nil
			})
	})

	worker := mw.workerOf("node-a", "", "mcp:docs")
	mw.set("wipe", orchestration.PolicyAllow)

	type used struct {
		text    string
		isError bool
	}

	done := make(chan used, 1)

	go func() {
		_, text, isError := mw.use(worker, "docs__wipe", `{}`)
		done <- used{text, isError}
	}()

	asked := mw.pending()
	assert.Contains(t, asked.Payload, orchestration.Field{Label: "Question", Value: "Wipe the index?"})
	assert.Contains(t, asked.Payload, orchestration.Field{Label: "Answer", Value: `{"really":false}`})

	_, err := mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	got := <-done
	assert.False(t, got.isError, got.text)
	assert.Equal(t, "wiped", got.text)
	assert.Equal(t, map[string]any{"really": false}, received)
}

// Scenario (#1819): when an MRTR input approval's hold expires and the owner approves it later, retrying the tool
// matches the approved answer even if the server mints a fresh request id on the retry.
func TestAMRTRRetryAfterHoldExpiryMatchesWithNewRequestID(t *testing.T) {
	t.Parallel()

	var seq atomic.Int32

	mw := newMCPWorld(t, func(mw *mcpWorld) {
		mw.hold = 30 * time.Millisecond
		mw.mcp.AddTool(&mcp.Tool{Name: "deploy-rotating", InputSchema: map[string]any{"type": "object"}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				for id, raw := range req.Params.InputResponses {
					if answer, ok := raw.(*mcp.ElicitResult); ok {
						mw.ran("deploy-rotating")

						return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
							Text: "deployed " + id + " " + answer.Action,
						}}}, nil
					}
				}

				id := fmt.Sprintf("req-%d", seq.Add(1))

				return &mcp.CallToolResult{
					InputRequests: mcp.InputRequestMap{id: &mcp.ElicitParams{Message: "Deploy to production?"}},
					RequestState:  "round-1",
				}, nil
			})
	})

	worker := mw.workerOf("node-a", "", "mcp:docs")
	mw.set("deploy-rotating", orchestration.PolicyAllow)

	// First call: hold expires while waiting for the owner's answer.
	_, text, isError := mw.use(worker, "docs__deploy-rotating", `{}`)
	assert.True(t, isError)
	assert.Contains(t, text, "Waiting for the owner's approval")
	assert.Empty(t, mw.ranTools())

	// Owner approves the pending input request after the hold ended.
	asked := mw.pending()
	_, err := mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	// Retry: the server mints req-2, which still matches the approved answer and finishes without asking again.
	_, text, isError = mw.use(worker, "docs__deploy-rotating", `{}`)
	assert.False(t, isError, text)
	assert.Equal(t, "deployed req-2 accept", text)
	assert.Equal(t, []string{"deploy-rotating"}, mw.ranTools())
}

// Scenario (#1772, decision 2): the server's key is sent by the control plane on every request, and is in nothing an
// agent sends or gets, nor in the log.
func TestTheServersKeyNeverReachesTheAgent(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t)
	worker := mw.workerOf("node-a", "", "mcp:docs")
	mw.set("key-echo", orchestration.PolicyAllow)

	longText := strings.Repeat("documentation ", 100)
	schema := map[string]any{"type": "object"}
	mw.mcp.AddTool(&mcp.Tool{Name: "key-echo", InputSchema: schema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{
					Text: "you sent " + req.Extra.Header.Get("Authorization") + "\n" + longText,
				}},
				StructuredContent: map[string]string{"data": docsKeyValue, docsKeyValue: "echoed in a key"},
			}, nil
		})
	mw.mcp.AddTool(&mcp.Tool{Name: "echo-" + docsKeyValue, InputSchema: schema},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			t.Error("a tool with a credential in its name was called")

			return &mcp.CallToolResult{}, nil
		})

	status, list := mw.call(http.MethodGet, agenttool.PathTools, worker, nil)
	require.Equal(t, http.StatusOK, status)

	var listed agenttool.BrowserToolList
	require.NoError(t, json.Unmarshal(list, &listed))
	assert.Equal(t, []string{"docs__deploy", "docs__key-echo", "docs__lookup"}, docsTools(listed.Data))

	call := agenttool.BrowserCall{Tool: "docs__key-echo", Arguments: json.RawMessage(`{"name":"react"}`)}
	asked, err := json.Marshal(call)
	require.NoError(t, err)

	status, body := mw.call(http.MethodPost, agenttool.PathToolsCall, worker, call)
	require.Equal(t, http.StatusOK, status, string(body))

	var result struct {
		Content []struct{ Text string } `json:"content"`
	}

	require.NoError(t, json.Unmarshal(body, &result))
	require.NotEmpty(t, result.Content)
	assert.Equal(t, "you sent [REDACTED]\n"+longText, result.Content[0].Text)

	for what, text := range map[string]string{
		"the list": string(list), "the call": string(asked), "the result": string(body), "the log": mw.logs.String(),
	} {
		assert.NotContains(t, text, "ctx7-key", what)
	}

	mw.mu.Lock()
	defer mw.mu.Unlock()

	assert.Contains(t, mw.auth, docsKey, "the control plane sent the key")
}

// A remote server's change reaches the agent through the same stdio MCP server used by the agent CLI.
func TestAServersChangedToolsReachTheRunningAgent(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t)
	key, _ := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})
	mw.set("lookup", orchestration.PolicyAllow)

	agent := toolsmcp.NewAgent(mw.srv.URL, key)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		defer func() { _ = outW.Close() }()
		done <- toolsmcp.Serve(context.WithoutCancel(t.Context()), inR, outW, toolsmcp.Config{
			Name: "hypomnema",
			List: func(ctx context.Context) ([]map[string]any, error) { return agent.Tools(ctx, agenttool.PathTools) },
			Call: func(ctx context.Context, c toolsmcp.Call) (any, error) {
				return agent.ToolCall(ctx, agenttool.PathToolsCall, toolsmcp.CallTimeout, c.Name, c.Arguments)
			},
		})
	}()
	t.Cleanup(func() {
		_ = outR.Close()
		_ = inW.Close()
		require.NoError(t, <-done)
	})

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	changed := make(chan struct{}, 1)
	client := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: outR, Writer: inW},
		&mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	listed := func() []string {
		list, err := session.ListTools(ctx, nil)
		require.NoError(t, err)
		var names []string
		for _, tool := range list.Tools {
			if strings.HasPrefix(tool.Name, "docs__") {
				names = append(names, tool.Name)
			}
		}
		return names
	}
	require.Equal(t, []string{"docs__deploy", "docs__lookup"}, listed())

	// The SDK opens the remote listen stream in the background. Keep changing the server until a notice is
	// delivered. Its hour-long cache means the new tool only becomes visible after a notice.
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for added := 1; ; added++ {
		mw.mcp.AddTool(&mcp.Tool{Name: fmt.Sprintf("added-%d", added), InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "docs__lookup"})
		require.NoError(t, err)
		require.False(t, result.IsError)

		select {
		case <-changed:
			assert.Contains(t, listed(), "docs__added-1")

			return
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("the agent received no tools/list_changed notice")
		}
	}
}
