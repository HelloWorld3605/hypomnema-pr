// Package acp is the runtime of workers that speak the Agent Client Protocol
// for the node daemon (issue #107): omp and opencode, each an entry of a
// table (agents.go). A worker's model is served by the control plane's model
// gateway, as a Codex worker's.
//
// ACP is JSON-RPC 2.0 over the CLI's standard input and output. A worker runs
// under a shim in its own session, as every worker does (internal/node/runner),
// so the conversation is written to the shim's input and read from its
// journal, and a daemon that restarts picks the turn up where the journal was
// last read. That is why the few messages are written here and no ACP library
// holds the connection: the references keep theirs in the process that
// drives the agent (Coder's agentacp, OpenHands' ACPAgent, Orca), which ends
// with it. Their sequence and answers are followed
// (docs/research/2026-11-10-acp-omp-opencode.md):
//
//	initialize        no file or terminal capability of the client's (Orca)
//	session/new       with the tools server (ask, finish) as a stdio MCP server (OpenHands)
//	session/resume    for a follow-up, else session/load; a session that is gone starts anew (Coder, OpenHands)
//	session/prompt    one turn; its result ends the process
//	session/request_permission   the first option that allows (Coder), though the configuration asks for none
//
// The worker's transcript is read from the same journal (items.go).
package acp

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/agy"
	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/skills"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/contextwindow"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/resetwait"
)

// The ids of the requests a turn makes, in order.
const (
	idInitialize = 1
	idSession    = 2
	idPrompt     = 3
	// idNewSession is session/new after a session could not be resumed.
	idNewSession = 4
	// idSetModel is session/set_model, between the session and the prompt, for an agent that takes its model so.
	idSetModel = 5
	// idNudgeBase is the first JSON-RPC request id for deferred-status nudge prompts on a native agy session
	// (issue #2023, gap 9).
	idNudgeBase = 6
	// idSteerBase is the first JSON-RPC request id for `_session/steering` (issue #688).
	idSteerBase = 1000
	// steerReplyWait bounds how long Steer waits for an ACP agent's `_session/steering` reply.
	steerReplyWait = 5 * time.Second
	// agyStartupDeadline bounds each step of a native agy worker's ACP handshake (initialize, session/new or
	// session/load, session/set_model) before session/prompt is sent (issue #2023, gap 3; omp STARTUP_TIMEOUT_MS
	// host.ts:54,394-402 and Orca HANDSHAKE_TIMEOUT_MS acp-shared-server.ts:34,153).
	agyStartupDeadline = 60 * time.Second
)

// jsonRPCMethodNotFound is JSON-RPC's code for a method the agent does not have.
const jsonRPCMethodNotFound = -32601

// ACPRuntime runs ACP workers.
type ACPRuntime struct {
	// Home is the node's home: conversations/<conversation>/<runtime> holds
	// each Conversation's directory for the CLI.
	Home string
	// Exe is the node binary, run as `Exe mcp --dir D`.
	Exe string
	// Paths are the CLIs' binaries, by runtime; Managed says which are copies the node installed and keeps (issue
	// #919). SetPaths changes both while the node runs.
	Paths   map[string]string
	Managed map[string]bool
	// URL is the control plane's base URL; the gateway is at URL/v1.
	URL string
	// Env is added to each worker's environment (tests).
	Env []string
	// Now is the clock agy's token files and its limits' resets are read by; nil is the wall clock.
	Now func() time.Time
	// startupDeadline overrides agyStartupDeadline in tests; zero uses agyStartupDeadline.
	startupDeadline time.Duration
	// permissionDeadline overrides agyPermissionDeadline in tests; zero uses agyPermissionDeadline.
	permissionDeadline time.Duration
	// lateAskDeadline overrides agyLateAskDeadline in tests; zero uses agyLateAskDeadline.
	lateAskDeadline time.Duration
	// askHold overrides agyAskHold in tests; zero uses agyAskHold (issue #2058).
	askHold time.Duration
	// lateAskStep, set only by tests, runs after each step of a late answer's delivery ("sent", "marked"), so a test
	// can stop the daemon right there (issue #2096).
	lateAskStep func(ctx context.Context, stage string)

	mu sync.Mutex
}

var _ runner.Runtime = (*ACPRuntime)(nil)

// Prepare checks the offer and writes the CLI's configuration in the
// Conversation's directory; the turn opens the conversation, and the rest
// follows from the agent's answers.
func (rt *ACPRuntime) Prepare(ctx context.Context, d statedb.Dispatch) (runner.Launch, error) {
	o := d.Offer

	a, known := agents[o.Runtime]
	path, managed := rt.path(o.Runtime)

	switch {
	case !known:
		return runner.Launch{}, fmt.Errorf("%s is not an ACP agent this node knows", o.Runtime)
	case path == "":
		return runner.Launch{}, fmt.Errorf("%s is not on this node's PATH", o.Runtime)
	case !a.signsIn && o.ModelKey == "":
		return runner.Launch{}, errors.New("the offer carries no key of the model gateway: " +
			"this worker runs under a profile whose provider is the gateway")
	case a.signsIn && o.AgyCredentials == nil:
		return runner.Launch{}, errors.New("the offer carries no token pair of an Antigravity account: " +
			"an agy worker runs under an Antigravity subscription")
	case o.Model == "":
		return runner.Launch{}, errors.New("the offer names no model")
	case !a.signsIn && rt.URL == "":
		return runner.Launch{}, errors.New("the node does not know its control plane's URL")
	}

	if a.checkVersion != nil {
		if err := a.checkVersion(ctx, path, rt.env("")); err != nil {
			return runner.Launch{}, err
		}
	}

	convDir := filepath.Join(rt.Home, "conversations", o.ConversationID, o.Runtime)

	// The skills the worker is given, placed again at each start so that one taken away is gone (issue #21).
	given := a.skills(convDir)
	if err := skills.Place(rt.Home, given, o.Skills); err != nil {
		return runner.Launch{}, err
	}

	if len(o.Skills) == 0 {
		given = ""
	}

	args, agentEnv, err := a.prepare(launch{
		Dir: convDir, URL: strings.TrimRight(rt.URL, "/") + "/v1", Model: o.Model, API: o.ModelAPI, Effort: o.Effort,
		ContextWindow: o.ModelContextWindow, MaxOutput: o.ModelMaxOutput, Skills: given,
		Credentials: o.AgyCredentials, Now: rt.now(),
	})
	if err != nil {
		return runner.Launch{}, err
	}

	// opencode's own updater is off for the node's own copy, which the node updates (issue #919; OpenMausBot's
	// opencode copy); a person's CLI keeps it. omp updates itself only in its interactive mode, and leaves alone a
	// copy whose root names its manager (omp src/main.ts, src/cli/managed-install.ts), which the node writes.
	if managed && o.Runtime == "opencode" {
		agentEnv = append(agentEnv, "OPENCODE_DISABLE_AUTOUPDATE=true")
	}

	write := func(dir string, hostEnv []string) (shim.Spec, error) {
		if a.signsIn {
			hold := cmp.Or(rt.askHold, agyAskHold)
			if err := bridge.SetAskHold(bridge.Dir(dir), hold); err != nil {
				return shim.Spec{}, fmt.Errorf("enabling agy ask hold: %w", err)
			}
		}

		return shim.Spec{
			Argv: append([]string{path}, args...), Env: append(append(rt.env(o.ModelKey), agentEnv...), hostEnv...),
		}, nil
	}

	// The client offers no file or terminal of its own (Orca), and no forms:
	// omp would then bring an `ask` of its own beside the tools server's.
	initialize := request(idInitialize, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false,
		},
	})

	session := runner.Session(d)
	t := &turn{
		rt: rt, cwd: o.Worktree, resume: session, resuming: session != "",
		prompt: runner.Prompt(d), signsIn: a.signsIn, model: modelToSet(a, o.Model),
	}
	if a.signsIn {
		// A random id for the turn's late ask markers, as omp names each parked call (antigravity-cli/host.ts:704).
		t.turnID = rand.Text()
		t.startupStep = "initialize"
		t.startupDeadline = cmp.Or(rt.startupDeadline, agyStartupDeadline)
		t.permissionDeadline = cmp.Or(rt.permissionDeadline, agyPermissionDeadline)
		t.lateAskDeadline = cmp.Or(rt.lateAskDeadline, agyLateAskDeadline)
	}

	return runner.Launch{Format: Format, Write: write, First: [][]byte{initialize}, Turn: t}, nil
}

// Adopted is a turn whose handshake is past, with what it had learnt by
// then: its session above all, which a stop cancels.
func (rt *ACPRuntime) Adopted(state []byte) runner.Turn {
	t := &turn{rt: rt, adopted: true}

	var s saved
	if json.Unmarshal(state, &s) == nil {
		t.session, t.done, t.failure, t.answered, t.usage = s.Session, s.Done, s.Failure, s.Refused, s.Usage
		t.turns, t.promptAt = s.Turns, s.PromptAt
		t.signsIn = s.SignsIn
		t.resuming = s.Resuming
		t.replyNotice = s.ReplyNotice
		t.noticeLine = s.NoticeLine
		t.noticeLineDead = s.NoticeLineDead
		t.fault = s.Fault
		t.steeringSupported = s.SteeringSupported
		t.startupStep, t.startupBy, t.startupFailure = s.StartupStep, s.StartupBy, s.StartupFailure
		t.pendingPermissions = s.PendingPermissions
		t.nudges, t.notFoundContinues, t.turnWorked = s.Nudges, s.NotFoundContinues, s.TurnWorked
		t.interrupted = s.Interrupted
		t.promptID, t.promptIdle, t.lateAskBy, t.turnID = s.PromptID, s.PromptIdle, s.LateAskBy, s.TurnID
		t.cancelBy, t.cancelFailure = s.CancelBy, s.CancelFailure
		t.executeCalls = maps.Clone(s.ExecuteCalls)
		if t.signsIn {
			t.startupDeadline = cmp.Or(rt.startupDeadline, agyStartupDeadline)
			t.permissionDeadline = cmp.Or(rt.permissionDeadline, agyPermissionDeadline)
			t.lateAskDeadline = cmp.Or(rt.lateAskDeadline, agyLateAskDeadline)
		}
		t.text.WriteString(s.Text)
	}

	return t
}

// saved is what a turn keeps across a daemon restart.
type saved struct {
	Session string           `json:"session,omitempty"`
	Text    string           `json:"text,omitempty"`
	Done    bool             `json:"done,omitempty"`
	Failure string           `json:"failure,omitempty"`
	Usage   *nodeproto.Usage `json:"usage,omitempty"`
	// Turns counts the turns ended so far, and PromptAt is when the latest session/prompt was sent (issue #2118).
	Turns    int       `json:"turns,omitempty"`
	PromptAt time.Time `json:"prompt_at,omitzero"`
	// Refused is the words of the agent's error answer; SignsIn says the agent is agy, whose own fault lines say why
	// a turn ended (issue #1956). Fault is a classified fault notice seen in an agy reply chunk (issue #2023).
	Refused            string              `json:"refused,omitempty"`
	SignsIn            bool                `json:"signs_in,omitempty"`
	Resuming           bool                `json:"resuming,omitempty"`
	ReplyNotice        string              `json:"reply_notice,omitempty"`
	NoticeLine         string              `json:"notice_line,omitempty"`
	NoticeLineDead     bool                `json:"notice_line_dead,omitempty"`
	Fault              *nodeproto.AgyError `json:"fault,omitempty"`
	SteeringSupported  bool                `json:"steering_supported,omitempty"`
	StartupStep        string              `json:"startup_step,omitempty"`
	StartupBy          time.Time           `json:"startup_by,omitzero"`
	StartupFailure     string              `json:"startup_failure,omitempty"`
	PendingPermissions []pendingPermission `json:"pending_permissions,omitempty"`
	Nudges             int                 `json:"nudges,omitempty"`
	NotFoundContinues  int                 `json:"not_found_continues,omitempty"`
	Interrupted        bool                `json:"interrupted,omitempty"`
	TurnWorked         bool                `json:"turn_worked,omitempty"`
	PromptID           int                 `json:"prompt_id,omitempty"`
	PromptIdle         bool                `json:"prompt_idle,omitempty"`
	LateAskBy          time.Time           `json:"late_ask_by,omitzero"`
	CancelBy           time.Time           `json:"cancel_by,omitzero"`
	CancelFailure      string              `json:"cancel_failure,omitempty"`
	ExecuteCalls       map[string]bool     `json:"execute_calls,omitempty"`
	TurnID             string              `json:"turn_id,omitempty"`
}

// request is one JSON-RPC request as a line.
func request(id int, method string, params any) []byte {
	//nolint:errchkjson // The parameters are maps of strings, numbers and booleans.
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})

	return line
}

// tools is the tools server as a stdio MCP server of a session (OpenHands' McpServerStdio).
func (rt *ACPRuntime) tools(dir string) []any {
	return []any{map[string]any{
		"name": "hypomnema", "command": rt.Exe, "args": []string{"mcp", "--dir", bridge.Dir(dir)}, "env": []any{},
	}}
}

// env is the worker's whole environment: a clean one, with the gateway's key when it has one.
func (rt *ACPRuntime) env(key string) []string {
	out := []string{"LANG=C.UTF-8"}
	if key != "" {
		out = append(out, keyVariable+"="+key)
	}

	out = append(out, runner.HostEnv()...)
	out = append(out, runner.SharedCacheEnv(rt.Home)...)

	return append(out, rt.Env...)
}

func (rt *ACPRuntime) now() time.Time {
	if rt.Now != nil {
		return rt.Now()
	}

	return time.Now()
}

// modelToSet is the model an agent is switched to once its session opens, "" for one that takes it at launch.
func modelToSet(a agent, model string) string {
	if !a.setsModel {
		return ""
	}

	return model
}

// path is a CLI's binary, "" when the node has none, and whether it is the node's own copy.
func (rt *ACPRuntime) path(runtime string) (string, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	return rt.Paths[runtime], rt.Managed[runtime]
}

// SetPaths sets the CLIs' binaries new Dispatches start, found again once the node installed one (issues #107,
// #919), and which are the node's own copies. A worker that runs keeps the binary it started with.
func (rt *ACPRuntime) SetPaths(paths map[string]string, managed map[string]bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	rt.Paths, rt.Managed = paths, managed
}

// message is the part of a JSON-RPC line the runtime reads.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// turn is one ACP turn. Its lines come from one goroutine; a stop reads its
// session from another, so its state is under mu.
type turn struct {
	rt *ACPRuntime

	// What the turn needs after the handshake: where the worker works, the
	// session to resume, the prompt, and the model to switch the session to.
	// Empty for an adopted worker, whose handshake is past.
	cwd, resume, prompt, model string
	// signsIn says the agent is agy, whose own fault lines say why a turn ended (issue #1956).
	signsIn bool
	// resuming says this turn resumed an existing CLI session (persisted in saved.Resuming across daemon restarts).
	resuming bool
	// startupDeadline is the per-step handshake bound for native agy turns (issue #2023, gap 3).
	startupDeadline time.Duration
	// permissionDeadline bounds how long a native agy turn waits for an answer to session/request_permission
	// before canceling it (issue #2023, gap 8).
	permissionDeadline time.Duration

	mu sync.Mutex
	// session is the agent's session id; text is the agent's last message; fault is the classified agy fault notice
	// observed in a reply chunk since the last tool call (issue #2023, gap 4).
	session string
	text    strings.Builder
	fault   *nodeproto.AgyError
	// done says a turn completed; failure is what the CLI said when one did not, and answered the words of its error
	// answer among it.
	done              bool
	failure, answered string
	// replyNotice holds the trailing agy structured failure notice when the last non-whitespace notice chunk or
	// trailing line matched agy.IsSessionFailureNotice; cleared by any subsequent non-notice text, tool_call, or
	// nudge so earlier prose or quoted examples in Markdown never latch (issues #2023, #2048, #2141).
	// noticeLine buffers the current line across chunks while its trimmed prefix can still match a notice lead
	// (agy.IsNoticePrefix); noticeLineDead marks that the current line has already diverged into ordinary prose
	// or exceeded maxAgyNoticeLineBytes so prose is never buffered.
	replyNotice    string
	noticeLine     string
	noticeLineDead bool
	// usage is what the Dispatch consumed, the sum of its turns: each session/prompt's usage as agy reports it at
	// the prompt's end (issue #2118; omp step-writer.ts:92-108); turns counts them, and promptAt is when the latest
	// session/prompt was sent.
	usage              *nodeproto.Usage
	turns              int
	promptAt           time.Time
	steeringSupported  bool
	startupStep        string
	startupBy          time.Time
	startupFailure     string
	pendingPermissions []pendingPermission
	// cancelBy is when an agy that was sent session/cancel after a canceled permission is stopped if it has not
	// answered session/prompt (issue #2042); zero when no such cancel waits. cancelFailure is persisted once
	// cancelBy expires so a daemon crash between writeCheckpoint and stopShim still retries the kill on adoption
	// (issue #2139), matching startupFailure.
	cancelBy      time.Time
	cancelFailure string
	// nudges counts deferred-status nudges already sent on this agy session; turnWorked says the current prompt
	// attempt invoked a tool or requested permission (issue #2023, gap 9). promptID is the JSON-RPC request id of
	// the active (or last) session/prompt; promptIdle says the previous prompt ended while waiting for a late ask
	// answer (issue #2058). executeCalls tracks in-turn non-daemon execute tool calls on native agy turns (issue
	// #2057; agy 1.5.10+ keeps session/prompt open while a backgrounded run_command runs, Orca
	// antigravity-dialect.ts:253-254, acp-tool-timeline.ts:245-246): keyed by toolCallId, true once in_progress,
	// false while pending approval.
	nudges            int
	notFoundContinues int
	interrupted       bool
	turnWorked        bool
	promptID          int
	promptIdle        bool
	lateAskBy         time.Time
	// lateAskDeadline overrides agyLateAskDeadline in tests.
	lateAskDeadline time.Duration
	// turnID names a native agy turn in the late ask markers it writes; adopted says a restarted daemon adopted the
	// turn, and lateDeliveryRead that it has read the bridge's late ask deliveries since (catchUpLateDelivery, issue
	// #2096).
	turnID           string
	adopted          bool
	lateDeliveryRead bool
	executeCalls     map[string]bool
	nextSteerID      int
	steerWaiters     map[int]chan steerReply
}

type steerReply struct {
	ok     bool
	reason string
}

var (
	_ runner.TurnSteerer          = (*turn)(nil)
	_ runner.TurnBackgroundWorker = (*turn)(nil)
)

func (t *turn) Line(ctx context.Context, w *runner.Worker, line []byte) {
	t.catchUpLateDelivery(ctx, w)

	t.mu.Lock()
	timedOut := t.startupFailure != "" || t.cancelFailure != ""
	t.mu.Unlock()
	if timedOut {
		return
	}

	var m message
	if json.Unmarshal(line, &m) != nil {
		return
	}

	id, _ := strconv.Atoi(string(m.ID))

	switch {
	case m.Method == "session/request_permission":
		t.permit(ctx, w, m)
	case m.Method == "$/cancel_request":
		t.cancelPermissionRequest(ctx, w, m.Params)
	case m.Method == "session/update":
		t.update(ctx, w, m.Params)
	case m.Method != "":
		// Another request or notification of the agent's: the client offered nothing it could call.
	case id >= idSteerBase:
		t.steerAnswered(id, m)
	case id == idSetModel && m.Error != nil && m.Error.Code == jsonRPCMethodNotFound:
		// An older agy has no switch and serves its default (internal/node/agy selectModel).
		t.sendPrompt(ctx, w)
	case id == idSetModel && m.Error == nil:
		t.sendPrompt(ctx, w)
	case m.Error != nil:
		t.refused(ctx, w, id, m.Error.Message+" "+string(m.Error.Data))
	case id == idInitialize:
		t.openSession(ctx, w, m.Result)
	case id == idSession || id == idNewSession:
		t.sessionOpened(ctx, w, m.Result)
	case id == t.activePromptID() && !t.isPromptIdle():
		t.turnEnded(ctx, w, m.Result)
	}
}

func (t *turn) activePromptID() int {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.activePromptIDLocked()
}

func (t *turn) isPromptIdle() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.promptIdle
}

func (t *turn) activePromptIDLocked() int {
	if t.promptID != 0 {
		return t.promptID
	}

	if t.nudges == 0 {
		return idPrompt
	}

	return idNudgeBase + t.nudges - 1
}

func (t *turn) nextPromptIDLocked() int {
	t.promptAt = t.rt.now()

	cur := t.activePromptIDLocked()
	if cur < idNudgeBase {
		t.promptID = idNudgeBase
	} else {
		t.promptID = cur + 1
	}

	return t.promptID
}

// Interrupt cancels the turn.
func (t *turn) Interrupt() []byte {
	t.mu.Lock()
	session := t.session
	t.interrupted = true
	t.mu.Unlock()

	//nolint:errchkjson // A map of strings.
	cancel, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": session},
	})

	return cancel
}

// Steer sends an ACP `_session/steering` request when the agent advertised
// `_meta.steering.supported: true` in `initialize` (omp acp-agent.ts:157,1112-1114;
// opencode cli/src/acp/agent.ts:120-127, turn.ts:447-466) and waits for its JSON-RPC
// reply. Returns (false, reason) to trigger a steered restart fallback when unsupported,
// when the turn already ended, or when the agent returns promptRequired/error (issue #688).
func (t *turn) Steer(ctx context.Context, w *runner.Worker, m nodeproto.SteerMessage) (bool, string) {
	t.mu.Lock()
	if !t.steeringSupported {
		t.mu.Unlock()
		return false, "acp agent does not advertise _session/steering"
	}
	if t.done || t.session == "" {
		t.mu.Unlock()
		return false, "acp turn is not active"
	}
	if t.nextSteerID < idSteerBase {
		t.nextSteerID = idSteerBase
	}
	reqID := t.nextSteerID
	t.nextSteerID++
	if t.steerWaiters == nil {
		t.steerWaiters = map[int]chan steerReply{}
	}
	ch := make(chan steerReply, 1)
	t.steerWaiters[reqID] = ch
	session := t.session
	t.mu.Unlock()

	req := request(reqID, "_session/steering", map[string]any{
		"sessionId": session,
		"prompt":    []any{map[string]any{"type": "text", "text": m.Body}},
	})
	if err := w.Send(ctx, req); err != nil {
		t.mu.Lock()
		delete(t.steerWaiters, reqID)
		t.mu.Unlock()
		return false, err.Error()
	}

	timer := time.NewTimer(steerReplyWait)
	defer timer.Stop()

	select {
	case rep := <-ch:
		return rep.ok, rep.reason
	case <-timer.C:
		t.mu.Lock()
		delete(t.steerWaiters, reqID)
		t.mu.Unlock()
		return false, "timed out waiting for _session/steering reply"
	case <-ctx.Done():
		t.mu.Lock()
		delete(t.steerWaiters, reqID)
		t.mu.Unlock()
		return false, ctx.Err().Error()
	}
}

func (t *turn) steerAnswered(id int, m message) {
	t.mu.Lock()
	ch := t.steerWaiters[id]
	delete(t.steerWaiters, id)
	t.mu.Unlock()
	if ch == nil {
		return
	}

	if m.Error != nil {
		ch <- steerReply{ok: false, reason: strings.TrimSpace(m.Error.Message)}
		return
	}

	var res struct {
		Outcome string `json:"outcome"`
		Reason  string `json:"reason"`
	}
	_ = json.Unmarshal(m.Result, &res)

	if res.Outcome == "promptRequired" {
		reason := res.Reason
		if reason == "" {
			reason = "promptRequired"
		}
		ch <- steerReply{ok: false, reason: reason}
		return
	}

	ch <- steerReply{ok: true}
}

func (t *turn) Result() runner.Result {
	t.mu.Lock()
	defer t.mu.Unlock()

	return runner.Result{Done: t.done, Failure: t.failure, Usage: t.usage}
}

func (t *turn) State() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()

	//nolint:errchkjson // Strings, a bool and numbers.
	raw, _ := json.Marshal(saved{
		Session: t.session, Text: t.text.String(), Done: t.done, Failure: t.failure, Usage: t.usage,
		Turns: t.turns, PromptAt: t.promptAt,
		Refused: t.answered, SignsIn: t.signsIn, Resuming: t.resuming || t.resume != "",
		ReplyNotice: t.replyNotice, NoticeLine: t.noticeLine, NoticeLineDead: t.noticeLineDead,
		Fault: t.fault, SteeringSupported: t.steeringSupported,
		StartupStep: t.startupStep, StartupBy: t.startupBy, StartupFailure: t.startupFailure,
		PendingPermissions: t.pendingPermissions, Nudges: t.nudges,
		NotFoundContinues: t.notFoundContinues, Interrupted: t.interrupted, TurnWorked: t.turnWorked,
		PromptID: t.promptID, PromptIdle: t.promptIdle, LateAskBy: t.lateAskBy,
		CancelBy: t.cancelBy, CancelFailure: t.cancelFailure,
		ExecuteCalls: maps.Clone(t.executeCalls), TurnID: t.turnID,
	})

	return raw
}

// BackgroundWork reports whether a native agy turn is actively waiting on an in-turn non-daemon execute tool call
// (issue #2057; agy 1.5.10+ keeps session/prompt open while a backgrounded run_command runs, Orca
// antigravity-dialect.ts:253-254, acp-tool-timeline.ts:245-246).
func (t *turn) BackgroundWork() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.signsIn || t.done || t.failure != "" || t.startupStep != "" {
		return false
	}

	for _, running := range t.executeCalls {
		if running {
			return true
		}
	}

	return false
}

// Poll bounds each step of a native agy worker's ACP handshake (initialize, session/new or session/load,
// session/set_model) before session/prompt is sent (issue #2023, gap 3; omp STARTUP_TIMEOUT_MS and Orca
// HANDSHAKE_TIMEOUT_MS, 60 s) and resolves any pending agy permission questions waiting on the bridge (issue #2023,
// gap 8). Returning a non-empty reason asks the Supervisor to stop the shim through its existing stopShim path so
// the hung process is killed and the Dispatch ends start_failed. The same path stops an agy that has not answered
// session/prompt within agyCancelDeadline of the session/cancel sent after a canceled permission (issue #2042); that
// turn has started, so it ends worker_error with the cancel reason.
func (t *turn) Poll(ctx context.Context, w *runner.Worker, caughtUp bool) (bool, string) {
	t.mu.Lock()
	signsIn := t.signsIn
	t.mu.Unlock()

	if !signsIn {
		return false, ""
	}

	caughtUpLate := t.catchUpLateDelivery(ctx, w)
	permChanged := t.pollPermissions(ctx, w)
	lateChanged := t.pollLateAsks(ctx, w)
	changed := caughtUpLate || permChanged || lateChanged

	t.mu.Lock()
	defer t.mu.Unlock()

	if t.startupFailure != "" {
		return changed, t.startupFailure
	}
	if t.cancelFailure != "" {
		return changed, t.cancelFailure
	}

	now := time.Now()
	if reason := t.expireCancelLocked(now, caughtUp); reason != "" {
		return true, reason
	}

	if t.startupStep == "" {
		return changed, ""
	}

	if t.startupBy.IsZero() {
		t.startupBy = now.Add(t.deadline())

		return true, ""
	}

	if !caughtUp || now.Before(t.startupBy) {
		return changed, ""
	}

	reason := fmt.Sprintf("agy startup timed out waiting for %s", t.startupStep)
	t.failure = reason
	t.startupFailure = reason
	t.executeCalls = nil
	t.clearStartupLocked()
	t.failSteerWaitersLocked("acp turn ended")

	return true, reason
}

func (t *turn) advanceStartup(step string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.startupStep == "" {
		return
	}

	t.startupStep = step
	t.startupBy = time.Now().Add(t.deadline())
}

func (t *turn) clearStartupLocked() {
	t.startupStep = ""
	t.startupBy = time.Time{}
}

func (t *turn) deadline() time.Duration {
	if t.startupDeadline > 0 {
		return t.startupDeadline
	}

	return agyStartupDeadline
}

// openSession follows the agent's answer to initialize: a follow-up resumes
// its session (session/resume, which replays nothing; else session/load), a
// first turn opens one.
func (t *turn) openSession(ctx context.Context, w *runner.Worker, result json.RawMessage) {
	var caps struct {
		AgentCapabilities struct {
			LoadSession         bool `json:"loadSession"`
			SessionCapabilities struct {
				Resume json.RawMessage `json:"resume"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
		Meta struct {
			Steering struct {
				Supported bool `json:"supported"`
			} `json:"steering"`
		} `json:"_meta"`
	}

	_ = json.Unmarshal(result, &caps)

	t.mu.Lock()
	t.steeringSupported = caps.Meta.Steering.Supported
	t.mu.Unlock()

	params := map[string]any{"cwd": t.cwd, "mcpServers": t.rt.tools(w.Dir())}
	method := "session/new"
	resumes := len(caps.AgentCapabilities.SessionCapabilities.Resume) > 0 &&
		string(caps.AgentCapabilities.SessionCapabilities.Resume) != "null"

	switch {
	case t.resume == "":
	case resumes:
		method, params["sessionId"] = "session/resume", t.resume
	case caps.AgentCapabilities.LoadSession:
		method, params["sessionId"] = "session/load", t.resume
	}

	t.advanceStartup(method)
	w.Report(ctx, w.Send(ctx, request(idSession, method, params)))
}

// sessionOpened switches the session to the model when the agent takes it so, then sends the prompt.
func (t *turn) sessionOpened(ctx context.Context, w *runner.Worker, result json.RawMessage) {
	var opened struct {
		SessionID string `json:"sessionId"`
	}

	_ = json.Unmarshal(result, &opened)

	// A resumed session keeps its id; its answer names none.
	session := opened.SessionID
	if session == "" {
		session = t.resume
	}

	t.mu.Lock()
	t.session = session
	t.mu.Unlock()

	if t.model != "" {
		t.advanceStartup("session/set_model")
		w.Report(ctx, w.Send(ctx, request(idSetModel, "session/set_model", map[string]any{
			"sessionId": session, "modelId": t.model,
		})))

		return
	}

	t.sendPrompt(ctx, w)
}

// sendPrompt reports the session and sends the prompt.
func (t *turn) sendPrompt(ctx context.Context, w *runner.Worker) {
	t.mu.Lock()
	session := t.session
	t.clearStartupLocked()
	// Discard any updates replayed during session/load so prior turns' text or tool calls do not taint this turn,
	// and a notice classified from them with it (issue #2047; Orca sends replayed updates to history before its
	// turn failures see them, acp-timeline-translator.ts:194-197,237).
	t.text.Reset()
	t.fault = nil
	t.resetNoticeStateLocked()
	t.turnWorked = false
	t.promptID = idPrompt
	t.promptIdle = false
	t.executeCalls = nil
	t.promptAt = t.rt.now()
	t.mu.Unlock()

	w.Started(ctx, session)

	w.Report(ctx, w.Send(ctx, request(idPrompt, "session/prompt", map[string]any{
		"sessionId": session, "prompt": []any{map[string]any{"type": "text", "text": t.prompt}},
	})))
}

// turnEnded records how the turn ended and closes the agent's input, which ends it.
//
// For native agy workers (t.signsIn; issue #2023, gap 9), a finished turn that did no real work (no finish call,
// no tool call or permission request) and whose only text is agy's "checking … in the background" status notice is
// nudged on the same session up to agy.MaxDeferredStatusNudges times with agy.DeferredStatusNudgePrompt (reusing
// agy.IsDeferredStatus; 9router-go internal/acp/agy/turn.go:225-248,463-484). If all nudges still only defer, the
// turn fails with agy.ErrStall (worker_error).
func (t *turn) turnEnded(ctx context.Context, w *runner.Worker, result json.RawMessage) {
	var ended struct {
		StopReason string `json:"stopReason"`
		Usage      *struct {
			Input      int64 `json:"inputTokens"`
			Output     int64 `json:"outputTokens"`
			CacheRead  int64 `json:"cachedReadTokens"`
			CacheWrite int64 `json:"cachedWriteTokens"`
			Thought    int64 `json:"thoughtTokens"`
		} `json:"usage"`
	}

	_ = json.Unmarshal(result, &ended)

	// agy answered session/prompt: a deadline armed by a cancel is met (issue #2042).
	t.mu.Lock()
	t.cancelBy = time.Time{}
	t.mu.Unlock()

	// Each session/prompt is a turn that reports what it consumed as it ends, a nudge's or a late answer's too,
	// before any of them decides whether the Dispatch goes on (issue #2118; omp attaches a turn's usage at its end,
	// step-writer.ts:92-108): the control plane records it as a usage row, and the Dispatch's usage is the sum, never
	// the last turn's alone (Hermes acp-usage-telemetry.md: a consumption sum, not a context size).
	if u := ended.Usage; u != nil {
		turn := t.addTurn(nodeproto.Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead,
			CacheWrite: u.CacheWrite, Reasoning: u.Thought})
		if w != nil {
			w.TurnUsage(ctx, turn)
		}
	}

	t.withdrawPendingPermissions(w)

	finalText := ""
	if t.signsIn {
		finalText, _ = agy.FinalResult(result)
	}

	finished := false
	if t.signsIn && w != nil {
		_, finished, _ = bridge.Finished(bridge.Dir(w.Dir()))
	}

	// Issue #2058: when a native agy worker has a detached (or still-open) ask question and has not finished,
	// park the session (or immediately deliver a ready answer) instead of closing the worker or nudging.
	//nolint:misspell // ACP's stopReason is spelled "cancelled"
	if t.signsIn && w != nil && (ended.StopReason == "end_turn" || ended.StopReason == "cancelled") && !finished {
		if t.parkOrDeliverLateAsk(ctx, w) {
			return
		}
	}

	t.mu.Lock()
	// Auto-continue once on agy's transient mid-turn "⚠ NOT_FOUND (code 404): Requested entity was not found."
	// notice (From: Orca 97b8a7b3318, chat-worker-not-found-continue.ts:38-100): exact notice match only,
	// respecting context cancel and user stop, capped at agy.MaxNotFoundContinues (1) so it never loops.
	if t.signsIn && ended.StopReason == "end_turn" && ctx.Err() == nil && !t.interrupted && t.failure == "" &&
		!finished && (t.fault == nil || t.fault.Kind == nodeproto.AgyErrFailed) && len(t.executeCalls) == 0 &&
		t.notFoundContinues < agy.MaxNotFoundContinues && t.session != "" {
		notice := t.replyNotice
		if notice == "" {
			notice = strings.TrimSpace(t.text.String() + finalText)
		}
		if agy.IsNotFoundNotice(notice) {
			t.notFoundContinues++
			attempt := t.notFoundContinues
			reqID := t.nextPromptIDLocked()
			session := t.session
			t.promptIdle = false
			t.text.Reset()
			t.fault = nil
			t.replyNotice = ""
			t.turnWorked = false
			t.executeCalls = nil
			t.mu.Unlock()

			if w != nil {
				w.Logger().InfoContext(ctx, "agy returned NOT_FOUND (code 404); auto-continuing once on the same session",
					slog.String("event", "node.agy_not_found_continue"), slog.String("dispatch_id", w.ID()),
					slog.String("session", session), slog.Int("attempt", attempt))
				w.Report(ctx, w.Send(ctx, request(reqID, "session/prompt", map[string]any{
					"sessionId": session,
					"prompt":    []any{map[string]any{"type": "text", "text": agy.NotFoundContinuePrompt}},
				})))
			}

			return
		}
	}

	if t.signsIn && ended.StopReason == "end_turn" && t.failure == "" && t.fault == nil && !finished && !t.turnWorked &&
		len(t.executeCalls) == 0 {
		whole := strings.TrimSpace(t.text.String() + finalText)
		if agy.IsDeferredStatus(whole) {
			if t.nudges < agy.MaxDeferredStatusNudges && t.session != "" {
				t.nudges++
				nudge := t.nudges
				reqID := t.nextPromptIDLocked()
				session := t.session
				t.promptIdle = false
				t.text.Reset()
				t.resetNoticeStateLocked()
				t.turnWorked = false
				t.executeCalls = nil
				t.mu.Unlock()

				w.Logger().InfoContext(ctx, "agy returned only a deferred status; nudging on the same session",
					slog.String("event", "node.agy_deferred_status_nudge"), slog.String("dispatch_id", w.ID()),
					slog.String("session", session), slog.Int("nudge", nudge))
				w.Report(ctx, w.Send(ctx, request(reqID, "session/prompt", map[string]any{
					"sessionId": session,
					"prompt":    []any{map[string]any{"type": "text", "text": agy.DeferredStatusNudgePrompt}},
				})))

				return
			}

			t.failure = agy.ErrStall.Error() + ": agy kept deferring the answer to the background"
		}
	}

	if finalText != "" && strings.TrimSpace(t.text.String()) == "" {
		if t.signsIn && t.replyNotice == "" && t.fault == nil {
			t.observeAgyChunkLocked(finalText)
		}

		t.text.WriteString(finalText)
	}

	t.done = true
	t.promptIdle = false
	t.executeCalls = nil
	t.clearStartupLocked()

	if ended.StopReason != "end_turn" && t.failure == "" {
		t.failure = "the turn ended with " + ended.StopReason
	}

	t.failSteerWaitersLocked("acp turn ended")
	t.mu.Unlock()

	if t.signsIn && w != nil {
		bridge.WithdrawOpen(bridge.Dir(w.Dir()))
	}

	if w != nil {
		w.Report(ctx, w.Send(ctx, []byte(shim.CloseLine)))
	}
}

// addTurn adds an ended session/prompt's usage as the Dispatch's next turn, and to its sum, and returns the turn.
func (t *turn) addTurn(u nodeproto.Usage) nodeproto.TurnUsage {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.rt.now()

	var took int64
	if !t.promptAt.IsZero() {
		took = max(now.Sub(t.promptAt).Milliseconds(), 0)
	}

	t.turns++

	sum := nodeproto.Usage{}
	if t.usage != nil {
		sum = *t.usage
	}

	sum.Input += u.Input
	sum.Output += u.Output
	sum.CacheRead += u.CacheRead
	sum.CacheWrite += u.CacheWrite
	sum.Reasoning += u.Reasoning
	t.usage = &sum

	return nodeproto.TurnUsage{Turn: t.turns, At: now.UTC(), DurationMs: took, Usage: u}
}

func (t *turn) failSteerWaitersLocked(reason string) {
	for id, ch := range t.steerWaiters {
		select {
		case ch <- steerReply{ok: false, reason: reason}:
		default:
		}
		delete(t.steerWaiters, id)
	}
}

// refused handles an error answer. For omp and opencode, a session that cannot be resumed is opened anew
// (OpenHands falls back to a new session). For agy (signsIn), a lost, poisoned or context-full session on
// session/resume or session/load ends the turn with Started reported so Supervisor invokes Outcome and emits
// ResumeFailed or ContextOverflow, letting the control plane close the dead Conversation and open a fresh
// session on the next turn (issue #2023, gap 7; Orca antigravity-dialect.ts:259-278, codex/runner.go:338-341).
func (t *turn) refused(ctx context.Context, w *runner.Worker, id int, text string) {
	if id == idSession && t.resume != "" {
		if t.signsIn {
			if agy.IsSessionLostError(text) || contextwindow.Exceeded(text) {
				t.failResumed(ctx, w, text)

				return
			}
		} else {
			w.Logger().WarnContext(ctx, "a session could not be resumed; a new one is opened",
				slog.String("event", "node.acp_resume_failed"), slog.String("dispatch_id", w.ID()),
				slog.String("error", strings.TrimSpace(text)))

			t.advanceStartup("session/new")
			w.Report(ctx, w.Send(ctx, request(idNewSession, "session/new", map[string]any{
				"cwd": t.cwd, "mcpServers": t.rt.tools(w.Dir()),
			})))

			return
		}
	}

	t.withdrawPendingPermissions(w)
	if t.signsIn && w != nil {
		bridge.WithdrawOpen(bridge.Dir(w.Dir()))
	}

	t.mu.Lock()
	if t.failure == "" {
		t.failure = strings.TrimSpace(text)
	}
	t.answered = strings.TrimSpace(text)
	t.promptIdle = false
	t.executeCalls = nil
	t.cancelBy = time.Time{}
	t.clearStartupLocked()
	t.failSteerWaitersLocked("acp turn ended")
	t.mu.Unlock()

	w.Report(ctx, w.Send(ctx, []byte(shim.CloseLine)))
}

// failResumed ends a resumed agy turn whose session/resume or session/load was refused for session loss or
// context overflow: reporting Started on the resumed session moves the Dispatch to running so Supervisor calls
// Outcome (emitting worker_error with ResumeFailed or ContextOverflow) and the control plane closes the dead
// Conversation for a fresh session on the next turn.
func (t *turn) failResumed(ctx context.Context, w *runner.Worker, text string) {
	t.mu.Lock()
	t.session = t.resume
	t.failure = strings.TrimSpace(text)
	t.answered = t.failure
	t.executeCalls = nil
	t.clearStartupLocked()
	t.failSteerWaitersLocked("acp turn ended")
	t.mu.Unlock()

	w.Started(ctx, t.resume)
	w.Report(ctx, w.Send(ctx, []byte(shim.CloseLine)))
}

// permit answers a permission request. For native agy workers (t.signsIn, issue #2023 gap 8), only strictly local
// read-only requests are auto-answered with allow_once; every other permission or choice is raised through the
// worker's bridge question path. For omp and opencode (configured to ask for none), the first allowing option is
// picked and logged (Coder's client).
func (t *turn) permit(ctx context.Context, w *runner.Worker, m message) {
	var req permissionRequest

	if json.Unmarshal(m.Params, &req) != nil || len(m.ID) == 0 {
		return
	}

	t.mu.Lock()
	t.turnWorked = true
	t.mu.Unlock()

	if t.signsIn {
		t.permitAgy(ctx, w, m, req)

		return
	}

	chosen := ""

	for _, kind := range []string{"allow_always", "allow_once"} {
		for _, o := range req.Options {
			if o.Kind == kind && chosen == "" {
				chosen = o.OptionID
			}
		}
	}

	answer := permissionCancelled(m.ID)
	if chosen != "" {
		answer = permissionSelected(m.ID, chosen)
	}

	w.Logger().InfoContext(ctx, "tool allowed",
		slog.String("event", "node.tool_allowed"), slog.String("dispatch_id", w.ID()),
		slog.String("tool", req.ToolCall.Title))

	w.Report(ctx, w.Send(ctx, answer))
}

// update keeps the agent's last message, which is where omp says what went
// wrong with the model, and classifies each agy reply chunk on its own
// against the shared notice rules (issue #2023, gap 4; Orca's acpReplyNoticeFailure).
func (t *turn) update(ctx context.Context, w *runner.Worker, params json.RawMessage) {
	var u struct {
		Update struct {
			Kind       string          `json:"sessionUpdate"`
			ToolCallID string          `json:"toolCallId"`
			Name       string          `json:"name"`
			ToolKind   string          `json:"kind"`
			Status     string          `json:"status"`
			RawInput   json.RawMessage `json:"rawInput"`
			Content    struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}

	_ = json.Unmarshal(params, &u)

	t.mu.Lock()

	switch u.Update.Kind {
	case "agent_message_chunk":
		chunk := u.Update.Content.Text
		if t.signsIn && t.observeAgyChunkLocked(chunk) {
			break
		}

		t.text.WriteString(chunk)
	case "tool_call":
		t.text.Reset() // What was said before a tool was called is not the last word.
		t.resetNoticeStateLocked()
		t.fault = nil
		t.turnWorked = true
		if t.signsIn {
			t.trackExecuteCallLocked(
				u.Update.ToolCallID, u.Update.Name, u.Update.ToolKind, u.Update.Status, u.Update.RawInput, true,
			)
		}
	case "tool_call_update":
		t.turnWorked = true
		if t.signsIn {
			t.trackExecuteCallLocked(
				u.Update.ToolCallID, u.Update.Name, u.Update.ToolKind, u.Update.Status, u.Update.RawInput, false,
			)
		}
	}
	t.mu.Unlock()
}

// maxAgyNoticeLineBytes bounds the per-line buffer used to reassemble an agy notice split across chunks (issue #2141).
// It stays well above long executor errors (>2 KiB) while preventing unbounded buffering on long lines starting with
// a notice lead.
const maxAgyNoticeLineBytes = 64 << 10

func (t *turn) resetNoticeStateLocked() {
	t.replyNotice = ""
	t.noticeLine = ""
	t.noticeLineDead = false
}

func (t *turn) recordFaultLocked(fault *nodeproto.AgyError) {
	if fault == nil {
		return
	}

	// The first account fault of a turn stands over a later vendor fault line, but a quota wins over any other in
	// either order, with its reset (issue #2047; Orca's mergeAcpTurnFailureEvidence keeps usageLimited and
	// usageLimit once seen in a turn, acp-turn-failure-evidence.ts:61-64, and its agy dialect never marks a notice
	// signed out, antigravity-dialect.ts:286-291). Between two quota notices the first stands, except when more
	// chunks arrive on the same notice line extending its message (e.g. adding "Resets in 1h.").
	sameLine := t.fault != nil && t.fault.Kind == fault.Kind && strings.HasPrefix(fault.Message, t.fault.Message)
	if t.fault == nil || t.fault.Kind == nodeproto.AgyErrFailed || sameLine ||
		(fault.Kind == nodeproto.AgyErrQuota && t.fault.Kind != nodeproto.AgyErrQuota) {
		t.fault = fault
	}
}

// observeAgyChunkLocked classifies an agy agent_message_chunk for both per-chunk faults and trailing session notices,
// reassembling notices split across arbitrary chunk boundaries on the same line while still clearing the trailing
// notice when later non-notice text arrives (issues #2023, #2048, #2141). Returns true when the whole chunk was a
// fault notice that should not be appended to t.text.
func (t *turn) observeAgyChunkLocked(chunk string) bool {
	if agy.IsSessionFailureNotice(chunk) {
		t.replyNotice = strings.TrimSpace(chunk)
		t.noticeLine = ""
		t.noticeLineDead = false
		if idx := strings.LastIndexByte(chunk, '\n'); idx >= 0 {
			if rest := chunk[idx+1:]; rest != "" {
				t.appendNoticeFragmentLocked(rest)
			}
		} else {
			t.appendNoticeFragmentLocked(chunk)
		}
	} else {
		t.scanAgyNoticeLinesLocked(chunk)
	}

	if fault := agy.ChunkFailure(chunk); fault != nil {
		t.recordFaultLocked(fault)

		return true
	}

	return false
}

func (t *turn) scanAgyNoticeLinesLocked(chunk string) {
	rest := chunk
	for {
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			if rest != "" {
				t.appendNoticeFragmentLocked(rest)
				t.classifyNoticeLineLocked(rest)
			}

			return
		}

		if part := rest[:nl]; part != "" {
			t.appendNoticeFragmentLocked(part)
			t.classifyNoticeLineLocked(part)
		}

		// End of line: reset the per-line accumulator for the next line. Leave t.replyNotice intact so a
		// trailing newline after a notice does not clear it; any non-whitespace prose on a later line will.
		t.noticeLine = ""
		t.noticeLineDead = false
		rest = rest[nl+1:]
	}
}

func (t *turn) appendNoticeFragmentLocked(part string) {
	if t.noticeLineDead {
		return
	}

	if len(t.noticeLine)+len(part) > maxAgyNoticeLineBytes {
		t.noticeLine = ""
		t.noticeLineDead = true

		return
	}

	t.noticeLine += part
	if !agy.IsNoticePrefix(t.noticeLine) {
		t.noticeLine = ""
		t.noticeLineDead = true
	}
}

func (t *turn) classifyNoticeLineLocked(part string) {
	if strings.TrimSpace(part) == "" {
		return
	}

	if !t.noticeLineDead && agy.IsSessionFailureNotice(t.noticeLine) {
		t.replyNotice = strings.TrimSpace(t.noticeLine)
	} else {
		t.replyNotice = ""
	}

	if !t.noticeLineDead {
		if fault := agy.ChunkFailure(t.noticeLine); fault != nil {
			t.recordFaultLocked(fault)
		}
	}
}

func (t *turn) trackExecuteCallLocked(
	id, name, toolKind, status string, rawInput json.RawMessage, isNew bool,
) {
	if id == "" {
		return
	}

	if isDaemonCommand(rawInput) {
		delete(t.executeCalls, id)

		return
	}

	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "failed", "cancelled", "canceled": //nolint:misspell // ACP uses cancelled.
		delete(t.executeCalls, id)
	case "pending":
		if _, known := t.executeCalls[id]; !known && isExecuteTool(name, toolKind) {
			if t.executeCalls == nil {
				t.executeCalls = map[string]bool{}
			}
			t.executeCalls[id] = false
		}
	case "in_progress":
		_, known := t.executeCalls[id]
		if known || isExecuteTool(name, toolKind) {
			if t.executeCalls == nil {
				t.executeCalls = map[string]bool{}
			}
			t.executeCalls[id] = true
		}
	case "":
		// A fresh execute tool_call with no status defaults to running; a status-less tool_call_update
		// keeps the call's prior approval wait (Orca acp-tool-timeline.ts:192-194,251).
		if isNew && isExecuteTool(name, toolKind) {
			if t.executeCalls == nil {
				t.executeCalls = map[string]bool{}
			}
			t.executeCalls[id] = true
		}
	}
}

func isExecuteTool(name, kind string) bool {
	return strings.EqualFold(strings.TrimSpace(kind), "execute") ||
		strings.EqualFold(strings.TrimSpace(name), "run_command")
}

// isDaemonCommand reports whether a run_command rawInput marks a daemon (dev server, watcher) that agy 1.5.15+ does
// not hold session/prompt open for (Orca acp-antigravity-background-tasks.test.ts:330-343).
func isDaemonCommand(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}

	var input struct {
		IsDaemon      bool `json:"IsDaemon"`
		IsDaemonSnake bool `json:"is_daemon"`
		IsDaemonCamel bool `json:"isDaemon"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return false
	}

	return input.IsDaemon || input.IsDaemonSnake || input.IsDaemonCamel
}

// Outcome is a worker that exited without calling finish: the gateway's key
// or the account behind it refused, a limit (opencode names it
// provider.rate-limit), or else a failure. omp ends a turn the model refused
// as any other, and says why in its message.
func (t *turn) Outcome(ex nodeproto.Exit) nodeproto.Finished {
	t.mu.Lock()
	failure, used, said := t.failure, t.usage, strings.TrimSpace(t.text.String())
	refused, signsIn, fault := t.answered, t.signsIn, t.fault
	resuming := t.resuming || t.resume != ""
	replyNotice := t.replyNotice
	t.mu.Unlock()

	if signsIn {
		f := t.agyOutcome(ex, failure, refused, said, replyNotice, resuming, fault)
		// What the turns consumed counts whether or not the worker called finish (issue #2118).
		f.Usage = used

		return f
	}

	if failure == "" {
		failure = runner.FirstLine(said)
	}

	f := nodeproto.Finished{Summary: failure, Exit: ex, Usage: used}
	lower := strings.ToLower(failure)

	switch {
	case strings.Contains(lower, "usage limit") || strings.Contains(lower, "429") ||
		strings.Contains(lower, "rate limit") || strings.Contains(lower, "rate-limit") ||
		strings.Contains(lower, "quota"):
		f.Class = "rate_limited"
	case strings.Contains(lower, "401") || strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "invalid_api_key"):
		f.Class = "needs_auth"
	default:
		f.Class = "worker_error"
		f.Summary = strings.TrimSpace("stopped without finish: " + failure)
	}

	return f
}

// agyOutcome is an agy worker that exited without calling finish (issue #1956, #2023). agy reports a used-up quota,
// a refused sign-in, a banned account or a vendor fault line as a reply chunk and ends the turn as any other, so each
// chunk is read against the shared notice rules, as the gateway reads them for its agy turns (#1867, #1862): a quota
// or a ban ends the Dispatch rate_limited with the cooling code the gateway parks the account with, so that its chain
// moves on; a refused sign-in needs one. Anything else is the worker's failure: the model's own words are never read
// for a limit.
func (t *turn) agyOutcome(
	ex nodeproto.Exit, failure, refused, said, replyNotice string, resuming bool, chunkFault *nodeproto.AgyError,
) nodeproto.Finished {
	recordedFailure := failure
	if failure == "" {
		failure = runner.FirstLine(said)
	}

	f := nodeproto.Finished{Summary: failure, Exit: ex}

	var fault *nodeproto.AgyError

	switch {
	case refused != "":
		fault = agy.WorkerFailure(refused, "")
	case chunkFault != nil:
		fault = chunkFault
	default:
		fault = agy.WorkerFailure("", said)
	}

	if fault == nil {
		f.Class, f.Summary = "worker_error", strings.TrimSpace("stopped without finish: "+failure)
		markAgySessionSignals(&f, refused, replyNotice, resuming)

		return f
	}

	f.Summary = "agy: " + fault.Message

	switch fault.Kind {
	case nodeproto.AgyErrQuota:
		f.Class, f.CoolingCode = "rate_limited", "rate_limit"
		if agyUsedUp(fault.Message) {
			f.CoolingCode = "usage_limit"
		}

		if wait := resetwait.Parse(fault.Message); wait > 0 {
			at := t.rt.now().Add(wait).UTC()
			f.ResetsAt = &at
		}
	case nodeproto.AgyErrPolicy, nodeproto.AgyErrVerification:
		// An account Google wants verified is passed over as a refused one is (issue #2009).
		f.Class, f.CoolingCode = "rate_limited", "auth"
	case nodeproto.AgyErrAuth:
		f.Class = "needs_auth"
	default:
		f.Class = "worker_error"
		if recordedFailure != "" && recordedFailure != refused {
			f.Summary = strings.TrimSpace("stopped without finish: " + recordedFailure)
		} else {
			f.Summary = strings.TrimSpace("stopped without finish: " + f.Summary)
		}
		markAgySessionSignals(&f, refused, replyNotice, resuming)
	}

	return f
}

// markAgySessionSignals reads only the error answer agy gave and the classified trailing notice chunk, never the
// whole reply: a notice that later prose cleared (a quoted line the model goes on to explain) stays cleared
// (issue #2048). Orca does the same: it tests sessionLostNotice on the failure of the one reply chunk that is wholly
// a notice, never on the joined reply (stablyai/orca@91b64ac, src/main/acp/timeline/acp-turn-failures.ts:54-63,
// src/main/acp/acp-dialects/acp-reply-notice-failure.ts:16-37).
func markAgySessionSignals(f *nodeproto.Finished, refused, replyNotice string, resuming bool) {
	// ContextOverflow matches codex/runner.go:338: any turn whose session outgrew the context window closes the
	// Conversation with CloseContextOverflow while still counting toward the breaker.
	f.ContextOverflow = contextwindow.Exceeded(refused) || agy.IsContextOverflowNotice(replyNotice)
	// ResumeFailed matches codex/runner.go:341 and Orca's replacesPoisonedSession/sessionLossNeedsResume
	// (antigravity-dialect.ts:259-278, acp-structured-child-lifecycle.ts:319): only a resumed turn sets it, so a
	// persistently failing fresh session still trips the control plane's breaker instead of looping forever.
	f.ResumeFailed = resuming && !f.ContextOverflow &&
		(agy.IsSessionLostError(refused) || agy.IsSessionLostNotice(replyNotice))
}

// agyQuotaWords are the words of a used-up quota, against a rate limit (Orca's ANTIGRAVITY_QUOTA_WORDS, as the
// gateway's agyFailure reads them).
var agyQuotaWords = regexp.MustCompile(`(?i)individual quota reached|exhausted your (?:quota|capacity) on this ` +
	`model|RESOURCE_EXHAUSTED|exceeded your current quota|quota exceeded for|usage limit reached|quota`)

func agyUsedUp(message string) bool { return agyQuotaWords.MatchString(message) }
