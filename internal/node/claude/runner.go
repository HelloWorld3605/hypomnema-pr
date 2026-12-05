// Package claude is the runtime of Claude Code workers for the node daemon
// (issue #32). A worker's lifecycle is the one every runtime shares
// (internal/node/runner): a shim, its journal, and the two tools, ask and
// finish, over the bridge directory. The runtime drives the CLI over
// bidirectional stream-JSON, the protocol of spike B
// (docs/research/2026-11-06-headless-cli-drivers.md):
//
//	claude -p --input-format stream-json --output-format stream-json --verbose
//	  --permission-mode manual --permission-prompt-tool stdio [--resume <session>] [--model <m>]
//
// It reports the session id from system/init. Every permission
// prompt is allowed and logged: the node's machine or user is the boundary,
// as Orca, OpenHands and Coder run their workers by default.
package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/skills"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/workertools"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const (
	mcpFile = "mcp.json"
	// toolTimeout is the hard limit on one tool call, so an ask can wait a day
	// (spike 2: the default is about 27.8 h; set explicitly).
	toolTimeout = 24 * time.Hour
	// disallowedTools are the tools a worker does not get: questions go through
	// ask, and a worker does not start subagents (the tool is Task in older
	// Claude Code, Agent in newer). The list keeps it, not the instructions
	// (docs/research/2026-11-09-agent-roles-and-tool-limits.md). Its own
	// WebSearch, which Anthropic runs and not the gateway's search chain, and
	// WebFetch are off: the worker searches and reads pages with the tools
	// server's web_search and web_fetch (issue #492), as OpenClaw turns
	// WebSearch off when its own search serves Claude Code
	// (injectClaudeWebSearchDisabledArgs, src/agents/cli-runner/bundle-mcp-claude.ts).
	disallowedTools = "AskUserQuestion,Task,Agent,WebSearch,WebFetch"
)

// ClaudeRuntime runs Claude Code workers.
type ClaudeRuntime struct {
	// Home is the node's home: accounts/<id> holds each account's config dir.
	Home string
	// Exe is the node binary, run as `Exe mcp --dir D`.
	Exe string
	// Claude is the claude binary; SetCLI changes it while the node runs (issue #919).
	Claude string
	// URL is the control plane's base URL: the model gateway a worker calls,
	// and where its tools ask for a token.
	URL string
	// Env is added to each worker's environment (tests).
	Env        []string
	closeGrace time.Duration

	mu sync.Mutex
	// managed says Claude is a copy the node installed and keeps (issue #919).
	managed bool
}

var _ runner.Runtime = (*ClaudeRuntime)(nil)

// SetCLI sets the claude binary new Dispatches start, found again once the node installed a new copy, and whether
// it is the node's own (issue #919). A worker that runs keeps the binary it started with.
func (rt *ClaudeRuntime) SetCLI(path string, managed bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	rt.Claude, rt.managed = path, managed
}

func (rt *ClaudeRuntime) cli() (string, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return rt.Claude, rt.managed
}

// Prepare checks the offer and readies the account's config dir; the worker
// gets the initialize request and the first turn.
func (rt *ClaudeRuntime) Prepare(_ context.Context, d statedb.Dispatch) (runner.Launch, error) {
	o := d.Offer

	claude, managed := rt.cli()
	if claude == "" {
		return runner.Launch{}, errors.New("claude is not on this node's PATH")
	}

	credentials, err := rt.credentials(o)
	if err != nil {
		return runner.Launch{}, err
	}

	configDir := filepath.Join(rt.Home, "accounts", o.AccountRef, "claude")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return runner.Launch{}, fmt.Errorf("making the account's config dir: %w", err)
	}

	write := func(dir string, hostEnv []string) (shim.Spec, error) {
		denied := disallowedTools
		if o.RoleRouted && o.Profile == "architect" {
			denied = "AskUserQuestion,WebSearch,WebFetch"
		}
		argv := []string{claude, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
			"--permission-mode", "manual", "--permission-prompt-tool", "stdio",
			"--mcp-config", filepath.Join(dir, mcpFile), "--strict-mcp-config", "--disallowedTools", denied}
		if session := runner.Session(d); session != "" {
			argv = append(argv, "--resume", session)
		}

		if o.Model != "" {
			argv = append(argv, "--model", o.Model)
		}

		// The profile's effort, in Claude Code's own names, which are the same
		// five (OpenMausBot's and t3code's drivers pass it the same way).
		if o.Effort != "" {
			argv = append(argv, "--effort", o.Effort)
		}

		// The skills the worker is given are a plugin of its own (issue #21).
		if len(o.Skills) > 0 {
			plugin := filepath.Join(dir, "plugin")
			if err := skills.PlacePlugin(rt.Home, plugin, o.Skills); err != nil {
				return shim.Spec{}, err
			}

			argv = append(argv, "--plugin-dir", plugin)
		}

		toolEnv, err := agenttool.ForDispatch(rt.Home, rt.Exe, rt.URL, o.Uses, o.AgentKey, runner.PathOf(hostEnv))
		if err != nil {
			return shim.Spec{}, err
		}

		if err := rt.writeMCPConfig(dir); err != nil {
			return shim.Spec{}, err
		}

		env := rt.env(configDir, credentials)
		// Claude Code's own updater is off for the node's own copy, which the node updates (issue #919; Orca's
		// agent-startup-update-prompt.ts sets the same for the sessions it launches); a person's CLI keeps it.
		if managed {
			env = append(env, "DISABLE_AUTOUPDATER=1")
		}

		return shim.Spec{Argv: argv, Env: append(append(env, hostEnv...), toolEnv...)}, nil
	}

	first, err := json.Marshal(map[string]any{
		"type": "user", "message": map[string]any{"role": "user", "content": runner.Prompt(d)},
	})
	if err != nil {
		return runner.Launch{}, err
	}

	initialize := []byte(`{"type":"control_request","request_id":"init","request":{"subtype":"initialize"}}`)

	return runner.Launch{Format: Format, Write: write, First: [][]byte{initialize, first}, Turn: rt.newTurn()}, nil
}

func (rt *ClaudeRuntime) newTurn() *turn {
	return &turn{closeGrace: cmp.Or(rt.closeGrace, closeGrace)}
}

// Adopted is a turn read on from where an earlier daemon left it, with what
// it had learnt by then.
func (rt *ClaudeRuntime) Adopted(state []byte) runner.Turn {
	t := rt.newTurn()

	var s saved
	if json.Unmarshal(state, &s) == nil {
		t.result, t.notice, t.limited, t.toolsDown = s.Result, s.Notice, s.Limited, s.ToolsDown
		t.background, t.toolCalls, t.wait = s.Background, s.ToolCalls, s.Wait
	}

	return t
}

// saved is what a turn keeps across a daemon restart: the result event, a
// rate limit's reset, and a tools server that failed.
type saved struct {
	Result     *event                      `json:"result,omitempty"`
	Notice     *event                      `json:"notice,omitempty"`
	Limited    *time.Time                  `json:"limited,omitempty"`
	ToolsDown  string                      `json:"tools_down,omitempty"`
	Background bool                        `json:"background,omitempty"`
	ToolCalls  map[string]*json.RawMessage `json:"tool_calls,omitempty"`
	Wait       continuation                `json:"wait,omitzero"`
}

// gatewayAccount is the offer's AccountRef when the model gateway serves the
// worker's model (issue #107); a Claude Code worker has no other (issue #381).
const gatewayAccount = "gateway"

// credentials is how the worker reaches Claude (issue #381). Under the
// gateway it calls the control plane's /v1/messages with its Dispatch's key,
// as Claude Code is pointed at an LLM gateway (its docs, llm-gateway-connect:
// ANTHROPIC_BASE_URL and ANTHROPIC_AUTH_TOKEN), and as the Codex runtime calls
// the gateway. It asks for the one-hour prompt cache for its main
// conversation, which Claude Code gives a subscription of its own but not a
// gateway's credential (prompt-caching: "set promptCacheTtl to 1h"; omp's
// getCacheControl gives a subscription the hour too); subagents keep Claude
// Code's five minutes, as CLIProxyAPI leaves them. The key is good for the
// offer's model alone, so every model Claude Code names by family is pinned
// to it (llm-gateway-connect: pin ANTHROPIC_DEFAULT_*_MODEL). There is no
// other way: no subscription token comes to the node (issue #381,
// docs/decisions/2026-11-14-claude-code-workers-only-through-the-gateway.md).
func (rt *ClaudeRuntime) credentials(o nodeproto.Offer) ([]string, error) {
	switch {
	case o.AccountRef != gatewayAccount:
		return nil, fmt.Errorf("the offer names account %q: a Claude Code worker runs only through the model "+
			"gateway (a profile whose provider is of kind model_gateway)", o.AccountRef)
	case o.ModelKey == "":
		return nil, errors.New("the offer carries no key of the model gateway")
	case rt.URL == "":
		return nil, errors.New("the node does not know its control plane's URL")
	}

	out := []string{
		"ANTHROPIC_BASE_URL=" + strings.TrimRight(rt.URL, "/"), "ANTHROPIC_AUTH_TOKEN=" + o.ModelKey,
		"CLAUDE_CODE_PROMPT_CACHE_TTL=1h",
	}
	if o.Model != "" {
		out = append(out, "ANTHROPIC_DEFAULT_OPUS_MODEL="+o.Model, "ANTHROPIC_DEFAULT_SONNET_MODEL="+o.Model,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL="+o.Model)
	}

	// Claude Code cannot learn a gateway model's window: it is told the gateway's (issue #1019), as Settings →
	// Connect a tool writes it and as t3code (ClaudeAdapterV2.ts) and OpenClaw (cli-backend.ts) set it.
	if o.ModelContextWindow > 0 {
		out = append(out, "CLAUDE_CODE_AUTO_COMPACT_WINDOW="+strconv.FormatInt(o.ModelContextWindow, 10))
	}

	return out, nil
}

// env is the worker's whole environment: a clean one (durable-harness
// env.ts) with how it reaches Claude and its own config dir (Orca's
// CLAUDE_CONFIG_DIR per account). Claude Code's own auto-memory is off: it is
// kept per working folder, and a worker's is a new worktree per Task, so its
// notes would be split between them and the folder's path would change the
// system prompt the provider caches; the agent's memory is Hypomnema's
// (issue #21), as OpenMausBot turns it off for its bots
// (server/drivers/claude-own-memory.ts).
func (rt *ClaudeRuntime) env(configDir string, credentials []string) []string {
	out := append([]string{"CLAUDE_CONFIG_DIR=" + configDir}, credentials...)
	// Its git instructions and status snapshot are off too: Claude Code rebuilds the snapshot when a session resumes,
	// which rewrites the cached prefix of every follow-up after a commit; the worker reads git state with its tools
	// (issue #1019; OpenClaw extensions/anthropic/cli-backend.ts sets it for the same reason).
	out = append(out, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1",
		"CLAUDE_CODE_SDK_READS_SESSION_STATE=1",
		"LANG=C.UTF-8", "MCP_TOOL_TIMEOUT="+strconv.FormatInt(toolTimeout.Milliseconds(), 10))

	out = append(out, runner.HostEnv()...)
	out = append(out, runner.SharedCacheEnv(rt.Home)...)

	return append(out, rt.Env...)
}

// writeMCPConfig names the worker's tools server: this binary's `mcp`
// command over the bridge directory.
func (rt *ClaudeRuntime) writeMCPConfig(dir string) error {
	raw, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		workertools.Name: map[string]any{
			"type": "stdio", "command": rt.Exe, "args": []string{"mcp", "--dir", bridge.Dir(dir)},
			"timeout": toolTimeout.Milliseconds(),
		},
	}})
	if err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(dir, mcpFile), raw, 0o600)
}

// holdsInput are the background task types whose end Claude Code may answer with a follow-up turn, so stdin and
// its permission stream stay open past a result while one runs: an architect's Agent and a workflow, as the Claude
// Agent SDK defers its close for (DEFERRING_TASK_TYPES), and Bash, which a worker's long command runs in.
var holdsInput = map[string]bool{"local_agent": true, "local_workflow": true, "local_bash": true}

// event is the part of a stream-JSON line the runtime reads.
type event struct {
	Type           string          `json:"type"`
	Subtype        string          `json:"subtype"`
	SessionID      string          `json:"session_id"`
	RequestID      string          `json:"request_id"`
	Request        json.RawMessage `json:"request"`
	Result         string          `json:"result"`
	IsError        bool            `json:"is_error"`
	NumTurns       *int            `json:"num_turns,omitempty"`
	APIErrorStatus int             `json:"api_error_status"`
	Queued         int             `json:"queued_turn_count"`
	State          string          `json:"state"`
	Parent         string          `json:"parent_tool_use_id"`
	Message        json.RawMessage `json:"message,omitempty"`
	Tasks          []struct {
		Type string `json:"task_type"`
	} `json:"tasks,omitempty"`
	Usage *struct {
		Input      int64 `json:"input_tokens"`
		Output     int64 `json:"output_tokens"`
		CacheRead  int64 `json:"cache_read_input_tokens"`
		CacheWrite int64 `json:"cache_creation_input_tokens"`
	} `json:"usage"`
	RateLimit *struct {
		Status   string `json:"status"`
		ResetsAt int64  `json:"resetsAt"`
	} `json:"rate_limit_info"`
	// MCPServers are the MCP servers system/init names, with whether each
	// connected.
	MCPServers []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers,omitempty"`
	// Origin is what started a result's turn: "task-notification" for a background task's notice.
	Origin *struct {
		Kind string `json:"kind"`
	} `json:"origin,omitempty"`
}

// turn is one stream-JSON turn. Its lines come from one goroutine; Steer may
// run from the Supervisor's FIFO drainer goroutine, so mu guards inputClosed
// and wait state shared with Steer.
type turn struct {
	mu          sync.Mutex
	inputClosed bool
	result      *event
	limited     *time.Time
	background  bool
	toolCalls   map[string]*json.RawMessage
	wait        continuation
	closeGrace  time.Duration
	// toolsDown is the tools server's status when it failed to start.
	toolsDown string
	// notice is an empty task-notification result that came before any real one (issue #1604): it ends no turn,
	// and stands for the turn's result only when no real result follows.
	notice *event
}

var _ runner.TurnSteerer = (*turn)(nil)

func (t *turn) Line(ctx context.Context, w *runner.Worker, line []byte) {
	var e event
	if json.Unmarshal(line, &e) != nil {
		return
	}
	if e.Type != "keep_alive" {
		t.mu.Lock()
		if !t.wait.Idle {
			t.wait.IdleAt = time.Time{}
		}
		t.mu.Unlock()
	}

	switch {
	case e.Type == "system" && e.Subtype == "init":
		w.Started(ctx, e.SessionID)

		// A worker whose tools server failed has no finish, ask or gateway tools: its turn is stopped at once
		// and fails (issue #492), as OpenClaw fails a turn whose Claude Code reports its MCP server not
		// connected at start (docs/gateway/cli-backends.md, "Bundle MCP overlays"). Only "failed" is taken:
		// one still "pending" may connect yet.
		for _, srv := range e.MCPServers {
			if srv.Name == workertools.Name && srv.Status == "failed" && t.toolsDown == "" {
				t.toolsDown = srv.Status
				w.Report(ctx, w.Send(ctx, t.Interrupt()))
			}
		}
	case e.Type == "control_request":
		t.mu.Lock()
		t.wait.Idle = false
		t.wait.Active = true
		t.mu.Unlock()
		permission(ctx, w, e)
	case e.Type == "system" && e.Subtype == "session_state_changed":
		t.mu.Lock()
		switch e.State {
		case "idle":
			t.wait.Idle = true
			t.wait.Running = false
			t.wait.Active = false
		case "requires_action":
			t.wait.Idle = false
			t.wait.Running = false
			t.wait.Active = true
		case "running":
			t.wait.Idle = false
			t.wait.Running = true
		}
		t.mu.Unlock()
	case e.Type == "system" && e.Subtype == "background_tasks_changed" && e.Tasks != nil:
		t.background = false
		for _, task := range e.Tasks {
			if holdsInput[task.Type] {
				t.background = true
				break
			}
		}
	case e.Type == "assistant" || e.Type == "user":
		if e.Type == "assistant" && e.Parent == "" {
			t.mu.Lock()
			t.wait.Idle = false
			t.wait.Active = true
			t.mu.Unlock()
		}
		t.trackTools(ctx, w, e)
	case e.Type == "stream_event" && e.Parent == "":
		t.mu.Lock()
		t.wait.Idle = false
		t.wait.Active = true
		t.mu.Unlock()
	case e.Type == "result":
		t.onResult(ctx, w, e)
	case e.Type == "rate_limit_event" && e.RateLimit != nil && e.RateLimit.Status == "rejected":
		limited := time.Unix(e.RateLimit.ResetsAt, 0).UTC()
		t.limited = &limited
	}
	t.armIdle(time.Now())
}

func (t *turn) onResult(ctx context.Context, w *runner.Worker, e event) {
	if emptyNotification(e) {
		if t.result == nil {
			t.notice = &e
		}
		return
	}

	t.result = &e
	t.mu.Lock()
	t.wait.Active = false
	t.mu.Unlock()
	if !e.IsError && !strings.HasPrefix(e.Subtype, "error") && (t.background || e.Queued > 0) {
		_, finished, err := bridge.Finished(bridge.Dir(w.Dir()))
		w.Report(ctx, err)
		if !finished {
			t.mu.Lock()
			t.wait.Held = true
			t.mu.Unlock()
			return
		}
	}

	t.closeInput(ctx, w, time.Now())
}

// emptyNotification says a result is the one Claude Code gives a task notification without running the model, as it
// does for a stale one when it resumes a session, before the prompt's turn (issue #1604): it ends no turn, so stdin
// and its permission stream stay open. OpenClaw (extensions/anthropic/cli.runtime.ts, queuedContinuation) and t3code
// (ClaudeAdapterV2.ts, isClaudeEmptyTaskNotificationSuccess) take the same result as no turn's end.
func emptyNotification(e event) bool {
	return e.Subtype == "success" && !e.IsError && e.Origin != nil && e.Origin.Kind == "task-notification" &&
		e.NumTurns != nil && *e.NumTurns == 0 && e.Result == ""
}

// permission answers a permission prompt: allowed, for now.
func permission(ctx context.Context, w *runner.Worker, e event) {
	var req struct {
		Subtype  string          `json:"subtype"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	}

	if json.Unmarshal(e.Request, &req) != nil || req.Subtype != "can_use_tool" {
		return
	}

	w.Logger().InfoContext(ctx, "tool allowed",
		slog.String("event", "node.tool_allowed"), slog.String("dispatch_id", w.ID()), slog.String("tool", req.ToolName))

	input := req.Input
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}

	resp, err := json.Marshal(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype": "success", "request_id": e.RequestID,
			"response": map[string]any{"behavior": "allow", "updatedInput": input},
		},
	})
	if err == nil {
		w.Report(ctx, w.Send(ctx, resp))
	}
}

// Interrupt asks Claude Code to stop its turn.
func (t *turn) Interrupt() []byte {
	return []byte(`{"type":"control_request","request_id":"stop","request":{"subtype":"interrupt"}}`)
}

// Steer sends a mid-turn user message over Claude Code's open stream-JSON stdin.
// Uses priority:"next" (not "now", which cancels in-flight tools as a user refusal;
// t3code ClaudeAdapterV2.ts:15362-15375) and carries m.ID as uuid (issue #688).
func (t *turn) Steer(ctx context.Context, w *runner.Worker, m nodeproto.SteerMessage) (bool, string) {
	t.mu.Lock()
	closed := t.inputClosed || !t.wait.CloseBy.IsZero()
	if !closed {
		t.wait.Idle = false
		t.wait.Active = true
		t.wait.IdleAt = time.Time{}
	}
	t.mu.Unlock()

	if closed {
		return false, "claude stdin already closed"
	}

	raw, err := json.Marshal(map[string]any{
		"type":     "user",
		"priority": "next",
		"uuid":     m.ID,
		"message":  map[string]any{"role": "user", "content": m.Body},
	})
	if err != nil {
		return false, err.Error()
	}

	if err := w.Send(ctx, raw); err != nil {
		return false, err.Error()
	}

	return true, ""
}

func (t *turn) Result() runner.Result {
	res := t.final()
	if res == nil {
		return runner.Result{}
	}

	return runner.Result{Done: true, Usage: usage(res)}
}

// final is the turn's result: the real one, else an empty notification's that no real one followed.
func (t *turn) final() *event {
	return cmp.Or(t.result, t.notice)
}

func (t *turn) State() []byte {
	t.mu.Lock()
	wait := t.wait
	t.mu.Unlock()

	//nolint:errchkjson // The event as it was decoded, and a time.
	raw, _ := json.Marshal(saved{
		Result: t.result, Notice: t.notice, Limited: t.limited, ToolsDown: t.toolsDown,
		Background: t.background, ToolCalls: t.toolCalls, Wait: wait,
	})

	return raw
}

func usage(res *event) *nodeproto.Usage {
	if res.Usage == nil {
		return nil
	}

	return &nodeproto.Usage{
		Input: res.Usage.Input, Output: res.Usage.Output, CacheRead: res.Usage.CacheRead, CacheWrite: res.Usage.CacheWrite,
	}
}

// Outcome is a worker that exited with a result but without calling finish:
// a rate limit, a login, or else a failure (Orca: "Worker stopped without
// reporting").
func (t *turn) Outcome(ex nodeproto.Exit) nodeproto.Finished {
	res := t.final()
	f := nodeproto.Finished{Summary: res.Result, Exit: ex, Usage: usage(res)}
	lower := strings.ToLower(res.Result)

	t.mu.Lock()
	waitFailure := t.wait.Failure
	t.mu.Unlock()

	switch {
	case waitFailure != "":
		f.Class, f.Summary = "worker_error", waitFailure
	case t.toolsDown != "":
		f.Class = "worker_error"
		f.Summary = "the worker's tools server (" + workertools.Name + ") did not start: its status was " + t.toolsDown
	case t.limited != nil:
		f.Class, f.ResetsAt = "rate_limited", t.limited
	case res.APIErrorStatus == http.StatusTooManyRequests:
		f.Class = "rate_limited"
	case strings.Contains(lower, "invalid api key") || strings.Contains(lower, "please run /login") ||
		strings.Contains(lower, "authentication") || strings.Contains(lower, "oauth token") ||
		strings.Contains(lower, "organization has disabled claude subscription access") ||
		strings.Contains(lower, "organization has been disabled") ||
		strings.Contains(lower, "not allowed for this organization"):
		f.Class = "needs_auth"
	default:
		f.Class = "worker_error"
		f.Summary = strings.TrimSpace("stopped without finish: " + res.Result)
	}

	if f.Summary == "" {
		f.Summary = res.Subtype
	}

	return f
}
