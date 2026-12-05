package agentapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// The tools of the remote MCP servers (issue #1772, decisions 2, 3 and 9): a server's tools join the agent's list as
// <label>__<tool> for an agent given its Connection mcp:<label>, the same way every Connection reaches each agent kind
// (a Bot by its list and the owner's switch for chats, a worker by its Run, the owner all), as Omnigent's gateway
// lists a service's tools to every harness (mcp_gateway.py, bridge.py:421-440) and Onyx Craft gives a sandbox the
// servers of its user (sandbox/base.py:277-280). A call goes out from the control plane with the credential the vault
// keeps (integration.Service.CallMCP), never from the agent, as Coder's chat loop and Onyx's MCP tool call a server.
// Each tool is an action of its Connection, decided as the service proxy decides a request: allow, ask on the owner's
// approval card, or never; a new tool asks (serviceproxy.MCPAction). A server's request for input during a call
// (MRTR) is asked on the same card, and the call goes on with the answer, as go-sdk's client middleware answers it
// and calls again (mcp/mrtr.go), at most as many rounds as it allows (maxMultiRoundTripRetries).

// maxInputRounds is how many times a call may be asked for input before it is given up: go-sdk's own bound
// (mcp/mrtr.go, maxMultiRoundTripRetries).
const maxInputRounds = 10

// maxArgumentsShown is how much of a call's arguments the owner's approval card shows.
const maxArgumentsShown = 4000

// RemoteMCP is the remote MCP servers' tools the control plane calls for agents (integration.Service).
type RemoteMCP interface {
	MCPTools(ctx context.Context, label string) ([]integration.MCPTool, error)
	CallMCP(ctx context.Context, label string, call mcpclient.Call) (mcpclient.Result, error)
	// ReadMCPApp reads the page of a tool's app from its server (issue #1772, decision 19).
	ReadMCPApp(ctx context.Context, label, uri string) (mcpclient.App, error)
}

// WithRemoteMCP gives agents the tools of the remote MCP servers their Connections name; without it, none.
func (s *Server) WithRemoteMCP(m RemoteMCP) *Server {
	s.remote = m

	return s
}

// isMCPTool says whether a tool's name is a remote server's: <label>__<tool>, no tool of Hypomnema's own.
func isMCPTool(tool string) bool {
	_, ok := integration.MCPToolLabel(tool)

	return ok && !slices.Contains(agenttool.ToolNames(), tool) && !slices.Contains(agenttool.BrowserTools, tool)
}

// mcpLabels are the servers whose tools an agent is listed: the Connections mcp:<label> it is offered.
func (s *Server) mcpLabels(ctx context.Context, a agent) ([]string, error) {
	if s.remote == nil || !a.hasAgentTools() || a.readRun {
		return nil, nil
	}

	offered, err := s.offeredTo(ctx, a, integration.MCPID)
	if err != nil {
		return nil, err
	}

	labels := make([]string, 0, len(offered))
	for _, c := range offered {
		labels = append(labels, c.Label)
	}

	slices.Sort(labels)

	return labels, nil
}

// mcpToolList is the tools of the servers an agent is given. A server that cannot be read takes none of the agent's
// other tools away.
func (s *Server) mcpToolList(ctx context.Context, a agent) []agenttool.BrowserTool {
	var out []agenttool.BrowserTool

	s.eachMCPTool(ctx, a, func(_ string, t integration.MCPTool) {
		out = append(out, agenttool.BrowserTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
	})

	return out
}

// mcpGuideTools are the names of the servers' tools the "Tools" block counts for an agent: those it lists, less the
// ones the owner set to never, which are refused at every call (serviceproxy's answerOf), so a line never tells the
// agent to call one (review of PR #2024). A tool that asks still runs once he approves, and is counted.
func (s *Server) mcpGuideTools(ctx context.Context, a agent) []string {
	var out []string

	// The answers of each server, read once; nil for one that could not be read, whose tools are not counted, since
	// which of them are refused is not known.
	policies := map[string]map[string]string{}

	s.eachMCPTool(ctx, a, func(label string, t integration.MCPTool) {
		set, read := policies[label]
		if !read {
			var err error

			if set, err = s.store.ActionPolicies(ctx, integration.MCPID, label); err != nil {
				s.logger.WarnContext(ctx, "an MCP server's answers could not be read",
					slog.String("event", "agentapi.mcp_policies_failed"),
					slog.String("connection", orchestration.Use(integration.MCPID, label)),
					slog.String("error", err.Error()))

				set = nil
			}

			policies[label] = set
		}

		if set != nil && set[t.Tool] != orchestration.PolicyNever {
			out = append(out, t.Name)
		}
	})

	return out
}

// eachMCPTool calls each with each tool for the model of the servers an agent is given, and its server's label.
func (s *Server) eachMCPTool(ctx context.Context, a agent, each func(label string, t integration.MCPTool)) {
	labels, err := s.mcpLabels(ctx, a)
	if err != nil {
		s.logger.WarnContext(ctx, "the MCP servers of an agent could not be read",
			slog.String("event", "agentapi.mcp_failed"), slog.String("error", err.Error()))

		return
	}

	for _, label := range labels {
		tools, err := s.remote.MCPTools(ctx, label)
		if err != nil {
			s.logger.WarnContext(ctx, "an MCP server's tools could not be listed",
				slog.String("event", "agentapi.mcp_tools_failed"),
				slog.String("connection", orchestration.Use(integration.MCPID, label)),
				slog.String("error", err.Error()))

			continue
		}

		for _, t := range tools {
			// A tool for the app only is never an agent's (apps.mdx "Visibility").
			if t.ForModel() {
				each(label, t)
			}
		}
	}
}

// mcpCall runs a remote server's tool for an agent that may use its server now, once the owner's answer for the tool
// lets it, and answers each of the server's requests for input on the owner's card. A tool that declares an app is
// shown with it in a Bot's chat (issue #1772, decision 19); the agent is answered the same either way.
func (s *Server) mcpCall(w http.ResponseWriter, r *http.Request, a agent, asked agenttool.BrowserCall) {
	ctx := r.Context()
	label, _ := integration.MCPToolLabel(asked.Tool)

	wanted := func(t integration.MCPTool) bool {
		return t.Name == asked.Tool && t.ForModel()
	}

	tool, ok, err := s.mcpToolOf(ctx, a, label, wanted)
	if err != nil {
		s.fail(w, r, err)

		return
	}

	if !ok {
		refuse(w, http.StatusNotFound, "this agent has no tool "+asked.Tool)

		return
	}

	arguments := orEmpty(asked.Arguments)

	var object map[string]any
	if json.Unmarshal(arguments, &object) != nil || object == nil {
		answerTool(w, asked.Tool+" takes a JSON object of its arguments", true)

		return
	}

	// The owner's approval and a server's own call timeout (up to five minutes) take longer than the server's write
	// timeout, within their own bounds, as a send does (messagingCall).
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	canonical, _ := json.Marshal(object) //nolint:errchkjson // a decoded JSON object always encodes

	res, failure, err := s.runMCP(ctx, a, r, label, tool, wanted, canonical)
	if err != nil {
		s.answerErr(w, r, err)

		return
	}

	if failure != "" {
		answerTool(w, failure, true)

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	answer(w, res)

	if tool.App != "" && a.isBotPi() {
		// Read the app page asynchronously after answering pi so a slow resources/read never delays the agent
		// (issue #1994), bounded by its own short timeout.
		s.appReads.Add(1)

		go func() {
			defer s.appReads.Done()

			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpAppReadTimeout)
			defer cancel()

			s.keepMCPApp(readCtx, a, label, tool, canonical, res)
		}()
	}
}

// runMCP calls a server's tool for an agent once the owner's answer for it lets it, answering each of the server's
// requests for input on the owner's card: the tool's result, or what the agent is told when it did not run or
// failed (a refusal, the server's error), or an error of the control plane. opened is the agent's request, whose
// credential the service proxy reads again after a wait; nil for an app's call, made by the control plane.
func (s *Server) runMCP(ctx context.Context, a agent, opened *http.Request, label string, tool integration.MCPTool,
	wanted func(integration.MCPTool) bool, canonical []byte,
) (*mcp.CallToolResult, string, error) {
	if s.judge == nil {
		return nil, "the tools of MCP servers are not set up on this control plane", nil
	}

	hash := sha256.Sum256([]byte(strings.Join([]string{label, tool.Tool, string(canonical)}, "\x00")))

	if refusal, err := s.judgeMCP(ctx, opened, a, serviceproxy.Act{
		Integration: integration.MCPID, Label: label, Action: tool.Tool, Subject: label,
		Fields: []orchestration.Field{
			{Label: "Server", Value: orchestration.Use(integration.MCPID, label)},
			{Label: "Tool", Value: tool.Tool},
			{Label: "Arguments", Value: shown(canonical)},
		},
		Hash: hex.EncodeToString(hash[:]),
	}); err != nil || refusal != "" {
		return nil, refusal, err
	}

	// Re-check Bot Connections and server include/exclude lists after any approval wait (issue #1994).
	if a.bot != "" {
		bot, err := s.store.GetBot(ctx, a.bot)
		if err != nil {
			return nil, "", err
		}

		a.may = s.botMay(ctx, bot, a.chatID, a.readRun)
		a.offered = bot.MayUse
		a.botRow = bot
	}

	if opened != nil {
		may, err := s.May(ctx, opened, integration.MCPID, label)
		if err != nil {
			return nil, "", err
		}

		if !may {
			return nil, "Refused: this agent may no longer use " + orchestration.Use(integration.MCPID, label), nil
		}
	}

	if wanted != nil {
		if _, ok, err := s.mcpToolOf(ctx, a, label, wanted); err != nil {
			return nil, "", err
		} else if !ok {
			if opened == nil {
				return nil, "", fmt.Errorf("%w: %q", ErrNoAppTool, tool.Tool)
			}

			return nil, "Refused: this agent may no longer use " + tool.Name, nil
		}
	}

	// Which agent used which server's tool, and never its arguments or what it answered.
	s.logger.InfoContext(ctx, "an agent used an MCP server's tool", slog.String("event", "agentapi.mcp_call"),
		slog.String("agent", a.name), slog.String("connection", orchestration.Use(integration.MCPID, label)),
		slog.String("tool", tool.Tool))

	call := mcpclient.Call{Tool: tool.Tool, Operation: tool.Operation, Arguments: canonical}

	for round := 0; ; round++ {
		res, err := s.remote.CallMCP(ctx, label, call)
		if len(res.SkillDiagnostics) > 0 {
			s.logger.WarnContext(ctx, "MCP skills were dropped",
				slog.String("event", "agentapi.mcp_skills_dropped"),
				slog.String("connection", orchestration.Use(integration.MCPID, label)),
				slog.Any("reasons", res.SkillDiagnostics))
		}

		if err != nil {
			// The client's error holds no value of the server's headers (mcpclient's redaction).
			s.logger.WarnContext(ctx, "an MCP server's tool could not be called",
				slog.String("event", "agentapi.mcp_call_failed"),
				slog.String("connection", orchestration.Use(integration.MCPID, label)),
				slog.String("tool", tool.Tool), slog.String("error", err.Error()))

			return nil, err.Error(), nil
		}

		if res.Input == nil {
			return res.Tool, "", nil
		}

		if round == maxInputRounds {
			return nil, fmt.Sprintf("%s asked for input %d times and was given up on; it did not finish",
				tool.Tool, maxInputRounds), nil
		}

		answers, refusal, err := s.mcpInput(ctx, opened, a, label, tool.Tool, canonical, res.Input)
		if err != nil || refusal != "" {
			return nil, refusal, err
		}

		call.Answers, call.State = answers, res.Input.State
	}
}

// mcpToolOf is the tool of the server mcp:<label> that is wanted, when the agent may use that server now.
func (s *Server) mcpToolOf(ctx context.Context, a agent, label string, wanted func(integration.MCPTool) bool,
) (integration.MCPTool, bool, error) {
	if s.remote == nil || !a.hasAgentTools() {
		return integration.MCPTool{}, false, nil
	}

	// Read again at each call: a server taken back since the list is refused.
	allowed, err := s.allowed(ctx, a, integration.MCPID)
	if err != nil {
		return integration.MCPTool{}, false, err
	}

	if !slices.ContainsFunc(allowed, func(c orchestration.Connection) bool { return c.Label == label }) {
		return integration.MCPTool{}, false, nil
	}

	tools, err := s.remote.MCPTools(ctx, label)
	if err != nil {
		return integration.MCPTool{}, false, err
	}

	i := slices.IndexFunc(tools, wanted)
	if i < 0 {
		return integration.MCPTool{}, false, nil
	}

	return tools[i], true, nil
}

// judgeMCP decides an act of a server's Connection for the agent: a refusal the agent is told, or nothing when it
// may be done now.
func (s *Server) judgeMCP(ctx context.Context, opened *http.Request, a agent, act serviceproxy.Act) (string, error) {
	act.Caller, act.ChatID, act.Opened = a.proxyCaller(), a.chatID, opened

	err := s.judge.Judge(ctx, act)

	var refused *serviceproxy.RefusedError
	if errors.As(err, &refused) {
		return refused.Message, nil
	}

	return "", err
}

// mcpInput asks the owner what a server asks before its tool goes on, on his approval card, and gives the answers it
// is called again with: an elicitation accepted, with the defaults its form names. What an approval cannot answer is
// refused: Sampling and Roots, which no client of Hypomnema's offers (deprecated in 2026-07-28, SEP-2577), and a form
// that asks a field with no default.
func (s *Server) mcpInput(ctx context.Context, opened *http.Request, a agent, label, tool string, arguments []byte,
	input *mcpclient.InputRequired,
) (mcp.InputResponseMap, string, error) {
	answers := mcp.InputResponseMap{}

	type item struct {
		message string
		url     string
		answer  []byte
	}

	items := make([]item, 0, len(input.Requests))

	for _, id := range slices.Sorted(maps.Keys(input.Requests)) {
		q := input.Requests[id]

		if q.Kind != mcpclient.InputElicit {
			return nil, fmt.Sprintf("%s asked for %s, which Hypomnema does not offer to an MCP server; it was not "+
				"run", tool, q.Kind), nil
		}

		content, missing := defaults(q.Schema)
		if len(missing) > 0 {
			return nil, fmt.Sprintf("%s asks %q and wants %s, which an approval cannot give; it was not run", tool,
				q.Message, strings.Join(missing, ", ")), nil
		}

		var encoded []byte
		if len(content) > 0 {
			encoded, _ = json.Marshal(content) //nolint:errchkjson // decoded JSON values always encode
		}

		answers[id] = &mcp.ElicitResult{Action: "accept", Content: content}
		items = append(items, item{message: q.Message, url: q.URL, answer: encoded})
	}

	// Order by what the owner sees, not by the server's per-request id, so a retry after a hold expires matches the
	// approved answer even when the server mints a new request id.
	slices.SortFunc(items, func(a, b item) int {
		if c := strings.Compare(a.message, b.message); c != 0 {
			return c
		}

		if c := strings.Compare(a.url, b.url); c != 0 {
			return c
		}

		return strings.Compare(string(a.answer), string(b.answer))
	})

	var fields []orchestration.Field

	parts := []string{label, tool, string(arguments)}

	for _, it := range items {
		fields = append(fields, orchestration.Field{Label: "Question", Value: it.message})
		if it.url != "" {
			fields = append(fields, orchestration.Field{Label: "Page to open", Value: it.url})
		}

		if len(it.answer) > 0 {
			fields = append(fields, orchestration.Field{Label: "Answer", Value: shown(it.answer)})
		}

		parts = append(parts, it.message, it.url, string(it.answer))
	}

	hash := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	subject := label
	if len(fields) > 0 {
		subject = fields[0].Value
	}

	refusal, err := s.judgeMCP(ctx, opened, a, serviceproxy.Act{
		Integration: integration.MCPID, Label: label, Action: tool + serviceproxy.MCPInputSuffix, Subject: subject,
		Fields: append([]orchestration.Field{
			{Label: "Server", Value: orchestration.Use(integration.MCPID, label)},
			{Label: "Tool", Value: tool},
			{Label: "Arguments", Value: shown(arguments)},
		}, fields...),
		Hash: hex.EncodeToString(hash[:]),
	})
	if err != nil || refusal != "" {
		return nil, refusal, err
	}

	return answers, "", nil
}

// defaults is what a form elicitation's schema gives by default, and the fields it requires that have none.
func defaults(schema any) (map[string]any, []string) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, []string{"a form that cannot be read"}
	}

	var form struct {
		Properties map[string]struct {
			Default any `json:"default"`
		} `json:"properties"`
		Required []string `json:"required"`
	}

	if json.Unmarshal(raw, &form) != nil {
		return nil, []string{"a form that cannot be read"}
	}

	var content map[string]any

	for name, p := range form.Properties {
		if p.Default != nil {
			if content == nil {
				content = map[string]any{}
			}

			content[name] = p.Default
		}
	}

	var missing []string

	for _, name := range form.Required {
		if _, ok := content[name]; !ok {
			missing = append(missing, name)
		}
	}

	return content, missing
}

// shown is a call's arguments as the owner reads them, cut when long.
func shown(arguments []byte) string {
	text := string(arguments)
	if len(text) <= maxArgumentsShown {
		return text
	}

	end := maxArgumentsShown
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}

	return text[:end] + "… (cut)"
}
