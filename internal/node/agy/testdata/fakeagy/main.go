// Command fakeagy stands in for the official agy in the package's tests: a scripted ACP server on stdin and stdout,
// and `-p /usage`, as 9router-go's tests script theirs (internal/acp/agy/client_test.go, pool_test.go,
// turn_banner_test.go). FAKE_AGY_MODE picks the script. internal/node/acp's tests run it as a native worker (issue
// #1956): mode worker calls the tools server's finish, as a worker that did its task does.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

var (
	out       = bufio.NewWriter(os.Stdout)
	outMu     sync.Mutex
	prompts   int
	cancels   = map[string]chan struct{}{}
	permResps = map[string]chan permOutcome{}
	mu        sync.Mutex
)

type permOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId"`
}

type mcpServer struct {
	cmd  string
	args []string
}

func write(format string, args ...any) {
	outMu.Lock()
	defer outMu.Unlock()

	fmt.Fprintf(out, format+"\n", args...)
	out.Flush()
}

func chunk(sid, kind, text string) {
	b, _ := json.Marshal(text)
	write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":%q,`+
		`"content":{"type":"text","text":%s}}}}`, sid, kind, b)
}

func logLine(line string) {
	if path := os.Getenv("FAKE_AGY_LOG"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintln(f, line)
			f.Close()
		}
	}
}

func flagValue(args []string, name string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == name && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(args[i], name+"="); ok {
			return v
		}
	}

	return ""
}

func writeLogFile(path, line string) {
	if path == "" {
		fmt.Fprintln(os.Stderr, line)

		return
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		fmt.Fprintln(f, line)
		f.Close()
	}
}

// validFlatRelayAgent checks the flat agent layout (<geminiDir>/config/agents/<name>.md) and omp's frontmatter.
func validFlatRelayAgent(geminiDir, name string) bool {
	if geminiDir == "" || name == "" {
		return false
	}

	raw, err := os.ReadFile(filepath.Join(geminiDir, "config", "agents", name+".md"))
	if err != nil {
		return false
	}

	s := string(raw)
	for _, want := range []string{
		"name: " + name,
		"mainAgent: true",
		"subagent: false",
		"tools: []",
		"inheritCustomizations: false",
		"excludeDefaultComponents: true",
	} {
		if !strings.Contains(s, want) {
			return false
		}
	}

	return !strings.Contains(s, "inheritMcp: false")
}

type ideClient struct {
	w     io.WriteCloser
	r     io.ReadCloser
	in    *bufio.Reader
	close func()
	mu    sync.Mutex
	tools []string
}

func dialIDEMCP(port string, useNC bool) (*ideClient, error) {
	var (
		w      io.WriteCloser
		r      io.ReadCloser
		closer func()
	)

	if useNC {
		cmd := exec.Command("nc", "127.0.0.1", port)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdin.Close()

			return nil, err
		}

		if err := cmd.Start(); err != nil {
			_ = stdin.Close()

			return nil, err
		}

		w, r = stdin, stdout
		closer = func() {
			_ = stdin.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		}
	} else {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 2*time.Second)
		if err != nil {
			return nil, err
		}

		w, r = conn, conn
		closer = func() { _ = conn.Close() }
	}

	c := &ideClient{w: w, r: r, in: bufio.NewReaderSize(r, 1<<20), close: closer}
	if _, err := c.call(1, "initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "fakeagy", "version": "1.5.24"},
		"capabilities":    map[string]any{},
	}); err != nil {
		closer()

		return nil, err
	}

	// Send notification (no id) like real agy does; bridge must not reply to it.
	_, _ = fmt.Fprintln(w, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)

	res, err := c.call(2, "tools/list", map[string]any{})
	if err != nil {
		closer()

		return nil, err
	}

	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(res, &listed)
	for _, t := range listed.Tools {
		c.tools = append(c.tools, t.Name)
	}

	return c, nil
}

func (c *ideClient) call(id int, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if _, err := c.w.Write(append(payload, '\n')); err != nil {
		return nil, err
	}

	line, err := c.in.ReadBytes('\n')
	if err != nil {
		return nil, err
	}

	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("mcp error: %s", resp.Error.Message)
	}

	return resp.Result, nil
}

func fakeVersion(mode string) string {
	if v, ok := os.LookupEnv("FAKE_AGY_VERSION"); ok {
		return v
	}

	if mode == "old" {
		return "1.4.0"
	}

	return "1.5.23"
}

func main() {
	mode := os.Getenv("FAKE_AGY_MODE")

	if len(os.Args) > 1 && os.Args[1] == "--version" {
		version := fakeVersion(mode)
		logLine("version " + version)

		if os.Getenv("FAKE_AGY_VERSION_EXIT") != "" {
			os.Exit(1)
		}

		fmt.Println(version)

		return
	}

	if len(os.Args) > 1 && os.Args[1] == "-p" {
		logLine("usage " + strings.Join(os.Args[1:], " ") + " HOME=" + os.Getenv("HOME"))
		fmt.Println("some log noise")
		fmt.Println(os.Getenv("FAKE_AGY_USAGE"))

		if os.Getenv("FAKE_AGY_USAGE_EXIT") != "" {
			os.Exit(1)
		}

		return
	}

	geminiDir := flagValue(os.Args[1:], "--gemini-dir")
	agentName := flagValue(os.Args[1:], "--agent")
	idePort := flagValue(os.Args[1:], "--ide-mcp-port")
	logFile := flagValue(os.Args[1:], "--log-file")

	if path := os.Getenv("FAKE_AGY_PID"); path != "" {
		_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}

	logLine("start " + strings.Join(os.Args[1:], " ") + " HOME=" + os.Getenv("HOME") + " GEMINI_API_KEY=" +
		os.Getenv("GEMINI_API_KEY") + " SSH_CONNECTION=" + os.Getenv("SSH_CONNECTION") + " UPDATE=" +
		os.Getenv("AGY_CLI_DISABLE_AUTO_UPDATE") + " GATEWAY_KEY=" + os.Getenv("HYPOMNEMA_MODEL_KEY"))

	sessions := 0
	tools := map[string]string{}
	mcpServers := map[string]mcpServer{}
	var ide *ideClient
	defer func() {
		if ide != nil && ide.close != nil {
			ide.close()
		}
	}()
	in := bufio.NewReaderSize(os.Stdin, 1<<20)

	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}

		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result struct {
				Outcome permOutcome `json:"outcome"`
			} `json:"result"`
		}

		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}

		id := string(m.ID)

		switch m.Method {
		case "initialize":
			if mode == "stall-init" {
				logLine("initialize")
				select {}
			}

			version := fakeVersion(mode)

			caps := `"loadSession":true`
			if os.Getenv("FAKE_AGY_CAP_IMAGE") == "0" {
				caps += `,"promptCapabilities":{"image":false,"audio":false,"embeddedContext":true}`
			} else {
				caps += `,"promptCapabilities":{"image":true,"audio":false,"embeddedContext":true}`
			}
			if os.Getenv("FAKE_AGY_CAP_RESUME") != "" {
				caps += `,"sessionCapabilities":{"resume":{}}`
			}

			write(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentInfo":{"name":"Antigravity ACP Server",`+
				`"version":%q},"agentCapabilities":{%s}}}`, id, version, caps)
		case "session/new":
			var p struct {
				Cwd        string `json:"cwd"`
				MCPServers []struct {
					URL     string   `json:"url"`
					Command string   `json:"command"`
					Args    []string `json:"args"`
				} `json:"mcpServers"`
			}

			_ = json.Unmarshal(m.Params, &p)
			sessions++
			sid := fmt.Sprintf("s-%d", sessions)

			if len(p.MCPServers) > 0 {
				mcpServers[sid] = mcpServer{cmd: p.MCPServers[0].Command, args: p.MCPServers[0].Args}

				// A worker's tools server is a stdio server, `<node> mcp --dir D`: D is where finish is written.
				if args := p.MCPServers[0].Args; len(args) == 3 {
					tools[sid] = args[2]
				}
			}

			if mode == "missing-agent" || ((mode == "flat-only" || mode == "exec-nc") && !validFlatRelayAgent(geminiDir, agentName)) {
				writeLogFile(logFile, fmt.Sprintf(
					"W1205 00:00:00.000000 1 session_handlers.go:91] Agent %q not found, falling back to default",
					agentName))
			}

			if ide == nil && idePort != "" {
				if c, err := dialIDEMCP(idePort, mode == "exec-nc"); err == nil {
					ide = c
				}
			}

			logLine(fmt.Sprintf("session/new %s cwd=%s tools=%s mcp=%d", sid, p.Cwd, tools[sid], len(p.MCPServers)))
			if mode == "stall-session" {
				select {}
			}
			write(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q}}`, id, sid)
		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}

			_ = json.Unmarshal(m.Params, &p)
			logLine("set_model " + p.ModelID)
			if mode == "stall-model" {
				select {}
			}

			if mode == "unknown-model" {
				write(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Unknown model ID: %s"}}`, id, p.ModelID)

				continue
			}

			write(`{"jsonrpc":"2.0","id":%s,"result":{}}`, id)
		case "session/load", "session/resume":
			var p struct {
				SessionID  string `json:"sessionId"`
				MCPServers []struct {
					Command string   `json:"command"`
					Args    []string `json:"args"`
				} `json:"mcpServers"`
			}

			_ = json.Unmarshal(m.Params, &p)

			if len(p.MCPServers) > 0 {
				mcpServers[p.SessionID] = mcpServer{cmd: p.MCPServers[0].Command, args: p.MCPServers[0].Args}
				if len(p.MCPServers[0].Args) == 3 {
					tools[p.SessionID] = p.MCPServers[0].Args[2]
				}
			}

			logLine(m.Method + " " + p.SessionID)
			if mode == "stall-session" {
				select {}
			}

			if errMsg := os.Getenv("FAKE_AGY_RESUME_ERROR"); errMsg != "" {
				write(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":%q,"data":%q}}`,
					id, errMsg, errMsg+": "+p.SessionID)

				continue
			}

			// session/load replays the session's history as updates before it answers (ACP loadSession);
			// FAKE_AGY_LOAD_CHUNKS are the reply chunks it replays (issue #2047).
			if m.Method == "session/load" {
				var replayed []string
				_ = json.Unmarshal([]byte(os.Getenv("FAKE_AGY_LOAD_CHUNKS")), &replayed)

				for _, text := range replayed {
					chunk(p.SessionID, "agent_message_chunk", text)
				}
			}

			write(`{"jsonrpc":"2.0","id":%s,"result":{}}`, id)
		case "session/cancel":
			var p struct {
				SessionID string `json:"sessionId"`
			}

			_ = json.Unmarshal(m.Params, &p)
			logLine("cancel " + p.SessionID)

			mu.Lock()
			if c, ok := cancels[p.SessionID]; ok {
				close(c)
				delete(cancels, p.SessionID)
			}
			mu.Unlock()
		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}

			_ = json.Unmarshal(m.Params, &p)
			prompts++

			if dumpPath := os.Getenv("FAKE_AGY_PROMPT_FILE"); dumpPath != "" {
				var raw struct {
					Prompt json.RawMessage `json:"prompt"`
				}
				_ = json.Unmarshal(m.Params, &raw)
				_ = os.WriteFile(dumpPath, raw.Prompt, 0o600)
			}

			text := ""
			if len(p.Prompt) > 0 {
				text = p.Prompt[0].Text
			}

			logLine(fmt.Sprintf("prompt %s %q", p.SessionID, text))

			cancelled := make(chan struct{})

			mu.Lock()
			cancels[p.SessionID] = cancelled
			mu.Unlock()

			go prompt(mode, id, p.SessionID, text, prompts, tools[p.SessionID], ide, mcpServers[p.SessionID],
				cancelled)
		case "":
			if len(m.ID) == 0 {
				continue
			}

			mu.Lock()
			ch := permResps[id]
			delete(permResps, id)
			mu.Unlock()

			if ch != nil {
				ch <- m.Result.Outcome
			}
		}
	}
}

// ends counts the session/prompt results sent, for FAKE_AGY_TURN_USAGES.
var ends int

func end(id, stop string) {
	outMu.Lock()
	ends++
	n := ends
	outMu.Unlock()

	// FAKE_AGY_TURN_USAGES is a JSON array of usage blocks, the nth for the nth session/prompt result (issue #2118).
	var usages []json.RawMessage
	if json.Unmarshal([]byte(os.Getenv("FAKE_AGY_TURN_USAGES")), &usages) == nil && n <= len(usages) {
		write(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":%q,"usage":%s}}`, id, stop, usages[n-1])

		return
	}

	// FAKE_AGY_TURN_USAGE is the usage block of a session/prompt result, as agy 1.5.x reports it.
	if u := os.Getenv("FAKE_AGY_TURN_USAGE"); u != "" {
		write(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":%q,"usage":%s}}`, id, stop, u)

		return
	}

	write(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":%q}}`, id, stop)
}

func fakeChunks() []string {
	var chunks []string
	_ = json.Unmarshal([]byte(os.Getenv("FAKE_AGY_CHUNKS")), &chunks)

	return chunks
}

func prompt(mode, id, sid, text string, n int, toolsDir string, ide *ideClient, mcp mcpServer,
	cancelled chan struct{},
) {
	switch mode {
	case "worker-ask":
		promptWorkerAsk(id, sid, text, n, toolsDir, mcp, cancelled)
		return
	case "permission":
		reqRaw := os.Getenv("FAKE_AGY_PERMISSION_REQ")
		if reqRaw == "" {
			reqRaw = `{"sessionId":"` + sid + `","toolCall":{"toolCallId":"call_1","title":"Run command: ls","kind":"execute","status":"pending"},"options":[{"optionId":"allow","name":"Allow","kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		}

		ch := make(chan permOutcome, 1)

		mu.Lock()
		permResps["77"] = ch
		mu.Unlock()

		write(`{"jsonrpc":"2.0","id":77,"method":"session/request_permission","params":%s}`, reqRaw)

		// FAKE_AGY_IGNORE_CANCEL=1 is an agy that takes a cancelled permission and the session/cancel after it but
		// keeps its process alive and never answers session/prompt (issue #2042).
		ignoreCancel := os.Getenv("FAKE_AGY_IGNORE_CANCEL") == "1"

		select {
		case resp := <-ch:
			logLine(strings.TrimSpace("permission " + resp.Outcome + " " + resp.OptionID))

			if resp.Outcome != "selected" && ignoreCancel {
				logLine("permission cancel ignored")
				select {}
			}

			if resp.Outcome == "selected" {
				if os.Getenv("FAKE_AGY_NO_FINISH") != "1" {
					_ = bridge.Finish(toolsDir, bridge.Final{
						Summary: "permission " + resp.OptionID,
					})
				}

				end(id, "end_turn")

				return
			}

			end(id, "cancelled")
		case <-cancelled:
			logLine("permission cancelled-by-turn")

			if ignoreCancel {
				logLine("permission cancel ignored")
				select {}
			}

			end(id, "cancelled")
		case <-time.After(90 * time.Second):
			// Must clearly outlast the acp tests' agyPermissionWait (60 s): the runtime's deadline or the test's own
			// assertion fails first, never this timeout hiding it.
			logLine("permission fake-timeout")
			end(id, "cancelled")
		}
	case "worker-mcp-image":
		toolName := os.Getenv("FAKE_AGY_MCP_TOOL")
		if toolName == "" {
			toolName = "agent_browser_screenshot"
		}

		content, err := callStdioMCPTool(mcp, toolName)
		if err != nil {
			chunk(sid, "agent_message_chunk", "mcp error: "+err.Error())
			end(id, "end_turn")

			return
		}

		if resultPath := os.Getenv("FAKE_AGY_MCP_RESULT"); resultPath != "" {
			_ = os.WriteFile(resultPath, content, 0o600)
		}

		logLine("mcp-tool-result " + string(content))
		chunk(sid, "agent_message_chunk", "Saw image from "+toolName)

		if err := bridge.Finish(toolsDir, bridge.Final{Summary: "saw tool image"}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "worker":
		if delay, err := time.ParseDuration(os.Getenv("FAKE_AGY_PROMPT_DELAY")); err == nil && delay > 0 {
			select {
			case <-cancelled:
				end(id, "cancelled")

				return
			case <-time.After(delay):
			}
		}

		chunk(sid, "agent_message_chunk", "Done.")

		if err := bridge.Finish(toolsDir, bridge.Final{
			Summary: "added the button", Evidence: []nodeproto.Evidence{{Kind: "pull_request", Ref: "o/r#7"}},
		}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "banner":
		if prefix := os.Getenv("FAKE_AGY_BANNER_PREFIX"); prefix != "" {
			chunk(sid, "agent_message_chunk", prefix)
		}

		chunk(sid, "agent_message_chunk", os.Getenv("FAKE_AGY_BANNER"))

		if suffix := os.Getenv("FAKE_AGY_BANNER_SUFFIX"); suffix != "" {
			chunk(sid, "agent_message_chunk", suffix)
		}

		end(id, "end_turn")
	case "prompt-error":
		write(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"Internal error","data":%q}}`,
			id, os.Getenv("FAKE_AGY_PROMPT_ERROR"))
	case "chunks":
		for _, text := range fakeChunks() {
			chunk(sid, "agent_message_chunk", text)
		}

		end(id, "end_turn")
	case "worker-chunks":
		for _, text := range fakeChunks() {
			chunk(sid, "agent_message_chunk", text)
		}

		if err := bridge.Finish(toolsDir, bridge.Final{
			Summary: "added the button", Evidence: []nodeproto.Evidence{{Kind: "pull_request", Ref: "o/r#7"}},
		}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "status":
		if strings.Contains(text, "Continue and finish") {
			chunk(sid, "agent_message_chunk", "the real answer")
		} else {
			chunk(sid, "agent_message_chunk", "Checking model and configuration in the background...")
		}

		end(id, "end_turn")
	case "status-always":
		chunk(sid, "agent_message_chunk", "Checking model and configuration in the background...")
		end(id, "end_turn")
	case "worker-status-then-finish":
		if n == 1 {
			chunk(sid, "agent_message_chunk", "Checking model and configuration in the background...")
			end(id, "end_turn")

			return
		}

		write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
			`"tool_call","toolCallId":"t1","title":"Read file: main.go","kind":"read","status":"in_progress"}}}`, sid)
		chunk(sid, "agent_message_chunk", "Done.")

		if err := bridge.Finish(toolsDir, bridge.Final{Summary: "finished after nudge"}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "worker-status-then-work":
		if n == 1 {
			chunk(sid, "agent_message_chunk", "Checking model and configuration in the background...")
			end(id, "end_turn")

			return
		}

		write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
			`"tool_call","toolCallId":"t1","title":"Read file: main.go","kind":"read","status":"in_progress"}}}`, sid)
		chunk(sid, "agent_message_chunk", "Checking model and configuration in the background...")
		end(id, "end_turn")
	case "worker-status-with-tool":
		write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
			`"tool_call","toolCallId":"t1","title":"Edit file: runner.go","kind":"edit","status":"in_progress"}}}`, sid)
		chunk(sid, "agent_message_chunk", "Checking model and configuration in the background...")
		end(id, "end_turn")
	case "worker-status-with-report":
		chunk(sid, "agent_message_chunk",
			"Checking model and configuration in the background...\nUpdated runner.go and verified the tests.")
		end(id, "end_turn")
	case "worker-status-with-finish":
		chunk(sid, "agent_message_chunk", "Checking model and configuration in the background...")

		if err := bridge.Finish(toolsDir, bridge.Final{Summary: "shipped fix"}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "worker-not-found-then-finish":
		if n == 1 {
			write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
				`"tool_call","toolCallId":"t1","title":"Read file: main.go","kind":"read","status":"completed"}}}`, sid)
			chunk(sid, "agent_message_chunk", "\u26a0 NOT_FOUND (code 404): Requested entity was not found.")
			end(id, "end_turn")

			return
		}

		chunk(sid, "agent_message_chunk", "Recovered and finished.")

		if err := bridge.Finish(toolsDir, bridge.Final{Summary: "finished after not-found continue"}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "worker-not-found-always":
		chunk(sid, "agent_message_chunk", "\u26a0 NOT_FOUND (code 404): Requested entity was not found.")
		end(id, "end_turn")
	case "worker-not-found-other":
		chunk(sid, "agent_message_chunk", "\u26a0 NOT_FOUND (code 404): Different detail.")
		end(id, "end_turn")
	case "worker-background-command":
		// agy 1.5.10+ keeps session/prompt open while a non-daemon run_command runs in the background
		// (Orca antigravity-dialect.ts:253-254, acp-antigravity-background-tasks.test.ts:44-140).
		write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
			`"tool_call","toolCallId":"call_bg","name":"run_command","kind":"execute","status":"in_progress",`+
			`"title":"make verify","rawInput":{"CommandLine":"make verify","WaitMsBeforeAsync":500}}}}`, sid)
		chunk(sid, "agent_message_chunk", "Checking the build in the background...")
		logLine("background-started " + sid)

		if gate := os.Getenv("FAKE_AGY_GATE"); gate != "" {
			for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); {
				if _, err := os.Stat(gate); err == nil {
					break
				}

				select {
				case <-cancelled:
					end(id, "cancelled")

					return
				case <-time.After(10 * time.Millisecond):
				}
			}
		} else if delay, err := time.ParseDuration(os.Getenv("FAKE_AGY_PROMPT_DELAY")); err == nil && delay > 0 {
			select {
			case <-cancelled:
				end(id, "cancelled")

				return
			case <-time.After(delay):
			}
		}

		write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
			`"tool_call_update","toolCallId":"call_bg","name":"run_command","kind":"execute","status":"completed",`+
			`"rawOutput":{"output":"Command exited with code 0.\n\nCommand output:\nBG_DONE_MARKER\r\n","exit_code":0},`+
			`"content":[{"type":"content","content":{"type":"text",`+
			`"text":"Command exited with code 0.\n\nCommand output:\nBG_DONE_MARKER\r\n"}}]}}}`, sid)

		if os.Getenv("FAKE_AGY_NO_FINISH") != "1" {
			if err := bridge.Finish(toolsDir, bridge.Final{Summary: "BG_DONE_MARKER"}); err != nil {
				chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
			}
		}

		end(id, "end_turn")
	case "worker-background-notice-only":
		// Gap 9 contrast case: same background notice phrasing as worker-background-command, with no command running.
		if n == 1 {
			chunk(sid, "agent_message_chunk", "Checking the build in the background...")
			end(id, "end_turn")

			return
		}

		if err := bridge.Finish(toolsDir, bridge.Final{Summary: "finished after nudge"}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "thinking":
		chunk(sid, "agent_thought_chunk", "let me think")
		chunk(sid, "agent_message_chunk", "PONG")
		end(id, "end_turn")
	case "pool":
		chunk(sid, "agent_message_chunk", "OK:"+sid)
		end(id, "end_turn")
	case "echo":
		chunk(sid, "agent_message_chunk", text)
		end(id, "end_turn")
	case "gate":
		// A prompt that asks for QUOTA meets the quota notice; any other runs until the file FAKE_AGY_GATE exists.
		if strings.Contains(text, "QUOTA") {
			chunk(sid, "agent_message_chunk", "⚠ Individual quota reached. Resets in 1h.")
			end(id, "end_turn")

			return
		}

		chunk(sid, "agent_message_chunk", "working")

		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
			if _, err := os.Stat(os.Getenv("FAKE_AGY_GATE")); err == nil {
				break
			}

			select {
			case <-cancelled:
				end(id, "cancelled")

				return
			case <-time.After(10 * time.Millisecond):
			}
		}

		end(id, "end_turn")
	case "slow":
		chunk(sid, "agent_message_chunk", "partial")

		select {
		case <-cancelled:
			end(id, "cancelled")
		case <-time.After(20 * time.Second):
			end(id, "end_turn")
		}
	case "native":
		// A built-in tool of agy's own: a command run on the node.
		write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
			`"tool_call","toolCallId":"t1","title":"Run command: ls","kind":"execute","status":"in_progress"}}}`, sid)

		select {
		case <-cancelled:
			end(id, "cancelled")
		case <-time.After(5 * time.Second):
			chunk(sid, "agent_message_chunk", "ran it")
			end(id, "end_turn")
		}
	case "missing-agent":
		chunk(sid, "agent_message_chunk", "ran on default agent")
		end(id, "end_turn")
	case "flat-only", "exec-nc", "tool":
		if ide == nil || len(ide.tools) == 0 {
			chunk(sid, "agent_message_chunk", "no tools offered")
			end(id, "end_turn")

			return
		}

		res, err := ide.call(7+n, "tools/call", map[string]any{
			"name":      ide.tools[0],
			"arguments": map[string]any{"city": "Hanoi"},
			"_meta":     map[string]any{"antigravity.google/conversation_id": sid},
		})
		if err != nil {
			chunk(sid, "agent_message_chunk", "no bridge: "+err.Error())
			end(id, "end_turn")

			return
		}

		var answer struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		_ = json.Unmarshal(res, &answer)

		said := ""
		if len(answer.Content) > 0 {
			said = answer.Content[0].Text
		}

		// FAKE_AGY_IGNORE_CANCEL: the prompt is never answered, canceled or not (issue #2106).
		if os.Getenv("FAKE_AGY_IGNORE_CANCEL") != "" {
			logLine("prompt left unanswered")

			return
		}

		select {
		case <-cancelled:
			end(id, "cancelled")
		case <-time.After(300 * time.Millisecond):
			chunk(sid, "agent_message_chunk", "the tool said: "+said)
			end(id, "end_turn")
		}
	default: // hello
		chunk(sid, "agent_message_chunk", "Hello ")
		chunk(sid, "agent_message_chunk", "world")
		end(id, "end_turn")
	}

	_ = n
}

func callStdioMCPTool(spec mcpServer, toolName string) (json.RawMessage, error) {
	if spec.cmd == "" {
		return nil, fmt.Errorf("session/new provided no stdio mcpServer command")
	}

	cmd := exec.Command(spec.cmd, spec.args...)
	inW, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	outR, err := cmd.StdoutPipe()
	if err != nil {
		_ = inW.Close()

		return nil, err
	}

	if err := cmd.Start(); err != nil {
		_ = inW.Close()
		_ = outR.Close()

		return nil, err
	}

	defer func() {
		_ = inW.Close()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReaderSize(outR, 1<<20)

	send := func(msg map[string]any) error {
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}

		_, err = inW.Write(append(b, '\n'))

		return err
	}

	readResp := func(wantID int) (json.RawMessage, error) {
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				if err == io.EOF && len(line) == 0 {
					return nil, fmt.Errorf("mcp server closed before replying to id %d", wantID)
				}
				if err != io.EOF {
					return nil, err
				}
			}

			var resp struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &resp) != nil || resp.ID == nil {
				continue
			}

			if *resp.ID != wantID {
				continue
			}

			if resp.Error != nil {
				return nil, fmt.Errorf("mcp error: %s", resp.Error.Message)
			}

			return resp.Result, nil
		}
	}

	if err := send(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "fakeagy", "version": "1.5.24"},
		},
	}); err != nil {
		return nil, err
	}

	if _, err := readResp(1); err != nil {
		return nil, err
	}

	if err := send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized", "params": map[string]any{}}); err != nil {
		return nil, err
	}

	if err := send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}}); err != nil {
		return nil, err
	}

	if _, err := readResp(2); err != nil {
		return nil, err
	}

	if err := send(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": toolName, "arguments": map[string]any{}},
	}); err != nil {
		return nil, err
	}

	res, err := readResp(3)
	if err != nil {
		return nil, err
	}

	var toolRes struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(res, &toolRes); err != nil {
		return nil, err
	}

	return toolRes.Content, nil
}

type mcpAskResult struct {
	text    string
	isError bool
}

func promptWorkerAsk(id, sid, text string, n int, toolsDir string, srv mcpServer, cancelled chan struct{}) {
	if n >= 2 {
		logLine(fmt.Sprintf("late prompt %d %q", n, text))
		if err := bridge.Finish(toolsDir, bridge.Final{
			Summary: "finished after late prompt: " + text,
		}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")

		return
	}

	if srv.cmd == "" {
		chunk(sid, "agent_message_chunk", "no mcp server")
		end(id, "end_turn")

		return
	}

	//nolint:gosec // The test's own MCP tools server binary.
	cmd := exec.CommandContext(context.Background(), srv.cmd, srv.args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		chunk(sid, "agent_message_chunk", "stdin pipe: "+err.Error())
		end(id, "end_turn")

		return
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		chunk(sid, "agent_message_chunk", "stdout pipe: "+err.Error())
		end(id, "end_turn")

		return
	}

	if err := cmd.Start(); err != nil {
		chunk(sid, "agent_message_chunk", "start mcp: "+err.Error())
		end(id, "end_turn")

		return
	}

	closeMCP := func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}

	sendMCP := func(v map[string]any) {
		raw, _ := json.Marshal(v)
		_, _ = stdin.Write(append(raw, '\n'))
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64<<10), 1<<20)

	sendMCP(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18"},
	})
	if !sc.Scan() {
		closeMCP()
		end(id, "end_turn")

		return
	}

	sendMCP(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	if os.Getenv("FAKE_AGY_EMIT_TOOL_CALL") != "0" {
		write(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":`+
			`"tool_call","toolCallId":"ask_1","title":"ask","status":"in_progress"}}}`, sid)
	}

	sendMCP(map[string]any{
		"jsonrpc": "2.0", "id": 10, "method": "tools/call",
		"params": map[string]any{
			"name":      "ask",
			"arguments": map[string]any{"question": "which approach?"},
			"_meta":     map[string]any{"progressToken": "tok_1"},
		},
	})

	resCh := make(chan mcpAskResult, 1)

	go func() {
		for sc.Scan() {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Result struct {
					IsError bool `json:"isError"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if json.Unmarshal(sc.Bytes(), &msg) != nil || msg.Method != "" || string(msg.ID) != "10" {
				continue
			}

			got := mcpAskResult{isError: msg.Result.IsError}
			if len(msg.Result.Content) > 0 {
				got.text = msg.Result.Content[0].Text
			}

			resCh <- got

			return
		}
	}()

	var cancelC <-chan time.Time
	if d, err := time.ParseDuration(os.Getenv("FAKE_AGY_ASK_CANCEL_AFTER")); err == nil && d > 0 {
		timer := time.NewTimer(d)
		defer timer.Stop()

		cancelC = timer.C
	}

	select {
	case res := <-resCh:
		logLine(fmt.Sprintf("ask result error=%v text=%q", res.isError, res.text))
		closeMCP()

		if ans, ok := strings.CutPrefix(res.text, "The answer: "); ok {
			_ = bridge.Finish(toolsDir, bridge.Final{Summary: "answered in call: " + ans})
			end(id, "end_turn")

			return
		}

		if res.isError {
			if os.Getenv("FAKE_AGY_NO_FINISH") != "1" {
				_ = bridge.Finish(toolsDir, bridge.Final{Summary: "refused in call: " + res.text})
			}

			end(id, "end_turn")

			return
		}

		if deferText := os.Getenv("FAKE_AGY_DEFER_TEXT"); deferText != "" {
			chunk(sid, "agent_message_chunk", deferText)
		}

		end(id, "end_turn")
	case <-cancelC:
		logLine("ask canceled")
		//nolint:misspell // the MCP method is spelled this way
		sendMCP(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": 10}})

		select {
		case <-resCh:
		case <-time.After(time.Second):
		}

		closeMCP()

		stopReason := os.Getenv("FAKE_AGY_CANCEL_STOP")
		if stopReason == "" {
			stopReason = "end_turn"
		}

		end(id, stopReason)
	case <-cancelled:
		closeMCP()
		end(id, "cancelled")
	}
}
