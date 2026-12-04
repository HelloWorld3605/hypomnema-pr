package clientapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// MCP Apps in the web chat (issue #1772, decision 19; MCP Apps, specification/2026-01-26/apps.mdx and draft/apps.mdx
// of modelcontextprotocol/ext-apps at 87bcdc8). The owner's web reads an app of its chat and loads its page in a
// sandboxed frame from a short-lived address of its own, as an artifact's page loads (issue #737): the frame sends
// no sign-in, and its document is this answer, whose policy is its header and nothing else. That is the draft's
// single sandboxed iframe whose src is an endpoint the host controls, serving the page with the CSP made from what it
// declared ("Rendering the MCP App"); the frame has no allow-same-origin, so its origin is opaque, not this one, and
// it reaches no cookie, storage or token of the web client's. OpenClaw (src/gateway/mcp-app-sandbox-http.ts),
// LibreChat (packages/api/src/mcp/sandbox.ts) and the reference host (examples/basic-host/serve.ts) serve the same
// policy from a second origin, which this control plane does not have. A page's calls of its server's tools are
// made here as the chat's Bot (agentapi.Server.CallMCPApp).

// MCPApps runs the tools an app's page calls (agentapi.Server).
type MCPApps interface {
	CallMCPApp(ctx context.Context, app orchestration.MCPApp, name string, arguments json.RawMessage,
	) (json.RawMessage, string, error)
}

// WithMCPApps sets what runs an app's tool calls; without it, an app calls none.
func (s *Server) WithMCPApps(m MCPApps) *Server {
	s.mcpApps = m

	return s
}

// mcpAppFramesPath is where an app's page loads from: its frame's own address.
const mcpAppFramesPath = BasePath + "/mcp-app-frames/"

// GetMCPApp returns an app of a chat, with a fresh address for its frame.
func (s *Server) GetMCPApp(ctx context.Context, req openapi.GetMCPAppRequestObject,
) (openapi.GetMCPAppResponseObject, error) {
	app, err := s.chatMCPApp(ctx, req.ChatId, req.McpAppId)
	if err != nil {
		return nil, err
	}

	token, err := s.frames.addApp(app.ID, s.now())
	if err != nil {
		return nil, err
	}

	var csp mcpclient.AppCSP
	_ = json.Unmarshal(app.CSP, &csp)

	out := openapi.GetMCPApp200JSONResponse{
		Id: app.ID, ChatId: app.ChatID, Server: app.Label, Tool: app.Tool, Title: app.Title,
		ResourceUri: app.ResourceURI, FrameUrl: mcpAppFramesPath + token, PrefersBorder: app.PrefersBorder,
		Csp: openapi.MCPAppCSP{
			ConnectDomains: orNone(csp.ConnectDomains), ResourceDomains: orNone(csp.ResourceDomains),
			FrameDomains: orNone(csp.FrameDomains), BaseUriDomains: orNone(csp.BaseURIDomains),
		},
		ToolInput: map[string]any{}, ToolResult: map[string]any{}, CreatedAt: app.CreatedAt,
	}
	_ = json.Unmarshal(app.ToolInput, &out.ToolInput)
	_ = json.Unmarshal(app.ToolResult, &out.ToolResult)

	return out, nil
}

// CallMCPAppTool runs a tool of an app's server for its page.
func (s *Server) CallMCPAppTool(ctx context.Context, req openapi.CallMCPAppToolRequestObject,
) (openapi.CallMCPAppToolResponseObject, error) {
	app, err := s.chatMCPApp(ctx, req.ChatId, req.McpAppId)
	if err != nil {
		return nil, err
	}

	if s.mcpApps == nil {
		return nil, fmt.Errorf("%w: this control plane runs no app's tools", orchestration.ErrUnavailable)
	}

	// No arguments, or null, are none: the tool is called with {}.
	var arguments json.RawMessage
	if req.Body.Arguments != nil && *req.Body.Arguments != nil {
		if arguments, err = json.Marshal(*req.Body.Arguments); err != nil {
			return nil, fmt.Errorf("%w: the arguments are not JSON", orchestration.ErrInvalid)
		}
	}

	result, failure, err := s.mcpApps.CallMCPApp(ctx, app, req.Body.Name, arguments)
	if err != nil {
		return nil, err
	}

	if failure != "" {
		return openapi.CallMCPAppTool200JSONResponse{Error: &failure}, nil
	}

	var out map[string]any
	if err := json.Unmarshal(result, &out); err != nil {
		return nil, fmt.Errorf("reading the tool's result: %w", err)
	}

	return openapi.CallMCPAppTool200JSONResponse{Result: &out}, nil
}

// chatMCPApp is an app of the chat named; one of another chat is not there.
func (s *Server) chatMCPApp(ctx context.Context, chatID, id string) (orchestration.MCPApp, error) {
	app, err := s.svc.GetMCPApp(ctx, id)
	if err != nil {
		return orchestration.MCPApp{}, err
	}

	if app.ChatID != chatID {
		return orchestration.MCPApp{}, fmt.Errorf("%w: app %s of chat %s", orchestration.ErrNotFound, id, chatID)
	}

	return app, nil
}

func orNone(list []string) []string {
	if list == nil {
		return []string{}
	}

	return list
}

// mcpAppFrame serves an app's page to its frame by the token in the address, which is its whole authority, with
// the policy its declared origins make (appPolicy).
func (s *Server) mcpAppFrame(w http.ResponseWriter, r *http.Request) {
	if !frameRequest(w, r) {
		return
	}

	fr, ok := s.frames.take(r.PathValue("token"), s.now())
	if !ok || fr.app == "" {
		answerText(w, http.StatusNotFound, "Not found.")

		return
	}

	app, err := s.svc.GetMCPApp(r.Context(), fr.app)
	if err != nil {
		answerText(w, http.StatusNotFound, "Not found.")

		return
	}

	var csp mcpclient.AppCSP
	_ = json.Unmarshal(app.CSP, &csp)

	w.Header().Set("Content-Security-Policy", appPolicy(csp))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(app.HTML)))
	w.WriteHeader(http.StatusOK)

	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, app.HTML)
	}
}

// appPolicy is an app page's policy (apps.mdx "Host Behavior" and "Content Security Policy Enforcement"): sandboxed
// as its frame is, with scripts and forms and never the same origin (LibreChat's View frame, allow-scripts
// allow-forms, client/public/mcp-sandbox.html); nothing but inline code and data: by default; the origins it
// declared for each kind of request, which the MCP server's page owns (mcpclient.AppCSP keeps only plain https and
// wss origins); forms posting only where it may connect (LibreChat's form-action, sandbox.ts:31-33); framed only by
// the web client. It never names 'self': the page is served from this origin's address, and 'self' would let it
// reach the control plane's API (as pagePolicy leaves an artifact's page the rest of this origin); a base URI is
// 'none' unless declared, stricter than the spec's 'self', which it allows a host.
func appPolicy(csp mcpclient.AppCSP) string {
	with := func(base string, domains []string) string {
		return strings.TrimSpace(base + " " + strings.Join(domains, " "))
	}
	orNone := func(domains []string) string {
		if len(domains) == 0 {
			return "'none'"
		}

		return strings.Join(domains, " ")
	}

	return strings.Join([]string{
		"sandbox allow-scripts allow-forms",
		"default-src 'none'",
		with("script-src 'unsafe-inline'", csp.ResourceDomains),
		with("style-src 'unsafe-inline'", csp.ResourceDomains),
		with("img-src data: blob:", csp.ResourceDomains),
		with("font-src data:", csp.ResourceDomains),
		with("media-src data: blob:", csp.ResourceDomains),
		with("worker-src blob:", csp.ResourceDomains),
		"connect-src " + orNone(csp.ConnectDomains),
		"form-action " + orNone(csp.ConnectDomains),
		"frame-src " + orNone(csp.FrameDomains),
		"base-uri " + orNone(csp.BaseURIDomains),
		"object-src 'none'",
		"manifest-src 'none'",
		"frame-ancestors 'self'",
	}, "; ")
}
