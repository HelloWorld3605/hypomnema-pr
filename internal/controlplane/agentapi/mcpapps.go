package agentapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// MCP Apps (issue #1772, decision 19; MCP Apps, io.modelcontextprotocol/ui, specification/2026-01-26/apps.mdx of
// modelcontextprotocol/ext-apps). A tool of a remote server that declares a ui:// page is shown with that page in the
// chat of the Bot whose pi called it: the control plane reads the page from the same server with the same credential
// once the call ran, and keeps it with the call's arguments and result (orchestration.KeepMCPApp). The agent is
// answered as for any tool; a page that cannot be shown changes nothing of that. The page, in the owner's web chat,
// may call its server's tools; each call is made here, by the control plane, as the chat's Bot, and decided as the
// Bot's pi's own call is: the owner's allow, ask or never for the tool, his card for the server's questions, the
// Bot's Connections and the server's include and exclude lists (CallMCPApp). The page never holds a credential.

// mcpAppReadTimeout bounds the asynchronous resources/read of an MCP App page after the tool answered pi (issue #1994).
const mcpAppReadTimeout = 10 * time.Second

// keepMCPApp keeps the app of a tool a Bot's pi called in its chat. What refuses it (another type of resource, a
// page too large, none at the address) is logged, with the origins the page declared, as the spec asks hosts to
// keep its policy for review (apps.mdx "Host Behavior": Audit Trail).
func (s *Server) keepMCPApp(ctx context.Context, a agent, label string, tool integration.MCPTool, arguments []byte,
	res *mcp.CallToolResult,
) {
	connection := orchestration.Use(integration.MCPID, label)

	page, err := s.remote.ReadMCPApp(ctx, label, tool.App)
	if err != nil {
		s.logger.WarnContext(ctx, "an MCP server's app was not shown", slog.String("event", "agentapi.mcp_app_refused"),
			slog.String("connection", connection), slog.String("tool", tool.Tool), slog.String("error", err.Error()))

		return
	}

	csp, _ := json.Marshal(page.CSP) //nolint:errchkjson // lists of strings always encode
	result, err := json.Marshal(res) //nolint:musttag // the SDK's type, with its own JSON names
	if err != nil {
		return
	}

	// What the chat keeps is masked as what the agent is answered is: the app holds the call's arguments, result and
	// page HTML for good, and the owner's web reads them back (issues #1785, #2020).
	arguments, result = s.mask.JSON(arguments), s.mask.JSON(result)
	html := s.mask.String(page.HTML)

	title := tool.Title
	if title == "" {
		title = tool.Tool
	}

	app, err := s.store.KeepMCPApp(ctx, orchestration.NewMCPApp{
		ChatID: a.chatID, Bot: a.bot, Label: label, Tool: tool.Tool, Title: title, ResourceURI: tool.App,
		HTML: html, CSP: csp, PrefersBorder: page.PrefersBorder, ToolInput: arguments, ToolResult: result,
	})
	if err != nil {
		s.logger.WarnContext(ctx, "an MCP server's app was not kept", slog.String("event", "agentapi.mcp_app_refused"),
			slog.String("connection", connection), slog.String("tool", tool.Tool), slog.String("error", err.Error()))

		return
	}

	s.logger.InfoContext(ctx, "an MCP server's app is shown", slog.String("event", "agentapi.mcp_app"),
		slog.String("agent", a.name), slog.String("connection", connection), slog.String("tool", tool.Tool),
		slog.String("app", app.ID), slog.String("csp", string(csp)))
}

// ErrNoAppTool is an app's call of a tool its server does not let it call: none of that name, one of another
// server, one the Connection's include and exclude lists leave out, or one whose visibility leaves out the app.
// It is a not found: the page is told no such tool is there for it.
var ErrNoAppTool = fmt.Errorf("%w: this app may not call that tool", orchestration.ErrNotFound)

// CallMCPApp runs a tool of an app's server for the page the owner has open in the app's chat (the page's
// tools/call, apps.mdx "Standard MCP Messages"): the tool's result as its server gave it, credentials hidden, or what
// the page is told when it did not run (a refusal, the server's error). The call is the chat's Bot's, as its pi's
// would be: only a tool of the app's own server that the Bot may use now and the app may call, decided by the
// owner's answer for it on the same card (issue #1772, decision 9), and logged where an agent's call is.
func (s *Server) CallMCPApp(ctx context.Context, app orchestration.MCPApp, name string, arguments json.RawMessage,
) (json.RawMessage, string, error) {
	if s.remote == nil {
		return nil, "", fmt.Errorf("%w: no MCP server is wired", orchestration.ErrUnavailable)
	}

	bot, err := s.store.GetBot(ctx, app.Bot)
	if err != nil {
		return nil, "", err
	}

	readRun, err := s.store.ReadRun(ctx, app.ChatID)
	if err != nil {
		return nil, "", err
	}

	a := agent{
		name: fmt.Sprintf("mcp app %s in chat %s", app.ID, app.ChatID), coordinator: true, chatID: app.ChatID,
		bot: app.Bot, key: "b-" + app.ChatID, may: s.botMay(ctx, bot, app.ChatID, false), readRun: readRun,
		ownerReadOnly: bot.ReadsOwnerAccountsOnly(), offered: bot.MayUse, botSwitches: bot.ToolSwitches(), botRow: bot,
	}

	// The page names a tool by its server's own name: one of another server's has its label before a __, which no
	// tool of this server is listed as.
	wanted := func(t integration.MCPTool) bool {
		return t.Tool == name && t.ForApp()
	}

	tool, ok, err := s.mcpToolOf(ctx, a, app.Label, wanted)
	if err != nil {
		return nil, "", err
	}

	if !ok {
		return nil, "", fmt.Errorf("%w: %q", ErrNoAppTool, name)
	}

	if len(strings.TrimSpace(string(arguments))) == 0 {
		arguments = json.RawMessage(`{}`)
	}

	var object map[string]any
	if json.Unmarshal(arguments, &object) != nil || object == nil {
		return nil, "", fmt.Errorf("%w: a tool takes a JSON object of its arguments", orchestration.ErrInvalid)
	}

	canonical, _ := json.Marshal(object) //nolint:errchkjson // a decoded JSON object always encodes

	res, failure, err := s.runMCP(ctx, a, nil, app.Label, tool, wanted, canonical)
	if err != nil || failure != "" {
		return nil, s.mask.String(failure), err
	}

	out, err := json.Marshal(res) //nolint:musttag // the SDK's type, with its own JSON names
	if err != nil {
		return nil, "", err
	}

	return s.mask.JSON(out), "", nil
}
