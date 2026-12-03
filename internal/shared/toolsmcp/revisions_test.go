package toolsmcp_test

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/toolsmcp"
)

// serveTo starts Serve with tools that change after the first call, and connects an MCP client of the SDK's to it
// over pipes, as a CLI does over stdio, asking for the given revision (the SDK's latest when empty).
func serveTo(t *testing.T, version string, changed func()) *mcp.ClientSession {
	t.Helper()

	var calls atomic.Int32

	cfg := toolsmcp.Config{
		Name: "hypomnema",
		List: func(context.Context) ([]map[string]any, error) {
			tools := []map[string]any{{"name": "memory", "inputSchema": map[string]any{"type": "object"}}}
			if calls.Load() > 0 {
				tools = append(tools, map[string]any{"name": "whatsapp_messages",
					"inputSchema": map[string]any{"type": "object"}})
			}

			return tools, nil
		},
		Call: func(_ context.Context, c toolsmcp.Call) (any, error) {
			calls.Add(1)

			return toolsmcp.Text("ran "+c.Name+" with "+string(c.Arguments), false), nil
		},
	}

	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	done := make(chan error, 1)

	go func() {
		done <- toolsmcp.Serve(context.WithoutCancel(t.Context()), toServer, fromServer, cfg)

		_ = fromServer.Close()
	}()

	opts := &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}}
	if changed != nil {
		opts.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) { changed() }
	}

	session, err := mcp.NewClient(&mcp.Implementation{Name: "cli", Version: "1"}, opts).
		Connect(t.Context(), &mcp.IOTransport{Reader: toClient, Writer: fromClient},
			&mcp.ClientSessionOptions{ProtocolVersion: version})
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = session.Close()
		_ = fromClient.Close()

		require.NoError(t, <-done)
	})

	return session
}

// Scenario (#1772, decision 16): a 2026-07-28 client starts with server/discover, which the server answers with
// its revisions, its name and its tools capability, and no initialize. It lists and calls the tools in that
// revision, and a list that changed after a call reaches it on its subscriptions/listen stream.
func TestA2026ClientDiscoversTheToolsServer(t *testing.T) {
	t.Parallel()

	told := make(chan struct{}, 1)
	session := serveTo(t, "", func() { told <- struct{}{} })

	init := session.InitializeResult()
	assert.Equal(t, "2026-07-28", init.ProtocolVersion)
	assert.Equal(t, "hypomnema", init.ServerInfo.Name)
	assert.Equal(t, &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}}, init.Capabilities)

	discovered, err := session.Discover(t.Context(), nil)
	require.NoError(t, err)
	assert.Contains(t, discovered.SupportedVersions, "2026-07-28")
	assert.Contains(t, discovered.SupportedVersions, "2025-11-25")

	assert.Equal(t, []string{"memory"}, toolNames(t, session))

	// cacheScope is required in 2026-07-28: Claude Code 2.1.319 drops a list whose cacheScope is empty.
	listed, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, "public", listed.CacheScope)

	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory", Arguments: map[string]any{"a": 1}})
	require.NoError(t, err)
	assert.Equal(t, `ran memory with {"a":1}`, res.Content[0].(*mcp.TextContent).Text) //nolint:forcetypeassert // test

	select {
	case <-told:
	case <-time.After(10 * time.Second):
		t.Fatal("the changed list was not told")
	}

	assert.Equal(t, []string{"memory", "whatsapp_messages"}, toolNames(t, session))
}

// Scenario (#1772, decision 16): a 2025-11-25 client, as Claude Code, Codex and pi are, initializes and is answered
// in its own revision; a changed list is told on the connection.
func TestA2025ClientInitializesInItsRevision(t *testing.T) {
	t.Parallel()

	told := make(chan struct{}, 1)
	session := serveTo(t, "2025-11-25", func() { told <- struct{}{} })

	assert.Equal(t, "2025-11-25", session.InitializeResult().ProtocolVersion)
	assert.Equal(t, []string{"memory"}, toolNames(t, session))

	_, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory", Arguments: map[string]any{}})
	require.NoError(t, err)

	select {
	case <-told:
	case <-time.After(10 * time.Second):
		t.Fatal("the changed list was not told")
	}
}

// Scenario (#1772, decision 16): a client that asks for a revision no SDK serves is not answered with it, as the
// server once echoed any version: it gets one it can fall back to or refuse.
func TestAnUnknownRevisionIsNotEchoed(t *testing.T) {
	t.Parallel()

	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()

	go func() {
		_ = toolsmcp.Serve(context.WithoutCancel(t.Context()), toServer, fromServer, toolsmcp.Config{Name: "hypomnema"})
		_ = fromServer.Close()
	}()

	t.Cleanup(func() { _ = fromClient.Close() })

	_, err := fromClient.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
		`{"protocolVersion":"2099-01-01","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}` + "\n"))
	require.NoError(t, err)

	var answer struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}

	require.NoError(t, json.NewDecoder(toClient).Decode(&answer))
	assert.NotEqual(t, "2099-01-01", answer.Result.ProtocolVersion)
	assert.Contains(t, mcp.SupportedProtocolVersions(), answer.Result.ProtocolVersion)
}

func toolNames(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()

	listed, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)

	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}

	return names
}

// Scenario: the CLI closes the server's input while a call still runs, as it does when it quits. The call is
// cancelled and its answer still written before the server ends, as before it spoke through the SDK.
func TestACallRunningWhenTheInputEndsIsCancelledAndAnswered(t *testing.T) {
	t.Parallel()

	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	done := make(chan error, 1)

	go func() {
		done <- toolsmcp.Serve(context.WithoutCancel(t.Context()), toServer, fromServer, toolsmcp.Config{
			Name: "hypomnema",
			Call: func(ctx context.Context, _ toolsmcp.Call) (any, error) {
				<-ctx.Done()

				return toolsmcp.Text("withdrawn", false), nil
			},
		})

		_ = fromServer.Close()
	}()

	_, err := fromClient.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
		`{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask","arguments":{}}}` + "\n"))
	require.NoError(t, err)

	decoder := json.NewDecoder(toClient)

	var initialized map[string]any
	require.NoError(t, decoder.Decode(&initialized))
	require.NoError(t, fromClient.Close())

	var answer struct {
		ID     int                 `json:"id"`
		Result *mcp.CallToolResult `json:"result"`
	}

	require.NoError(t, decoder.Decode(&answer))
	assert.Equal(t, 2, answer.ID)
	require.NotNil(t, answer.Result)
	assert.Equal(t, "withdrawn", answer.Result.Content[0].(*mcp.TextContent).Text) //nolint:forcetypeassert // test

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not end")
	}
}
