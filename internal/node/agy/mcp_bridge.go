package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Adapted from oh-my-pi (MIT) packages/ai/src/providers/antigravity-cli/mcp-bridge.ts (McpBridge, handleLine):
// agy 1.5.24 strips session/new mcpServers tools whenever a custom --agent is active and exposes only tools served
// over --ide-mcp-port (loopback TCP NDJSON MCP, connected by agy via nc).

const mcpProtocolVersion = "2025-06-18"

// MCPTool is one of the client's tools as agy sees it through the loopback MCP bridge.
type MCPTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// MCPCall is a call agy made to one of the client's tools. The turn ends with it as OpenAI's tool_calls; the client
// runs the tool and sends the result in its next request.
type MCPCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// MCPBridge serves a loopback TCP NDJSON MCP endpoint on 127.0.0.1 for agy's --ide-mcp-port flag. Tools are fixed for
// the lifetime of the agy process (oh-my-pi mcp-bridge.ts).
type MCPBridge struct {
	listener net.Listener
	port     int
	tools    []MCPTool
	calls    chan MCPCall
	next     atomic.Int64
	listed   atomic.Bool

	mu            sync.Mutex
	closed        bool
	conns         map[net.Conn]struct{}
	activeTurn    bool
	activeSession string
}

// StartMCPBridge binds an ephemeral loopback TCP port and serves tools until Close.
func StartMCPBridge(ctx context.Context, tools []MCPTool) (*MCPBridge, error) {
	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("mcp loopback listen: %w", err)
	}

	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()

		return nil, fmt.Errorf("mcp loopback listen: unexpected address %T", ln.Addr())
	}

	b := &MCPBridge{
		listener: ln,
		port:     addr.Port,
		tools:    tools,
		calls:    make(chan MCPCall, 32),
		conns:    make(map[net.Conn]struct{}),
	}

	go b.acceptLoop()

	return b, nil
}

// Port is the loopback TCP port passed to agy's --ide-mcp-port flag.
func (b *MCPBridge) Port() int { return b.port }

// Listed reports whether agy has fetched tools/list from the bridge at least once.
func (b *MCPBridge) Listed() bool { return b.listed.Load() }

// Calls are the calls agy made during the active turn.
func (b *MCPBridge) Calls() <-chan MCPCall { return b.calls }

// beginTurn activates call capture for sessionID and drops any stale call queued after a prior canceled turn.
func (b *MCPBridge) beginTurn(sessionID string) {
	if b == nil {
		return
	}

	b.mu.Lock()
	b.activeTurn = true
	b.activeSession = sessionID
	b.mu.Unlock()

	for {
		select {
		case <-b.calls:
		default:
			return
		}
	}
}

// endTurn stops capturing calls once the turn returns, so late calls after session/cancel never bleed into the next
// turn on the same warm worker.
func (b *MCPBridge) endTurn() {
	if b == nil {
		return
	}

	b.mu.Lock()
	b.activeTurn = false
	b.activeSession = ""
	b.mu.Unlock()
}

// Close shuts the loopback listener and every active connection down. Idempotent.
func (b *MCPBridge) Close() error {
	if b == nil {
		return nil
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()

		return nil
	}

	b.closed = true
	for c := range b.conns {
		_ = c.Close()
	}

	clear(b.conns)
	b.mu.Unlock()

	return b.listener.Close()
}

func (b *MCPBridge) acceptLoop() {
	for {
		conn, err := b.listener.Accept()
		if err != nil {
			return
		}

		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			_ = conn.Close()

			return
		}

		b.conns[conn] = struct{}{}
		b.mu.Unlock()

		go b.serveConn(conn)
	}
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (b *MCPBridge) serveConn(conn net.Conn) {
	defer func() {
		b.mu.Lock()
		delete(b.conns, conn)
		b.mu.Unlock()

		_ = conn.Close()
	}()

	r := bufio.NewReaderSize(conn, 64<<10)
	buf := make([]byte, 0, 64<<10)

	for {
		chunk, err := r.ReadBytes('\n')
		if len(chunk) > 0 {
			buf = append(buf, chunk...)
			if len(buf) > maxLineBytes {
				return
			}

			if bytes.IndexByte(buf, '\n') >= 0 {
				line := bytes.TrimSpace(buf)
				buf = buf[:0]

				if len(line) > 0 {
					if resp := b.handleLine(line); resp != nil {
						if _, werr := conn.Write(append(resp, '\n')); werr != nil {
							return
						}
					}
				}
			}
		}

		if err != nil {
			if err != io.EOF {
				return
			}

			return
		}
	}
}

func (b *MCPBridge) handleLine(line []byte) []byte {
	var req mcpRequest
	if json.Unmarshal(line, &req) != nil || req.JSONRPC != "2.0" {
		return nil
	}

	// Notifications carry no id and receive no JSON-RPC response (oh-my-pi mcp-bridge.ts:131-132).
	id := bytes.TrimSpace(req.ID)
	if len(id) == 0 || bytes.Equal(id, []byte("null")) {
		return nil
	}

	var (
		result any
		rpcErr map[string]any
	)

	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}

		_ = json.Unmarshal(req.Params, &params)

		pv := params.ProtocolVersion
		if pv == "" {
			pv = mcpProtocolVersion
		}

		result = map[string]any{
			"protocolVersion": pv,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "hypomnema-client-tools", "version": "1.0"},
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		b.listed.Store(true)
		result = map[string]any{"tools": b.tools}
	case "tools/call":
		result = b.handleToolCall(req.Params)
	default:
		rpcErr = map[string]any{"code": jsonRPCMethodNotFound, "message": "Method not found"}
	}

	envelope := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		envelope["error"] = rpcErr
	} else {
		envelope["result"] = result
	}

	out, err := json.Marshal(envelope)
	if err != nil {
		return nil
	}

	return out
}

func (b *MCPBridge) handleToolCall(raw json.RawMessage) map[string]any {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
		Meta      struct {
			ConversationID string `json:"antigravity.google/conversation_id"`
		} `json:"_meta"`
	}

	_ = json.Unmarshal(raw, &params)

	args, _ := json.Marshal(params.Arguments) //nolint:errchkjson // Decoded JSON encodes again.
	if params.Arguments == nil {
		args = []byte("{}")
	}

	b.mu.Lock()
	active := b.activeTurn
	session := b.activeSession
	b.mu.Unlock()

	if !active || (params.Meta.ConversationID != "" && session != "" && params.Meta.ConversationID != session) {
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": "tool call ignored; turn is no longer active"}},
			"isError": true,
		}
	}

	// Every call is new and goes to the client: earlier rounds reach agy only as history in the prompt.
	select {
	case b.calls <- MCPCall{
		ID: fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), b.next.Add(1)), Name: params.Name, Args: args,
	}:
	default:
	}

	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": "tool call accepted; result delivered on the next turn"}},
	}
}

// bridgeCalls is the bridge's calls, or nil without a bridge: a nil channel never fires in a select.
func bridgeCalls(b *MCPBridge) <-chan MCPCall {
	if b == nil {
		return nil
	}

	return b.Calls()
}
