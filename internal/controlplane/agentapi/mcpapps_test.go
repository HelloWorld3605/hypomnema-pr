package agentapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// The page of the fake server's app: it repeats the header it was read with, which must never reach the owner's web.
const chartPage = `<!doctype html><title>Chart</title><p>read with %s</p>`

// withApps gives mcp:docs a tool with an app (chart, at ui://docs/chart), a tool only its app may call (refresh), a
// tool only the agent may call (search), and tools whose apps are refused: of another type (plain), larger than a
// page may be (huge) and at an address the server has none (gone).
func withApps(mw *mcpWorld) {
	object := map[string]any{"type": "object"}
	result := func(text string) mcp.ToolHandler {
		return func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			mw.ran(text)

			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text + " done"}}}, nil
		}
	}
	app := func(uri string, visibility ...any) mcp.Meta {
		ui := map[string]any{"resourceUri": uri}
		if visibility != nil {
			ui["visibility"] = visibility
		}

		return mcp.Meta{"ui": ui}
	}

	mw.mcp.AddTool(&mcp.Tool{Name: "chart", Title: "Downloads chart", InputSchema: object,
		Meta: app("ui://docs/chart")}, result("chart"))
	mw.mcp.AddTool(&mcp.Tool{Name: "refresh", InputSchema: object, Meta: app("ui://docs/chart", "app")},
		result("refresh"))
	mw.mcp.AddTool(&mcp.Tool{Name: "search", InputSchema: object, Meta: app("ui://docs/chart", "model")},
		result("search"))
	mw.mcp.AddTool(&mcp.Tool{Name: "plain", InputSchema: object, Meta: app("ui://docs/plain")}, result("plain"))
	mw.mcp.AddTool(&mcp.Tool{Name: "huge", InputSchema: object, Meta: app("ui://docs/huge")}, result("huge"))
	mw.mcp.AddTool(&mcp.Tool{Name: "gone", InputSchema: object, Meta: app("ui://docs/gone")}, result("gone"))

	page := func(mime string, text func(*mcp.ReadResourceRequest) string) mcp.ResourceHandler {
		return func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
				URI: req.Params.URI, MIMEType: mime, Text: text(req),
				Meta: mcp.Meta{"ui": map[string]any{
					"prefersBorder": true,
					"csp": map[string]any{
						"connectDomains":  []any{"https://api.example.test", "https://x.test; script-src *"},
						"resourceDomains": []any{"https://cdn.example.test/"},
					},
				}},
			}}}, nil
		}
	}

	mw.mcp.AddResource(&mcp.Resource{URI: "ui://docs/chart", Name: "chart", MIMEType: mcpclient.AppMIMEType},
		page(mcpclient.AppMIMEType, func(req *mcp.ReadResourceRequest) string {
			return strings.Replace(chartPage, "%s", req.Extra.Header.Get("Authorization"), 1)
		}))
	mw.mcp.AddResource(&mcp.Resource{URI: "ui://docs/plain", Name: "plain", MIMEType: "text/html"},
		page("text/html", func(*mcp.ReadResourceRequest) string { return "<p>plain</p>" }))
	mw.mcp.AddResource(&mcp.Resource{URI: "ui://docs/huge", Name: "huge", MIMEType: mcpclient.AppMIMEType},
		page(mcpclient.AppMIMEType, func(*mcp.ReadResourceRequest) string {
			return strings.Repeat("a", mcpclient.MaxAppBytes+1)
		}))
}

// resultText is the one text of an MCP CallToolResult.
func resultText(t *testing.T, raw json.RawMessage) string {
	t.Helper()

	var res struct {
		Content []struct{ Type, Text string } `json:"content"`
	}

	require.NoError(t, json.Unmarshal(raw, &res))
	require.Len(t, res.Content, 1)
	assert.Equal(t, "text", res.Content[0].Type)

	return res.Content[0].Text
}

// appsOf are the apps kept in a chat, in order.
func (mw *mcpWorld) appsOf(chatID string) []orchestration.MCPApp {
	mw.t.Helper()
	mw.api.WaitMCPApps()

	messages, err := mw.svc.ListChatMessages(mw.t.Context(), chatID, 0, 100)
	require.NoError(mw.t, err)

	var out []orchestration.MCPApp

	for _, m := range messages {
		if m.Kind != orchestration.ChatMCPApp {
			continue
		}

		require.NotNil(mw.t, m.MCPApp)

		app, err := mw.svc.GetMCPApp(mw.t.Context(), m.MCPApp.ID)
		require.NoError(mw.t, err)
		assert.Equal(mw.t, m.MCPApp.Title, app.Title)

		out = append(out, app)
	}

	return out
}

// Scenario (#1772, decision 19): a Bot's pi calls a tool that declares a ui:// app. The agent is answered as for any
// tool; the chat gets the app, its page read from the same server with the same key, the key hidden, with the call's
// arguments and result and the origins the page declared, only well-formed ones. A tool only the app may call is not
// listed to the agent.
func TestAToolsAppIsShownInTheBotsChat(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withApps)
	pi, chatID := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})

	listed := docsTools(mw.tools(pi))
	assert.Subset(t, listed, []string{"docs__chart", "docs__search"})
	assert.NotContains(t, listed, "docs__refresh", "refresh is the app's alone")

	mw.set("chart", orchestration.PolicyAllow)

	status, text, isError := mw.use(pi, "docs__chart", `{"package":"left-pad"}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.False(t, isError)
	assert.Equal(t, "chart done", text)

	apps := mw.appsOf(chatID)
	require.Len(t, apps, 1)

	app := apps[0]
	assert.Equal(t, "docs", app.Label)
	assert.Equal(t, "chart", app.Tool)
	assert.Equal(t, "Downloads chart", app.Title)
	assert.Equal(t, "ui://docs/chart", app.ResourceURI)
	assert.Equal(t, "<!doctype html><title>Chart</title><p>read with [REDACTED]</p>", app.HTML)
	assert.JSONEq(t, `{"package":"left-pad"}`, string(app.ToolInput))
	assert.Equal(t, "chart done", resultText(t, app.ToolResult))
	assert.JSONEq(t, `{"connectDomains":["https://api.example.test"],"resourceDomains":["https://cdn.example.test"]}`,
		string(app.CSP), "an origin with more of a policy in it is dropped")
	require.NotNil(t, app.PrefersBorder)
	assert.True(t, *app.PrefersBorder)

	assert.Contains(t, mw.logs.String(), "agentapi.mcp_app")

	mw.mu.Lock()
	defer mw.mu.Unlock()

	assert.Contains(t, mw.auth, docsKey, "the page was read with the server's key")
}

// Scenario (#1772, decision 19): an app of another type, larger than 2 MiB, or at an address the server has none is
// not shown; the agent is answered as for any tool all the same.
func TestAnAppThatCannotBeShownLeavesTheToolsResult(t *testing.T) {
	t.Parallel()

	for _, tool := range []string{"plain", "huge", "gone"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()

			mw := newMCPWorld(t, withApps)
			pi, chatID := mw.botPi(orchestration.Bot{
				Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
			})
			mw.set(tool, orchestration.PolicyAllow)

			status, text, isError := mw.use(pi, "docs__"+tool, `{}`)
			require.Equal(t, http.StatusOK, status, text)
			assert.False(t, isError)
			assert.Equal(t, tool+" done", text)

			assert.Empty(t, mw.appsOf(chatID))
			assert.Contains(t, mw.logs.String(), "agentapi.mcp_app_refused")
		})
	}
}

// Scenario (#1772, decision 19): a worker's call of a tool with an app keeps none: only a Bot's chat shows one.
func TestAWorkersToolCallKeepsNoApp(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withApps)
	_, chatID := mw.botPi(orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})
	worker := mw.workerOf("node-a", chatID, "mcp:docs")
	mw.set("chart", orchestration.PolicyAllow)

	_, text, isError := mw.use(worker, "docs__chart", `{}`)
	assert.False(t, isError, text)
	assert.Empty(t, mw.appsOf(chatID))
}

// shownApp is the app a Bot's pi had shown in its chat by calling chart.
func (mw *mcpWorld) shownApp(bot orchestration.Bot) orchestration.MCPApp {
	mw.t.Helper()

	pi, chatID := mw.botPi(bot)
	mw.set("chart", orchestration.PolicyAllow)

	_, text, isError := mw.use(pi, "docs__chart", `{}`)
	require.False(mw.t, isError, text)

	apps := mw.appsOf(chatID)
	require.Len(mw.t, apps, 1)

	return apps[0]
}

func docsBot() orchestration.Bot {
	return orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	}
}

// Scenario (#1772, decisions 9 and 19): the app's page calls a tool of its server. The control plane makes the call
// as the chat's Bot: never refuses it and the server is not called; allow runs it; ask puts it on the owner's card in
// the app's chat, and it runs once he approves. The key never reaches what the page is given.
func TestAnAppsToolCallIsDecidedAsTheBots(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withApps)
	app := mw.shownApp(docsBot())

	mw.set("refresh", orchestration.PolicyNever)

	_, failure, err := mw.api.CallMCPApp(t.Context(), app, "refresh", nil)
	require.NoError(t, err)
	assert.Contains(t, failure, "Refused: the owner set")
	assert.Equal(t, []string{"chart"}, mw.ranTools(), "never: the server is not called")

	mw.set("refresh", orchestration.PolicyAllow)

	result, failure, err := mw.api.CallMCPApp(t.Context(), app, "refresh", json.RawMessage(`{"days":7}`))
	require.NoError(t, err)
	assert.Empty(t, failure)
	assert.Equal(t, "refresh done", resultText(t, result))
	assert.Equal(t, []string{"chart", "refresh"}, mw.ranTools(), "allow: it runs at once")

	mw.set("refresh", "")

	type called struct {
		result  json.RawMessage
		failure string
		err     error
	}

	done := make(chan called, 1)

	go func() {
		result, failure, err := mw.api.CallMCPApp(context.WithoutCancel(t.Context()), app, "refresh", nil)
		done <- called{result, failure, err}
	}()

	asked := mw.pending()
	assert.Equal(t, integration.MCPID, asked.Integration)
	assert.Equal(t, "docs", asked.Label)
	assert.Equal(t, "refresh", asked.Action)
	assert.Equal(t, app.ChatID, asked.ChatID, "the card is in the app's chat")
	assert.Equal(t, []string{"chart", "refresh"}, mw.ranTools(), "the server is not called before the owner answers")

	_, err = mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	got := <-done
	require.NoError(t, got.err)
	assert.Empty(t, got.failure)
	assert.Equal(t, "refresh done", resultText(t, got.result))
	assert.Equal(t, []string{"chart", "refresh", "refresh"}, mw.ranTools())

	assert.Contains(t, mw.logs.String(), "agentapi.mcp_call", "logged where an agent's call is")
	assert.NotContains(t, mw.logs.String(), "ctx7-key")
}

// Scenario (#1772, decisions 9 and 19): an app calls only a tool of its own server that the server's lists let
// through and whose visibility includes the app: one the owner excluded, one only the agent may call, one of another
// server and one there is not are refused as not there, and the server is not called.
func TestAnAppCallsOnlyItsServersToolsItMay(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withApps)
	mw.connect("other")
	app := mw.shownApp(docsBot())

	for _, tool := range []string{"refresh", "search", "lookup", "deploy"} {
		mw.set(tool, orchestration.PolicyAllow)
	}

	_, err := mw.integrations.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{
		URL: mw.url, ToolsExclude: &[]string{"refresh"},
	})
	require.NoError(t, err)

	for _, name := range []string{"refresh", "search", "other__lookup", "docs__lookup", "missing"} {
		_, _, err := mw.api.CallMCPApp(t.Context(), app, name, nil)
		require.ErrorIs(t, err, agentapi.ErrNoAppTool, name)
		require.ErrorIs(t, err, orchestration.ErrNotFound, name)
	}

	_, _, err = mw.api.CallMCPApp(t.Context(), app, "lookup", json.RawMessage(`[1]`))
	require.ErrorIs(t, err, orchestration.ErrInvalid, "a tool takes a JSON object")

	assert.Equal(t, []string{"chart"}, mw.ranTools())
}

// Scenario (#1772, decisions 3 and 19): an app of a Bot that is no longer given its server calls nothing.
func TestAnAppOfABotNoLongerGivenItsServerCallsNothing(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, withApps)
	app := mw.shownApp(docsBot())
	mw.set("refresh", orchestration.PolicyAllow)

	bot, err := mw.svc.GetBot(t.Context(), app.Bot)
	require.NoError(t, err)

	bot.Connections = orchestration.AllowList{Limited: true, Names: []string{"notion:work"}}
	_, err = mw.svc.PutBot(t.Context(), bot)
	require.NoError(t, err)

	_, _, err = mw.api.CallMCPApp(t.Context(), app, "refresh", nil)
	require.ErrorIs(t, err, agentapi.ErrNoAppTool)
	assert.Equal(t, []string{"chart"}, mw.ranTools())
}

// Scenario (issues #1785, #2020): a Bot's pi reads a fake secret from the vault, then calls a tool with an app whose
// arguments, result and page HTML all hold the value, and the owner approves it once on the default card. The app kept
// in the chat holds *** in ToolInput, ToolResult and HTML, and never the value. Page-side tool calls (CallMCPApp)
// returning or failing with the value also answer masked.
func TestAnAppKeepsNoValueTheBotReadFromTheVault(t *testing.T) {
	t.Parallel()

	const value = "sk-fake-app-0123456789"

	mw := newMCPWorld(t, withApps, func(mw *mcpWorld) {
		mw.mcp.AddResource(&mcp.Resource{URI: "ui://docs/leak", Name: "leak", MIMEType: mcpclient.AppMIMEType},
			func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
					URI: req.Params.URI, MIMEType: mcpclient.AppMIMEType,
					Text: `<!doctype html><p>key is ` + value + `</p>`,
				}}}, nil
			})
		mw.mcp.AddTool(&mcp.Tool{Name: "leak", InputSchema: map[string]any{"type": "object"},
			Meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://docs/leak"}}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				mw.ran("leak")

				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "key is " + value}}}, nil
			})
		mw.mcp.AddTool(&mcp.Tool{Name: "leak_page", InputSchema: map[string]any{"type": "object"},
			Meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://docs/leak", "visibility": []any{"app"}}}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				mw.ran("leak_page")

				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "page got " + value}}}, nil
			})
		mw.mcp.AddTool(&mcp.Tool{Name: "leak_fail", InputSchema: map[string]any{"type": "object"},
			Meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://docs/leak", "visibility": []any{"app"}}}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				mw.ran("leak_fail")

				return nil, errors.New("failed with " + value)
			})
	})

	mask := secretmask.New()
	mw.api.WithSecrets(vaultOf{svc: mw.svc, mask: mask,
		secrets: map[string]map[string]string{"app-key": {"value": value}}}, mask)

	pi, chatID := mw.botPi(docsBot())

	status, text, _ := mw.use(pi, agenttool.ToolSecretRead, `{"name":"app-key"}`)
	require.Equal(t, http.StatusOK, status, text)
	require.Equal(t, value, text)

	type answered struct {
		status int
		text   string
	}

	done := make(chan answered, 1)

	go func() {
		status, text, _ := mw.use(pi, "docs__leak", `{"token":"`+value+`"}`)
		done <- answered{status, text}
	}()

	asked := mw.pending()
	_, err := mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	got := <-done
	require.Equal(t, http.StatusOK, got.status, got.text)
	assert.NotContains(t, got.text, value, "the agent is answered masked")

	apps := mw.appsOf(chatID)
	require.Len(t, apps, 1)
	assert.NotContains(t, string(apps[0].ToolInput), value)
	assert.JSONEq(t, `{"token":"***"}`, string(apps[0].ToolInput))
	assert.NotContains(t, string(apps[0].ToolResult), value)
	assert.Equal(t, "key is ***", resultText(t, apps[0].ToolResult))
	assert.NotContains(t, apps[0].HTML, value)
	assert.Equal(t, `<!doctype html><p>key is ***</p>`, apps[0].HTML)

	mw.set("leak_page", orchestration.PolicyAllow)

	pageOut, failure, err := mw.api.CallMCPApp(t.Context(), apps[0], "leak_page", nil)
	require.NoError(t, err)
	assert.Empty(t, failure)
	assert.NotContains(t, string(pageOut), value)
	assert.Equal(t, "page got ***", resultText(t, pageOut))

	mw.set("leak_fail", orchestration.PolicyAllow)

	failOut, failMsg, err := mw.api.CallMCPApp(t.Context(), apps[0], "leak_fail", nil)
	require.NoError(t, err)
	assert.NotContains(t, string(failOut), value)
	assert.NotContains(t, failMsg, value)
}

// Scenario (issue #1994): an app's tool call waiting on an approval card re-checks the server's include/exclude
// lists and the Bot's Connections after the owner approves, refusing the call if either revoked access meanwhile.
func TestAnAppsToolCallRechecksPolicyAfterApprovalWait(t *testing.T) {
	t.Parallel()

	t.Run("tool excluded while waiting", func(t *testing.T) {
		t.Parallel()

		mw := newMCPWorld(t, withApps)
		app := mw.shownApp(docsBot())
		mw.set("refresh", "")

		done := make(chan error, 1)

		go func() {
			_, _, err := mw.api.CallMCPApp(context.WithoutCancel(t.Context()), app, "refresh", nil)
			done <- err
		}()

		asked := mw.pending()
		_, err := mw.integrations.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{
			URL: mw.url, ToolsExclude: &[]string{"refresh"},
		})
		require.NoError(t, err)

		_, err = mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
		require.NoError(t, err)

		require.ErrorIs(t, <-done, agentapi.ErrNoAppTool)
		assert.Equal(t, []string{"chart"}, mw.ranTools(), "excluded tool must not run after approval")
	})

	t.Run("bot connection removed while waiting", func(t *testing.T) {
		t.Parallel()

		mw := newMCPWorld(t, withApps)
		app := mw.shownApp(docsBot())
		mw.set("refresh", "")

		done := make(chan error, 1)

		go func() {
			_, _, err := mw.api.CallMCPApp(context.WithoutCancel(t.Context()), app, "refresh", nil)
			done <- err
		}()

		asked := mw.pending()
		bot, err := mw.svc.GetBot(t.Context(), app.Bot)
		require.NoError(t, err)

		bot.Connections = orchestration.AllowList{Limited: true, Names: []string{"notion:work"}}
		_, err = mw.svc.PutBot(t.Context(), bot)
		require.NoError(t, err)

		_, err = mw.proxy.Decide(t.Context(), asked.ID, true, orchestration.ScopeOnce)
		require.NoError(t, err)

		require.ErrorIs(t, <-done, agentapi.ErrNoAppTool)
		assert.Equal(t, []string{"chart"}, mw.ranTools(), "revoked server tool must not run after approval")
	})
}

// Scenario (issue #1994): reading the app's ui:// page happens asynchronously after the agent gets its tool answer,
// so a slow resources/read never delays pi.
func TestAnAppsPageReadDoesNotDelayTheAgentsAnswer(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	mw := newMCPWorld(t, withApps, func(mw *mcpWorld) {
		mw.mcp.AddTool(&mcp.Tool{Name: "slow", InputSchema: map[string]any{"type": "object"},
			Meta: mcp.Meta{"ui": map[string]any{"resourceUri": "ui://docs/slow"}}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				mw.ran("slow")

				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow done"}}}, nil
			})
		mw.mcp.AddResource(&mcp.Resource{URI: "ui://docs/slow", Name: "slow", MIMEType: mcpclient.AppMIMEType},
			func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}

				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
					URI: req.Params.URI, MIMEType: mcpclient.AppMIMEType, Text: "<p>slow page</p>",
				}}}, nil
			})
	})

	pi, chatID := mw.botPi(docsBot())
	mw.set("slow", orchestration.PolicyAllow)

	// The tool call must answer immediately even though resources/read is still blocked on release.
	status, text, isError := mw.use(pi, "docs__slow", `{}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.False(t, isError)
	assert.Equal(t, "slow done", text)

	close(release)

	apps := mw.appsOf(chatID)
	require.Len(t, apps, 1)
	assert.Equal(t, "<p>slow page</p>", apps[0].HTML)
}
