// Package browser is the one browser every agent shares (issue #193): a
// headless Chrome on the control plane's machine, with one persistent profile
// so that the owner signs in once, driven through agent-browser.
//
// The browser belongs to the control plane, not to who watches it, as T3
// Code's belongs to its server (docs/user/remote-access.md, "Browser on a
// remote environment") and OpenMausBot's to its own (server/browser/). Each
// agent is an agent-browser session attached to that Chrome and pinned to a
// tab of its own, which is how agent-browser has several sessions share one
// browser and its cookies (skill-data/core/references/session-management.md,
// "Tab Pinning in a Shared Browser").
//
// Chrome is started at the first call and closed when nothing has used it for
// a while; a sign-in outlives that, since it is in the profile on disk.
package browser

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/browser/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/ownerhold"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The idle rules, T3 Code's (apps/server/src/preview/ServerBrowser.ts,
// AGENT_TAB_IDLE_MS and idleBrowserMs).
const (
	// TabIdle is how long an agent's tab may go unused before it is closed.
	TabIdle = 30 * time.Minute
	// ChromeIdle is how long Chrome runs with no agent's tab.
	ChromeIdle = 5 * time.Minute
	sweepEvery = time.Minute
)

const (
	callTimeout = 3 * time.Minute
	// hostChecked is how long the engine trusts that Chrome is still up.
	hostChecked = 15 * time.Second
	// maxResultBytes bounds a tool's answer; a screenshot is the largest.
	maxResultBytes = 8 << 20
	hostSession    = "host"
	// boundTab ends the name of the file in which agent-browser keeps the tab a session is pinned to.
	boundTab  = ".target"
	blankPage = "about:blank"
)

// ErrUnavailable reports that the browser cannot be used now, with why.
var ErrUnavailable = errors.New("the browser is not available")

// command is one run of a program.
type command struct {
	Path  string
	Args  []string
	Env   []string
	Stdin string
	// Limit bounds what is kept of its output; maxResultBytes when it is 0.
	Limit int
}

// output is what a run wrote and how it ended.
type output struct {
	Stdout []byte
	Stderr []byte
	Code   int
}

// Config is how an Engine is set up.
type Config struct {
	// Dir holds everything of the browser: the programs, the profile, and
	// agent-browser's own files.
	Dir string
	// NoSandbox runs Chrome without its sandbox. It is an explicit setting
	// only, as in T3 Code (T3CODE_SERVER_BROWSER_SANDBOX=0): a launch that
	// fails never turns the sandbox off.
	NoSandbox bool
	// Allow is the owner's list of private destinations the browser may
	// reach; everything else off the public internet is refused (issue #202).
	Allow egress.Allow
	// OwnPorts are the ports the control plane listens on: the browser never
	// reaches them on this machine, whatever Allow says.
	OwnPorts []uint16
	// Language is the language pages are told (see Language), and TimeZone
	// the zone the browser tells time in (see TimeZone); empty: the system's.
	Language string
	TimeZone string
	Logger   *slog.Logger
	Clock    platform.Clock
}

// Engine runs the shared browser.
type Engine struct {
	cfg Config

	// mu guards what follows. It is held while Chrome is installed, started
	// or checked, so those happen once; a tool call holds only its session's
	// own lock.
	mu      sync.Mutex
	binary  string
	chrome  string
	catalog *catalog
	// gate is what Chrome sends every connection through, and launch the
	// environment that makes it. They are set before Chrome's first start and
	// kept: a Chrome keeps the port it was launched with.
	gate   *egress.Gate
	launch []string
	// identity is what Chrome tells pages it is, read once (identity.go), and sidecar gives it to every page
	// of the running Chrome (sidecar.go).
	identity *chromeIdentity
	sidecar  *sidecar
	cdp      string
	checked  time.Time
	cleared  bool
	lastUsed time.Time
	sessions map[string]*session
	// holds say who drives each tab: its agent, or the owner (control.go).
	holds holds
	// focus says which tab is in front, and when it may move (front.go).
	focus focus
	// icons are the icons of the sites the tabs show (favicon.go), with a lock of their own.
	icons favicons
	// isolated are the browser contexts of the control plane's own (contexts.go), with a lock of their own.
	isolated contexts

	// The gate's port and Chrome's DevTools port, which the gate asks about
	// from its own goroutines.
	gatePort     atomic.Uint32
	devToolsPort atomic.Uint32
}

// session is one agent's hold on the browser.
type session struct {
	// mu makes an agent's calls run one at a time, as agent-browser runs one
	// command a session.
	mu     sync.Mutex
	name   string
	opened bool
	// released is set once the session's tab was closed: it is not used again.
	released bool
	used     time.Time
	// views counts the owner's views of the tab; a tab that is watched is in use. Guarded by the engine's mu.
	views int
	// size is the size the owner's view last gave the tab, zero while it has agent-browser's own (fill.go).
	size Size
	// asked are the sizes the tab's open views give it, the newest last: every view's resize, an agent tab's views
	// included; refill acts only once a sign-in's view, the one that gave its own size, closes (fill.go). Guarded by
	// the engine's mu.
	asked []asked
	// filming is set while the tab is filmed for a take (film.go): it keeps the take's size.
	filming bool
}

// New returns an Engine. Nothing is installed or started until it is used.
func New(cfg Config) *Engine {
	if cfg.Clock == nil {
		cfg.Clock = platform.SystemClock{}
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	return &Engine{cfg: cfg, sessions: map[string]*session{}}
}

func (e *Engine) download(ctx context.Context) (string, string, error) {
	in := installer{dir: e.cfg.Dir}

	binary, err := in.install(ctx, agentBrowser())
	if err != nil {
		return "", "", err
	}

	chrome, err := in.install(ctx, chromeForTesting())
	if err != nil {
		return "", "", err
	}

	return binary, chrome, nil
}

// Tools lists the tools an agent is offered.
func (e *Engine) Tools(ctx context.Context) ([]Tool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := e.installed(ctx); err != nil {
		return nil, err
	}

	return e.catalog.tools, nil
}

// Call runs one tool for an agent, in the agent's own tab, and returns
// agent-browser's answer: an MCP tool result.
func (e *Engine) Call(ctx context.Context, agent, tool string, arguments json.RawMessage) (json.RawMessage, error) {
	// While the owner holds the agent's tab none of its calls runs, and one that was running when the owner took
	// it is answered as if it had not: what it read may be what the owner typed.
	if e.holds.holding(agent) {
		return refusal(), nil
	}

	// A tab is not brought to the front while the call runs: it takes the focus from the agent's page. The call
	// waits for a move queued before it (front.go), and the hold is entered after that wait.
	if err := e.focus.enter(ctx); err != nil {
		return nil, err
	}

	hold, ok := e.holds.enter(agent)
	if !ok {
		e.focus.leave()

		return refusal(), nil
	}

	result, err := e.call(ctx, agent, tool, arguments, hold)

	e.focus.leave()

	if hold.Leave() {
		return refusal(), nil
	}

	return result, err
}

// refusal is the answer to an agent's call while the owner holds its tab.
func refusal() json.RawMessage {
	//nolint:errchkjson // Strings and a boolean.
	raw, _ := json.Marshal(map[string]any{
		"content": []map[string]string{{"type": "text", "text": Refusal}}, "isError": true,
	})

	return raw
}

// call runs the tool once the agent's tab is its own; it runs nothing when the
// owner took the tab (hold) while the call waited for it: the hold is checked
// as the call is about to run, as T3 Code's SessionControl checks its owner
// again when a queued action runs (apps/server/src/preview/SessionControl.ts,
// action; review of PR #1233), and Call answers the refusal.
func (e *Engine) call(
	ctx context.Context, agent, tool string, arguments json.RawMessage, hold *ownerhold.Hold,
) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	s, cdp, cat, err := e.attach(ctx, agent)
	if err != nil {
		return nil, err
	}

	// A screenshot to be saved on the agent's machine is sent whole (issue #1059); save_to itself is the agent's
	// side's, and cat.arguments drops it.
	whole := SendsWhole(tool, arguments)

	arguments, err = cat.arguments(tool, arguments)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()

	// The session was released while this call waited for it: the agent gets a new one.
	for s.released {
		s.mu.Unlock()

		if s, cdp, _, err = e.attach(ctx, agent); err != nil {
			return nil, err
		}

		s.mu.Lock()
	}

	defer s.mu.Unlock()

	if held, _ := hold.State(); held {
		return nil, nil
	}

	// A session's first command makes its tab. `open` does; anything else is given a blank tab first, so that it
	// never lands in another session's.
	if !s.opened && tool != toolOpen {
		if _, err := e.tool(ctx, s, cdp, toolOpen, json.RawMessage(`{"url":"`+blankPage+`"}`)); err != nil {
			return nil, err
		}
	}

	var result json.RawMessage
	if whole {
		result, err = e.savedShot(ctx, s, cdp, arguments)
	} else {
		result, err = e.tool(ctx, s, cdp, tool, arguments)
	}

	if err != nil {
		return nil, err
	}

	s.opened = true

	e.mu.Lock()
	s.used = e.cfg.Clock.Now()
	e.lastUsed = s.used
	e.mu.Unlock()

	return result, nil
}

// attach returns the agent's session, with Chrome running.
func (e *Engine) attach(ctx context.Context, agent string) (*session, string, *catalog, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if err := e.installed(ctx); err != nil {
		return nil, "", nil, err
	}

	if err := e.running(ctx); err != nil {
		return nil, "", nil, err
	}

	s, ok := e.sessions[agent]
	if !ok {
		s = &session{name: sessionName(agent), used: e.cfg.Clock.Now()}
		e.sessions[agent] = s
	}

	return s, e.cdp, e.catalog, nil
}

// installed has the programs and the catalog. The caller holds mu.
func (e *Engine) installed(ctx context.Context) error {
	if e.catalog != nil {
		return nil
	}

	binary, chrome, err := e.download(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	e.binary, e.chrome = binary, chrome

	for _, dir := range []string{e.home(), e.sockets(), e.profile()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
	}

	listed, err := e.listTools(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	cat, err := newCatalog(listed)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	e.catalog = &cat

	return nil
}

// running has Chrome up and its address known. The caller holds mu.
func (e *Engine) running(ctx context.Context) error {
	now := e.cfg.Clock.Now()

	// A Chrome left by an earlier control plane holds tabs of agents this one does not know: it is closed, and
	// the profile on disk keeps the sign-ins.
	if !e.cleared {
		_, _ = e.cli(ctx, hostSession, "", "close")

		bound, _ := filepath.Glob(filepath.Join(e.sockets(), "*"+boundTab))
		for _, file := range bound {
			e.end(ctx, strings.TrimSuffix(filepath.Base(file), boundTab), "")
		}

		e.cleared = true
	}

	if e.cdp != "" && now.Sub(e.checked) < hostChecked {
		return nil
	}

	if e.cdp != "" {
		if address := e.address(ctx); address == e.cdp {
			e.checked = now
			e.identified(ctx)

			return nil
		}

		// Chrome is gone, and every tab with it.
		e.cfg.Logger.WarnContext(ctx, "the browser was gone and is started again",
			slog.String("event", "browser.restarted"), slog.Int("sessions", len(e.sessions)))
		e.forget(ctx)
	}

	// Chrome is never started without its gate: it would reach the control plane's own machine and network.
	if err := e.gated(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	out, err := e.cli(ctx, hostSession, "",
		"--profile", e.profile(), "--executable-path", e.chrome, "open", blankPage)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	if out.Code != 0 {
		text := string(out.Stdout) + string(out.Stderr)
		if hint := sandboxHint(text); hint != "" {
			return fmt.Errorf("%w: %s", ErrUnavailable, hint)
		}

		return fmt.Errorf("%w: Chrome did not start: %s", ErrUnavailable, lastLine(text))
	}

	if e.cdp = e.address(ctx); e.cdp == "" {
		return fmt.Errorf("%w: Chrome started and gave no address", ErrUnavailable)
	}

	e.devToolsPort.Store(portOf(e.cdp))
	e.checked, e.lastUsed = now, now
	e.cfg.Logger.InfoContext(ctx, "the browser started", slog.String("event", "browser.started"))
	e.identified(ctx)

	return nil
}

// identified has the identity's sidecar attached to the running Chrome
// (sidecar.go), again when it was dropped. A browser without it still
// browses, so a failure is logged and tried again at the next check
// (OpenMausBot's browser-runtime.ts, launched). The caller holds mu.
func (e *Engine) identified(ctx context.Context) {
	if e.sidecar != nil {
		select {
		case <-e.sidecar.done():
			e.sidecar = nil
		default:
			return
		}
	}

	if e.identity == nil {
		return
	}

	s, err := startSidecar(ctx, e.cdp, *e.identity, languageList(e.cfg.Language))
	if err != nil {
		e.cfg.Logger.WarnContext(ctx, "the browser's identity could not be applied",
			slog.String("event", "browser.identity_failed"), slog.Any("err", err))

		return
	}

	e.sidecar = s
}

// gated has the gate open and Chrome's launch settings made for it, as
// OpenMausBot's engine does (server/browser-engine.ts, agentBrowserEgressEnv),
// with the browser's identity read from it (identity.go). The caller holds mu.
func (e *Engine) gated(ctx context.Context) error {
	if e.gate == nil {
		//nolint:contextcheck // The gate outlives the call that first needs it.
		gate, err := egress.Open(egress.Rules{Allow: e.cfg.Allow, OwnPort: e.ownPort}, e.refused)
		if err != nil {
			return err
		}

		e.gate = gate
		e.gatePort.Store(uint32(gate.Port()))
	}

	if e.launch != nil {
		return nil
	}

	proxy, bypass, args := e.gate.ChromeSettings()

	// Chrome is not started without its identity, which is read until it can be: a binary that cannot be
	// read cannot be started either, and says why (OpenMausBot fails the call too: launcher.ts, ready).
	id, err := e.identityOf(ctx, append([]string{"--proxy-server=" + proxy}, args...))
	if err != nil {
		return err
	}

	args = append(args, identityArgs(id, e.cfg.Language)...)
	if e.cfg.NoSandbox {
		args = append(args, "--no-sandbox")
	}

	e.identity = &id
	e.launch = []string{
		"AGENT_BROWSER_PROXY=" + proxy,
		"AGENT_BROWSER_PROXY_BYPASS=" + bypass,
		// agent-browser 0.42 reads one argument a line, so the user agent's commas stay in it (cli/src/flags.rs).
		"AGENT_BROWSER_ARGS=" + strings.Join(args, "\n"),
	}

	return nil
}

// ownPort reports a port of the control plane's or the browser's own.
func (e *Engine) ownPort(port uint16) bool {
	// A session's stream takes input for its tab from anything that reaches it (OpenMausBot's registry.ts,
	// agentBrowserStreamPorts).
	return slices.Contains(e.cfg.OwnPorts, port) ||
		uint32(port) == e.gatePort.Load() || uint32(port) == e.devToolsPort.Load() ||
		slices.Contains(e.streamPorts(), port)
}

func (e *Engine) refused(host string, port uint16, reason egress.Refusal) {
	e.cfg.Logger.Warn("the browser was refused a connection", slog.String("event", "browser.refused"),
		slog.String("host", host), slog.Int("port", int(port)), slog.String("reason", string(reason)))
}

// portOf is the port in Chrome's DevTools address, or 0.
func portOf(address string) uint32 {
	parsed, err := url.Parse(address)
	if err != nil {
		return 0
	}

	port, err := strconv.ParseUint(parsed.Port(), 10, 16)
	if err != nil {
		return 0
	}

	return uint32(port)
}

// address is Chrome's DevTools address, or empty when Chrome is not up. The
// command that asks never starts a browser.
func (e *Engine) address(ctx context.Context) string {
	out, err := e.cli(ctx, hostSession, "", "get", "cdp-url")
	if err != nil || out.Code != 0 {
		return ""
	}

	if line := lastLine(string(out.Stdout)); strings.HasPrefix(line, "ws://") || strings.HasPrefix(line, "wss://") {
		return line
	}

	return ""
}

// forget drops every session after Chrome went away. The caller holds mu.
func (e *Engine) forget(ctx context.Context) {
	for agent, s := range e.sessions {
		e.end(ctx, s.name, e.cdp)

		delete(e.sessions, agent)
	}

	if e.sidecar != nil {
		e.sidecar.close()
		e.sidecar = nil
	}

	e.cdp = ""
}

// end closes a session and drops its hold on its tab. agent-browser keeps a
// pinned session's tab in a file that outlives the session on purpose
// (cli/src/native/tab_binding.rs), and answers `tab_gone` to every command
// once that tab is closed: a session the engine ended starts anew the next
// time its agent calls.
func (e *Engine) end(ctx context.Context, name, cdp string) {
	_, _ = e.cli(ctx, name, cdp, "close")

	if name != hostSession {
		_ = os.Remove(filepath.Join(e.sockets(), name+boundTab))
	}
}

// tool runs one MCP tool of agent-browser in a session.
func (e *Engine) tool(
	ctx context.Context, s *session, cdp, tool string, arguments json.RawMessage,
) (json.RawMessage, error) {
	answer, err := e.answer(ctx, s, cdp, tool, arguments, maxResultBytes)
	if err != nil {
		return nil, err
	}

	return answer.result()
}

// toolAnswer is what an agent is given of agent-browser's answer to a tool, and where a screenshot was saved.
type toolAnswer struct {
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"isError"`
	// Structured is agent-browser's structuredContent: its command's response, whose data names the file a
	// screenshot was saved in (cli/src/mcp.rs, tool_result_from_run).
	Structured struct {
		Response struct {
			Data struct {
				Path string `json:"path"`
			} `json:"data"`
		} `json:"response"`
	} `json:"structuredContent"`
}

// result is the answer an agent is given: what the tool says and whether it failed. The rest of agent-browser's
// answer describes the engine itself: how Chrome was launched, and where.
func (a toolAnswer) result() (json.RawMessage, error) {
	result, err := json.Marshal(map[string]any{"content": a.Content, "isError": a.IsError})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	return result, nil
}

// answer runs one MCP tool of agent-browser in a session and reads its answer, of at most limit bytes.
func (e *Engine) answer(
	ctx context.Context, s *session, cdp, tool string, arguments json.RawMessage, limit int,
) (toolAnswer, error) {
	out, err := run(ctx, command{
		Path: e.binary, Args: []string{"mcp", "call", tool, "-", "--tools", "core"},
		Env: e.env(s.name, cdp), Stdin: string(arguments), Limit: limit,
	})
	if err != nil {
		return toolAnswer{}, fmt.Errorf("%w: running %s: %w", ErrUnavailable, tool, err)
	}

	line := bytes.TrimSpace(out.Stdout)
	if len(line) > limit {
		return toolAnswer{}, fmt.Errorf("%s answered more than %d MB", tool, limit>>20)
	}

	// 0 is an answer and 1 an answer that reports a failure to the agent; both are the tool's result. 2 is a
	// call agent-browser did not take (cli/src/mcp.rs, run_mcp_call).
	if out.Code == 0 || out.Code == 1 {
		var answer toolAnswer
		if err := json.Unmarshal(line, &answer); err != nil || len(answer.Content) == 0 {
			return toolAnswer{}, fmt.Errorf("%w: %s answered what is not a tool's result", ErrUnavailable, tool)
		}

		return answer, nil
	}

	var refused struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}

	if json.Unmarshal(line, &refused) == nil && refused.Error.Message != "" {
		return toolAnswer{}, fmt.Errorf("%w: %s", ErrBadArguments, refused.Error.Message)
	}

	return toolAnswer{}, fmt.Errorf("%w: %s ended with code %d: %s", ErrUnavailable, tool, out.Code,
		lastLine(string(out.Stderr)))
}

// listTools asks agent-browser's MCP server for its `core` tools. The server
// ends when its input does.
func (e *Engine) listTools(ctx context.Context) ([]Tool, error) {
	const asked = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18",` +
		`"capabilities":{},"clientInfo":{"name":"hypomnema","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"

	out, err := run(ctx, command{
		Path: e.binary, Args: []string{"mcp", "--tools", "core"}, Env: e.env(hostSession, ""), Stdin: asked,
	})
	if err != nil {
		return nil, fmt.Errorf("listing agent-browser's tools: %w", err)
	}

	lines := bufio.NewScanner(bytes.NewReader(out.Stdout))
	lines.Buffer(make([]byte, 64<<10), maxResultBytes)

	for lines.Scan() {
		var answer struct {
			ID     int `json:"id"`
			Result struct {
				Tools []Tool `json:"tools"`
			} `json:"result"`
		}

		if json.Unmarshal(lines.Bytes(), &answer) == nil && answer.ID == 2 && len(answer.Result.Tools) > 0 {
			return answer.Result.Tools, nil
		}
	}

	return nil, fmt.Errorf("agent-browser listed no tools: %s", lastLine(string(out.Stderr)))
}

// cli runs an agent-browser command in a session; cdp attaches the session
// to the shared Chrome and is empty for the session that launches it.
func (e *Engine) cli(ctx context.Context, name, cdp string, args ...string) (output, error) {
	return run(ctx, command{Path: e.binary, Args: args, Env: e.env(name, cdp)})
}

// env is what agent-browser is run with. Nothing of the control plane's own
// environment is passed on but PATH: it holds the vault's keys.
func (e *Engine) env(name, cdp string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + e.home(),
		"AGENT_BROWSER_SOCKET_DIR=" + e.sockets(),
		"AGENT_BROWSER_SESSION=" + name,
		// The engine ends what is idle; agent-browser's own hour would end a daemon under a tab still in use.
		"AGENT_BROWSER_IDLE_TIMEOUT_MS=0",
		"AGENT_BROWSER_STREAM_QUALITY=" + streamQuality,
	}

	// Chrome tells time in the zone of the daemon that starts it, whichever command started that daemon.
	if e.cfg.TimeZone != "" {
		env = append(env, "TZ="+e.cfg.TimeZone)
	}

	if cdp != "" {
		env = append(env, "AGENT_BROWSER_CDP="+cdp, "AGENT_BROWSER_PIN_TAB=1")
	}

	// Every command of the session that launches Chrome carries the launch settings: agent-browser starts
	// Chrome again when a command's differ.
	if name == hostSession {
		env = append(env, e.launch...)
	}

	return env
}

func (e *Engine) home() string    { return filepath.Join(e.cfg.Dir, "home") }
func (e *Engine) sockets() string { return filepath.Join(e.cfg.Dir, "run") }
func (e *Engine) profile() string { return filepath.Join(e.cfg.Dir, "profile") }

// Release closes an agent's tab and ends its session. An agent with none is
// left alone.
func (e *Engine) Release(ctx context.Context, agent string) {
	e.mu.Lock()
	s, ok := e.sessions[agent]
	cdp := e.cdp

	delete(e.sessions, agent)
	e.mu.Unlock()

	if !ok {
		return
	}

	// After the agent's running call, so that it is not cut off mid-way.
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.opened {
		// A session's end leaves its tab open (tried on zm, 2026-11-12), so the tab is closed by itself first.
		_, _ = e.cli(ctx, s.name, cdp, "tab", "close")
	}

	e.end(ctx, s.name, cdp)
	s.released = true
}

// Sweep closes the tabs of agents that have been idle, and Chrome once it has
// had no tab for a while.
func (e *Engine) Sweep(ctx context.Context) {
	now := e.cfg.Clock.Now()

	e.expire(ctx)

	e.mu.Lock()

	var idle []string

	for agent, s := range e.sessions {
		if s.views == 0 && now.Sub(s.used) >= TabIdle {
			idle = append(idle, agent)
		}
	}

	e.mu.Unlock()

	for _, agent := range idle {
		e.Release(ctx, agent)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.cdp == "" || len(e.sessions) > 0 || now.Sub(e.lastUsed) < ChromeIdle {
		return
	}

	e.stop(ctx)
	e.cfg.Logger.InfoContext(ctx, "the idle browser was closed", slog.String("event", "browser.stopped"))
}

// expire gives each tab back to its agent when the owner's hold outlived its
// views or the owner's last input.
func (e *Engine) expire(ctx context.Context) {
	e.mu.Lock()
	ended := e.holds.expire(e.cfg.Clock.Now(), func(tab string) bool {
		_, open := e.sessions[tab]

		return open
	})
	e.mu.Unlock()

	for tab, reason := range ended {
		e.released(ctx, tab, reason)
	}
}

// stop closes Chrome. The caller holds mu.
func (e *Engine) stop(ctx context.Context) {
	e.forget(ctx)

	_, _ = e.cli(ctx, hostSession, "", "close")
}

// Run sweeps until ctx ends, then closes Chrome.
func (e *Engine) Run(ctx context.Context) {
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()

	hold := time.NewTicker(ownerhold.CheckEvery)
	defer hold.Stop()

	for {
		select {
		case <-ctx.Done():
			// The control plane is stopping: Chrome is closed with what time is given for that.
			closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()

			e.Close(closing)

			return
		case <-tick.C:
			e.Sweep(ctx)
		case <-hold.C:
			e.expire(ctx)
		}
	}
}

// Close ends every session, Chrome and its gate.
func (e *Engine) Close(ctx context.Context) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.binary != "" && e.cdp != "" {
		e.stop(ctx)
	}

	e.isolated.mu.Lock()
	for key, iso := range e.isolated.all {
		iso.conn.close()
		delete(e.isolated.all, key)
	}
	e.isolated.mu.Unlock()

	if e.gate != nil {
		e.gate.Close()

		e.gate, e.launch = nil, nil
	}
}

// Status is what the engine is doing.
type Status struct {
	Installed bool
	Running   bool
	// Chrome names the browser the engine runs, by its pinned version.
	Chrome string
	// Agents are the agents that hold a tab.
	Agents []string
}

// Status reports the engine's state without starting anything.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()

	st := Status{
		Installed: e.catalog != nil, Running: e.cdp != "", Chrome: "Chrome for Testing " + chromeForTesting().Version,
	}
	for agent := range e.sessions {
		st.Agents = append(st.Agents, agent)
	}

	return st
}

var sessionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,47}$`)

// sessionName is the agent-browser session of an agent: the agent's own name
// when it is one a session may have, and a digest of it otherwise. The name
// is part of a socket's path, which is short.
func sessionName(agent string) string {
	if sessionPattern.MatchString(agent) && agent != hostSession {
		return agent
	}

	sum := sha256.Sum256([]byte(agent))

	return "a-" + hex.EncodeToString(sum[:12])
}

// lastLine is the last line of a program's output that says something, cut
// to a length fit for an error.
func lastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")

	line := strings.TrimSpace(lines[len(lines)-1])
	if len(line) > 300 {
		line = line[:300]
	}

	return line
}
