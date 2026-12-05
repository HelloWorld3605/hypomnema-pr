package toolsmcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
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

	client := mcp.NewClient(&mcp.Implementation{Name: "cli", Version: "1"}, opts)

	acked := make(chan struct{}, 1)
	if changed != nil {
		client.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "notifications/subscriptions/acknowledged" {
					select {
					case acked <- struct{}{}:
					default:
					}
				}

				return next(ctx, method, req)
			}
		})
	}

	session, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: toClient, Writer: fromClient},
		&mcp.ClientSessionOptions{ProtocolVersion: version})
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = session.Close()
		_ = fromClient.Close()

		require.NoError(t, <-done)
	})

	// Under 2026-07-28 (SEP-2575), Connect starts subscriptions/listen on a background goroutine without waiting for
	// the server to register it (go-sdk mcp/client.go:357, awaitSubscriptionsListen). Wait for its acknowledgment
	// before returning so a tool call right after Connect cannot race ahead of the listen registration (as go-sdk's
	// own tests do in mcp/mcp_test.go:2859-2868, 3022).
	if changed != nil && session.InitializeResult().ProtocolVersion >= "2026-07-28" {
		select {
		case <-acked:
		case <-time.After(10 * time.Second):
			t.Fatal("subscriptions/listen was not acknowledged")
		}
	}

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
// canceled and its answer still written before the server ends, as before it spoke through the SDK.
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

// changingTools lists memory, and whatsapp_messages too once a call ran.
func changingTools() toolsmcp.Config {
	var calls atomic.Int32

	return toolsmcp.Config{
		Name: "hypomnema",
		List: func(context.Context) ([]map[string]any, error) {
			tools := []map[string]any{{"name": "memory", "inputSchema": map[string]any{"type": "object"}}}
			if calls.Load() > 0 {
				tools = append(tools, map[string]any{"name": "whatsapp_messages",
					"inputSchema": map[string]any{"type": "object"}})
			}

			return tools, nil
		},
		Call: func(context.Context, toolsmcp.Call) (any, error) {
			calls.Add(1)

			return toolsmcp.Text("done", false), nil
		},
	}
}

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
	`"capabilities":{},"clientInfo":{"name":"x","version":"1"}}}` + "\n" +
	`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"

// ended says whether Serve returned within ten seconds, and without an error.
func ended(t *testing.T, done <-chan error) {
	t.Helper()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not end after its input did")
	}
}

// Scenario (CodeRabbit on PR #1784): a request whose id is a string spelled with an escape. The server answers it
// under the id decoded, and still ends once its input ends: the request and its answer are one id.
func TestAnIDSpelledWithAnEscapeIsAnswered(t *testing.T) {
	t.Parallel()

	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	done := make(chan error, 1)

	go func() {
		done <- toolsmcp.Serve(context.WithoutCancel(t.Context()), toServer, fromServer, changingTools())
		_ = fromServer.Close()
	}()

	go func() {
		// The id "a", spelled with an escape: a backslash, then u0061.
		_, _ = fromClient.Write([]byte(initialize + `{"jsonrpc":"2.0","id":"` + `\` + `u0061","method":"ping"}` + "\n"))
	}()

	decoder := json.NewDecoder(toClient)

	var answers []map[string]any

	for len(answers) < 2 {
		var msg map[string]any
		require.NoError(t, decoder.Decode(&msg))
		answers = append(answers, msg)
	}

	assert.Equal(t, "a", answers[1]["id"])
	require.NoError(t, fromClient.Close())

	go func() { _, _ = io.Copy(io.Discard, toClient) }()

	ended(t, done)
}

// lastRead gives all its bytes and the end in one Read, as io.Reader allows.
type lastRead struct{ data []byte }

func (l *lastRead) Read(p []byte) (int, error) {
	if len(l.data) == 0 {
		return 0, io.EOF
	}

	n := copy(p, l.data)
	l.data = l.data[n:]

	if len(l.data) == 0 {
		return n, io.EOF
	}

	return n, nil
}

// lockedBuffer is a buffer written by one goroutine and read by another.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// Scenario (CodeRabbit on PR #1784): the input's last requests come in the same read as its end. They are answered,
// and the server ends.
func TestRequestsThatComeWithTheEndAreAnswered(t *testing.T) {
	t.Parallel()

	out := &lockedBuffer{}
	done := make(chan error, 1)

	go func() {
		done <- toolsmcp.Serve(context.WithoutCancel(t.Context()),
			&lastRead{data: []byte(initialize + `{"jsonrpc":"2.0","id":2,"method":"ping"}` + "\n")}, out, changingTools())
	}()

	ended(t, done)
	assert.Contains(t, out.String(), `"id":1,"result"`)
	assert.Contains(t, out.String(), `"id":2,"result"`)
}

// Scenario (CodeRabbit on PR #1784): a client asks for a revision no SDK knows and takes the 2025-11-25 it is
// answered with. Its session is a legacy one, so a changed list is told on the connection, before the call's answer.
func TestAnUnknownRevisionTakenAsOlderStillHearsOfAChangedList(t *testing.T) {
	t.Parallel()

	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()

	go func() {
		_ = toolsmcp.Serve(context.WithoutCancel(t.Context()), toServer, fromServer, changingTools())
		_ = fromServer.Close()
	}()

	t.Cleanup(func() { _ = fromClient.Close() })

	go func() {
		_, _ = fromClient.Write([]byte(strings.Replace(initialize, "2025-11-25", "2099-01-01", 1) +
			`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"))
	}()

	decoder := json.NewDecoder(toClient)

	var notes []string

	for {
		var msg struct {
			ID     *int           `json:"id"`
			Method string         `json:"method"`
			Result map[string]any `json:"result"`
		}
		require.NoError(t, decoder.Decode(&msg))

		if msg.ID == nil {
			notes = append(notes, msg.Method)

			continue
		}

		if *msg.ID == 1 {
			assert.Equal(t, "2025-11-25", msg.Result["protocolVersion"])
		}

		// The SDK serves requests concurrently, so a call sent before the list is answered may run before the list
		// is remembered, and then no change is told. A client calls once it has the list, as this one does.
		if *msg.ID == 2 {
			go func() {
				_, _ = fromClient.Write([]byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call",` +
					`"params":{"name":"memory","arguments":{}}}` + "\n"))
			}()
		}

		if *msg.ID == 3 {
			break
		}
	}

	assert.Equal(t, []string{"notifications/tools/list_changed"}, notes)
}

// Scenario (review of PR #1784, round 2): a request whose id is the integer one million written as 1000000.0. The
// SDK answers it as 1000000; the server takes it for answered and ends once its input ends.
func TestReviewProbeIntegralIDMatchesSDKReply(t *testing.T) {
	t.Parallel()

	out := &lockedBuffer{}
	done := make(chan error, 1)

	go func() {
		done <- toolsmcp.Serve(context.WithoutCancel(t.Context()), &lastRead{data: []byte(initialize +
			`{"jsonrpc":"2.0","id":1000000.0,"method":"ping"}` + "\n")}, out, changingTools())
	}()

	ended(t, done)
	assert.Contains(t, out.String(), `"id":1000000,"result"`)
}
