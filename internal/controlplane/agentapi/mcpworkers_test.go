package agentapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario (issue #1772, PR 9; owner, 2026-12-04): the owner gives mcp:docs to every worker. A worker of a Run that
// names no Connection lists its tools, and each keeps the answer the owner set: one set to never is refused without
// calling the server, one set to allow runs. Once he turns the switch off, the next worker is given none of them.
func TestAServerOnForWorkersReachesAWorkerWithItsAnswersKept(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t)
	ctx := t.Context()

	_, err := mw.integrations.SetWorkers(ctx, integration.MCPID, "docs", true)
	require.NoError(t, err)

	worker := mw.workerOf("node-a", "")
	assert.Equal(t, []string{"docs__deploy", "docs__lookup"}, docsTools(mw.tools(worker)))

	mw.set("lookup", orchestration.PolicyNever)

	status, text, isError := mw.use(worker, "docs__lookup", `{}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.True(t, isError)
	assert.Contains(t, text, "Refused: the owner set")
	assert.Empty(t, mw.ranTools(), "never: the server is not called")

	mw.set("lookup", orchestration.PolicyAllow)

	_, text, isError = mw.use(worker, "docs__lookup", `{}`)
	assert.False(t, isError, text)
	assert.Equal(t, []string{"lookup"}, mw.ranTools(), "allow: it runs at once")

	_, err = mw.integrations.SetWorkers(ctx, integration.MCPID, "docs", false)
	require.NoError(t, err)

	next := mw.workerOf("node-b", "")
	assert.Empty(t, docsTools(mw.tools(next)), "a switch turned off reaches no later Dispatch")

	_, err = mw.integrations.SetWorkers(ctx, "notion", "work", true)
	require.Error(t, err, "no other kind of Connection has the switch")
}

// context7Tools adds the two tools of Context7 to the world's server, which answer with nothing.
func context7Tools(mw *mcpWorld) {
	for _, name := range []string{"resolve-library-id", "query-docs"} {
		mw.mcp.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
}

// Scenario (issue #1772, PR 9): the "Tools" block of a Bot given Context7's server, on for chats with both its tools,
// has Context7's line, with the tools named as it calls them; so has a worker's when the server is on for workers.
// It has none when the Bot is not given the server, when the server is off for chats, or when one of its tools is
// excluded.
func TestTheContext7LineIsShownOnlyToAnAgentWithItsTools(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, context7Tools)
	ctx := t.Context()

	const line = "- Context7: For a library's API, configuration or version, resolve the id first " +
		"(docs__resolve-library-id), then query with the whole question (docs__query-docs).\n"

	given, err := mw.svc.PutBot(ctx, orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})
	require.NoError(t, err)

	other, err := mw.svc.PutBot(ctx, orchestration.Bot{
		Name: "Other", Connections: orchestration.AllowList{Limited: true, Names: []string{"notion:work"}},
	})
	require.NoError(t, err)

	guide := func(bot orchestration.Bot) string {
		t.Helper()

		return agenttool.ToolGuide(mw.api.BotTools(ctx, bot))
	}

	assert.Contains(t, guide(given), line)
	assert.NotContains(t, guide(other), "Context7", "the Connection is not the Bot's")

	_, err = mw.integrations.SetWorkers(ctx, integration.MCPID, "docs", true)
	require.NoError(t, err)

	worker := mw.workerOf("node-a", "")
	session, err := mw.svc.AgentSessionOf(ctx, worker)
	require.NoError(t, err)
	assert.Contains(t, agenttool.ToolGuide(mw.api.WorkerTools(ctx, session.DispatchID, worker)), line)

	_, err = mw.integrations.SetChats(ctx, integration.MCPID, "docs", false)
	require.NoError(t, err)
	assert.NotContains(t, guide(given), "Context7", "off for chats")

	_, err = mw.integrations.SetChats(ctx, integration.MCPID, "docs", true)
	require.NoError(t, err)

	excluded := []string{"query-docs"}
	_, err = mw.integrations.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: mw.url, ToolsExclude: &excluded,
	})
	require.NoError(t, err)

	block := guide(given)
	assert.NotContains(t, block, "Context7", "one of its tools is excluded")
	assert.NotContains(t, block, "docs__query-docs")
}

// Scenario (review of PR #2024): the owner sets Context7's query-docs to never. The Bot still has both tools, but
// one is refused at every call, so its "Tools" block has no Context7 line telling it to call that tool; the line
// comes back once the owner lets the tool ask again.
func TestReviewPR2024GuideOmitsNeverAction(t *testing.T) {
	t.Parallel()

	mw := newMCPWorld(t, context7Tools)
	ctx := t.Context()

	bot, err := mw.svc.PutBot(ctx, orchestration.Bot{
		Name: "Docs", Connections: orchestration.AllowList{Limited: true, Names: []string{"mcp:docs"}},
	})
	require.NoError(t, err)

	pi, _ := mw.botPi(bot)

	mw.set("query-docs", orchestration.PolicyNever)

	status, text, isError := mw.use(pi, "docs__query-docs", `{}`)
	require.Equal(t, http.StatusOK, status, text)
	require.True(t, isError)
	require.Contains(t, text, "Refused: the owner set")

	assert.NotContains(t, agenttool.ToolGuide(mw.api.BotTools(ctx, bot)), "Context7", "query-docs is set to never")

	mw.set("query-docs", orchestration.PolicyAsk)
	assert.Contains(t, agenttool.ToolGuide(mw.api.BotTools(ctx, bot)), "Context7", "ask still lets it run")
}
