package agy

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Ported from 9router-go's internal/acp/agy/mcp_bridge.go (MIT).

// MCPTool is one of the client's tools as agy sees it through the loopback MCP server.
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

// MCPBridge serves a minimal Streamable-HTTP MCP endpoint on 127.0.0.1, so agy finds the client's tools beside it on
// the node.
type MCPBridge struct {
	server   *http.Server
	listener net.Listener
	tools    []MCPTool
	calls    chan MCPCall
	seeded   map[string]string // tool name -> the result the client already sent
	mu       sync.Mutex
	next     atomic.Int64
}

// StartMCPBridge binds an ephemeral loopback port and serves tools until Close.
func StartMCPBridge(ctx context.Context, tools []MCPTool, seeded map[string]string) (*MCPBridge, error) {
	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("mcp loopback listen: %w", err)
	}

	b := &MCPBridge{listener: ln, tools: tools, calls: make(chan MCPCall, 32), seeded: seeded}

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", b.handleMCP)
	b.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	go func() { _ = b.server.Serve(ln) }()

	return b, nil
}

// URL is the endpoint passed in session/new's mcpServers.
func (b *MCPBridge) URL() string { return fmt.Sprintf("http://%s/mcp", b.listener.Addr().String()) }

// Calls are the calls agy made.
func (b *MCPBridge) Calls() <-chan MCPCall { return b.calls }

// Close shuts the loopback server down.
func (b *MCPBridge) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	return b.server.Shutdown(ctx)
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (b *MCPBridge) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

		return
	}

	var req mcpRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLineBytes)).Decode(&req) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)

		return
	}

	var result any

	switch req.Method {
	case "initialize":
		result = map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "hypomnema-client-tools", "version": "1.0"},
		}
	case "tools/list":
		result = map[string]any{"tools": b.tools}
	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}

		_ = json.Unmarshal(req.Params, &params)
		args, _ := json.Marshal(params.Arguments) //nolint:errchkjson // Decoded JSON encodes again.

		if params.Arguments == nil {
			args = []byte("{}")
		}

		// A result the client already sent is given back without a new call: the client ran this tool on an
		// earlier turn, and a new call on a fresh session would go round forever.
		text := "tool call accepted; result delivered on the next turn"

		b.mu.Lock()
		seeded, hasSeed := b.seeded[params.Name]
		b.mu.Unlock()

		if hasSeed {
			text = seeded
		} else {
			select {
			case b.calls <- MCPCall{
				ID: fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), b.next.Add(1)), Name: params.Name, Args: args,
			}:
			default:
			}
		}

		result = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
	default:
		result = map[string]any{}
	}

	w.Header().Set("Content-Type", "application/json")
	//nolint:errchkjson // The client gone is all an error here says.
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
}

// bridgeCalls is the bridge's calls, or nil without a bridge: a nil channel never fires in a select.
func bridgeCalls(b *MCPBridge) <-chan MCPCall {
	if b == nil {
		return nil
	}

	return b.Calls()
}
