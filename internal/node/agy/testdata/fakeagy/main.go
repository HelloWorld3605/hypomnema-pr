// Command fakeagy stands in for the official agy in the package's tests: a scripted ACP server on stdin and stdout,
// and `-p /usage`, as 9router-go's tests script theirs (internal/acp/agy/client_test.go, pool_test.go,
// turn_banner_test.go). FAKE_AGY_MODE picks the script. internal/node/acp's tests run it as a native worker (issue
// #1956): mode worker calls the tools server's finish, as a worker that did its task does.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

var (
	out     = bufio.NewWriter(os.Stdout)
	outMu   sync.Mutex
	prompts int
	cancels = map[string]chan struct{}{}
	mu      sync.Mutex
)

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
	conn  net.Conn
	in    *bufio.Reader
	mu    sync.Mutex
	tools []string
}

func dialIDEMCP(port string) (*ideClient, error) {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 2*time.Second)
	if err != nil {
		return nil, err
	}

	c := &ideClient{conn: conn, in: bufio.NewReaderSize(conn, 1<<20)}
	if _, err := c.call(1, "initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "fakeagy", "version": "1.5.24"},
		"capabilities":    map[string]any{},
	}); err != nil {
		conn.Close()

		return nil, err
	}

	// Send notification (no id) like real agy does; bridge must not reply to it.
	_, _ = fmt.Fprintln(conn, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)

	res, err := c.call(2, "tools/list", map[string]any{})
	if err != nil {
		conn.Close()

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
	if _, err := c.conn.Write(append(payload, '\n')); err != nil {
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

func main() {
	mode := os.Getenv("FAKE_AGY_MODE")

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

	logLine("start " + strings.Join(os.Args[1:], " ") + " HOME=" + os.Getenv("HOME") + " GEMINI_API_KEY=" +
		os.Getenv("GEMINI_API_KEY") + " SSH_CONNECTION=" + os.Getenv("SSH_CONNECTION") + " UPDATE=" +
		os.Getenv("AGY_CLI_DISABLE_AUTO_UPDATE") + " GATEWAY_KEY=" + os.Getenv("HYPOMNEMA_MODEL_KEY"))

	sessions := 0
	bridges := map[string]string{}
	tools := map[string]string{}
	var ide *ideClient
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
		}

		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}

		id := string(m.ID)

		switch m.Method {
		case "initialize":
			version := "1.5.23"
			if mode == "old" {
				version = "1.4.0"
			}

			write(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentInfo":{"name":"Antigravity ACP Server",`+
				`"version":%q},"agentCapabilities":{"loadSession":true}}}`, id, version)
		case "session/new":
			var p struct {
				Cwd        string `json:"cwd"`
				MCPServers []struct {
					URL  string   `json:"url"`
					Args []string `json:"args"`
				} `json:"mcpServers"`
			}

			_ = json.Unmarshal(m.Params, &p)
			sessions++
			sid := fmt.Sprintf("s-%d", sessions)

			if len(p.MCPServers) > 0 {
				bridges[sid] = p.MCPServers[0].URL

				// A worker's tools server is a stdio server, `<node> mcp --dir D`: D is where finish is written.
				if args := p.MCPServers[0].Args; len(args) == 3 {
					tools[sid] = args[2]
				}
			}

			if mode == "missing-agent" || (mode == "flat-only" && !validFlatRelayAgent(geminiDir, agentName)) {
				writeLogFile(logFile, fmt.Sprintf(
					"W1205 00:00:00.000000 1 session_handlers.go:91] Agent %q not found, falling back to default",
					agentName))
			}

			if ide == nil && idePort != "" {
				if c, err := dialIDEMCP(idePort); err == nil {
					ide = c
				}
			}

			logLine(fmt.Sprintf("session/new %s cwd=%s tools=%s mcp=%d", sid, p.Cwd, tools[sid], len(p.MCPServers)))
			write(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q}}`, id, sid)
		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}

			_ = json.Unmarshal(m.Params, &p)
			logLine("set_model " + p.ModelID)

			if mode == "unknown-model" {
				write(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Unknown model ID: %s"}}`, id, p.ModelID)

				continue
			}

			write(`{"jsonrpc":"2.0","id":%s,"result":{}}`, id)
		case "session/load":
			var p struct {
				SessionID  string `json:"sessionId"`
				MCPServers []struct {
					Args []string `json:"args"`
				} `json:"mcpServers"`
			}

			_ = json.Unmarshal(m.Params, &p)

			if len(p.MCPServers) > 0 && len(p.MCPServers[0].Args) == 3 {
				tools[p.SessionID] = p.MCPServers[0].Args[2]
			}

			logLine("session/load " + p.SessionID)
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

			text := ""
			if len(p.Prompt) > 0 {
				text = p.Prompt[0].Text
			}

			logLine("prompt " + p.SessionID)

			cancelled := make(chan struct{})

			mu.Lock()
			cancels[p.SessionID] = cancelled
			mu.Unlock()

			go prompt(mode, id, p.SessionID, text, prompts, bridges[p.SessionID], tools[p.SessionID], ide, cancelled)
		}
	}
}

func end(id, stop string) {
	write(`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":%q}}`, id, stop)
}

func prompt(mode, id, sid, text string, n int, bridgeURL, toolsDir string, ide *ideClient, cancelled chan struct{}) {
	switch mode {
	case "worker":
		chunk(sid, "agent_message_chunk", "Done.")

		if err := bridge.Finish(toolsDir, bridge.Final{
			Summary: "added the button", Evidence: []nodeproto.Evidence{{Kind: "pull_request", Ref: "o/r#7"}},
		}); err != nil {
			chunk(sid, "agent_message_chunk", "no finish: "+err.Error())
		}

		end(id, "end_turn")
	case "banner":
		chunk(sid, "agent_message_chunk", os.Getenv("FAKE_AGY_BANNER"))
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
	case "flat-only":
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

		select {
		case <-cancelled:
			end(id, "cancelled")
		case <-time.After(300 * time.Millisecond):
			chunk(sid, "agent_message_chunk", "the tool said: "+said)
			end(id, "end_turn")
		}
	case "tool":
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 7, "method": "tools/call",
			"params": map[string]any{"name": "get_weather", "arguments": map[string]any{"city": "Hanoi"}},
		})

		resp, err := http.Post(bridgeURL, "application/json", bytes.NewReader(body))
		if err != nil {
			chunk(sid, "agent_message_chunk", "no bridge: "+err.Error())
			end(id, "end_turn")

			return
		}

		var answer struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}

		_ = json.NewDecoder(resp.Body).Decode(&answer)
		resp.Body.Close()

		said := ""
		if len(answer.Result.Content) > 0 {
			said = answer.Result.Content[0].Text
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
