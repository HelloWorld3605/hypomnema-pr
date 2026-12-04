package eval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Environment variables used when the eval test binary re-invokes itself as a stdio MCP bridge for Claude Code.
const (
	EnvMCPBridge = "HYPOMNEMA_EVAL_MCP_BRIDGE"
	EnvServerURL = "HYPOMNEMA_EVAL_SERVER_URL"
	EnvToken     = "HYPOMNEMA_EVAL_TOKEN" //nolint:gosec // env var name, not a credential value
)

// MaybeRunMCPBridge checks whether the process was started as the eval stdio MCP bridge (HYPOMNEMA_EVAL_MCP_BRIDGE=1).
// When true, it serves newline-delimited JSON-RPC 2.0 MCP on stdin/stdout forwarding tools/list and tools/call to the
// real in-process agentapi HTTP server, and returns true so TestMain can exit immediately.
func MaybeRunMCPBridge() bool {
	if os.Getenv(EnvMCPBridge) != "1" {
		return false
	}

	serverURL := strings.TrimRight(os.Getenv(EnvServerURL), "/")
	token := os.Getenv(EnvToken)
	if serverURL == "" || token == "" {
		_, _ = fmt.Fprintf(os.Stderr, "eval mcp bridge: %s and %s are required\n", EnvServerURL, EnvToken)
		os.Exit(2)
	}

	if err := runMCPBridge(context.Background(), serverURL, token, os.Stdin, os.Stdout); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "eval mcp bridge: %v\n", err)
		os.Exit(1)
	}

	return true
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func runMCPBridge(ctx context.Context, serverURL, token string, in io.Reader, out io.Writer) error {
	client := &http.Client{}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	send := func(resp rpcResponse) error {
		resp.JSONRPC = "2.0"

		raw, err := json.Marshal(resp)
		if err != nil {
			return err
		}

		_, err = fmt.Fprintf(out, "%s\n", raw)

		return err
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}

		// Notifications have no id and expect no reply.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.ProtocolVersion == "" {
				p.ProtocolVersion = "2025-06-18"
			}

			if err := send(rpcResponse{
				ID: req.ID,
				Result: map[string]any{
					"protocolVersion": p.ProtocolVersion,
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "thuky", "version": "1"},
				},
			}); err != nil {
				return err
			}

		case "tools/list":
			tools, err := bridgeListTools(ctx, client, serverURL, token)
			if err != nil {
				if sendErr := send(rpcResponse{ID: req.ID, Error: &rpcError{Code: -32000, Message: err.Error()}}); sendErr != nil {
					return sendErr
				}

				continue
			}

			if err := send(rpcResponse{ID: req.ID, Result: map[string]any{"tools": tools}}); err != nil {
				return err
			}

		case "tools/call":
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)

			result, err := bridgeCallTool(ctx, client, serverURL, token, p.Name, p.Arguments)
			if err != nil {
				if sendErr := send(rpcResponse{
					ID: req.ID,
					Result: map[string]any{
						"content": []map[string]any{{"type": "text", "text": err.Error()}},
						"isError": true,
					},
				}); sendErr != nil {
					return sendErr
				}

				continue
			}

			if err := send(rpcResponse{ID: req.ID, Result: result}); err != nil {
				return err
			}

		default:
			if err := send(rpcResponse{
				ID:    req.ID,
				Error: &rpcError{Code: -32601, Message: "no method " + req.Method},
			}); err != nil {
				return err
			}
		}
	}

	return scanner.Err()
}

func bridgeListTools(ctx context.Context, client *http.Client, serverURL, token string,
) ([]agenttool.BrowserTool, error) {
	//nolint:gosec // local test httptest server URL from env
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL+agenttool.PathTools, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req) //nolint:gosec // local test httptest server URL from env
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tools/list HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var list agenttool.BrowserToolList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}

	return list.Data, nil
}

func bridgeCallTool(ctx context.Context, client *http.Client, serverURL, token, name string, args json.RawMessage,
) (json.RawMessage, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}

	payload, err := json.Marshal(agenttool.BrowserCall{Tool: name, Arguments: args})
	if err != nil {
		return nil, err
	}

	//nolint:gosec // local test httptest server URL from env
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL+agenttool.PathToolsCall,
		bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req) //nolint:gosec // local test httptest server URL from env
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if json.Valid(body) {
		var check struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(body, &check) == nil && len(check.Content) > 0 {
			return json.RawMessage(body), nil
		}
	}

	return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}
