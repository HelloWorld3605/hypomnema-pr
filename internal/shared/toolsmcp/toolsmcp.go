// Package toolsmcp is Hypomnema's stdio MCP server, which an agent's CLI
// starts and which passes the tools the control plane lists to its agent
// API (issues #32, #212, #492). One server for every agent kind, as
// OpenMausBot mounts one `agents` server into every engine it drives
// (server/drivers/agents-mcp.ts) and Omnigent its `serve-mcp` bridge
// (harnesses/claude_native/bridge.py): a worker's CLI runs it as
// `hypomnema-node mcp` with the tools of its own (internal/node/workertools),
// and a Bot's pi as `hypomnema mcp` (clientcli/mcp.go). It holds no tool of
// its own: who starts it says which tools it lists and how each is called.
//
// What it lists may change while its client runs: a Bot given a Connection
// or a tool mid-chat (issue #653). It declares tools.listChanged and, after
// each tools/call, lists again and sends notifications/tools/list_changed
// when the list differs from the one it last answered, as the MCP Go SDK
// notifies only on a real change (mcp/server.go changeAndNotify) and
// Omnigent's bridge on a changed agent (runner/app.py
// _ensure_comment_relay_started). pi, OpenClaw, Hermes and Codex list again
// on it.
package toolsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Config is what the server lists and how it runs a call.
type Config struct {
	// Name is the server's name; a CLI names its tools after it (mcp__<name>__<tool>).
	Name string
	// List gives the tools, in the shape of tools/list, at each tools/list and after each tools/call. An error
	// says a part could not be listed: tools/list answers the rest, and the list is not taken for a changed one.
	List func(ctx context.Context) ([]map[string]any, error)
	// Call runs one tool. An error is the tool's result, marked as an error, for the agent to read.
	Call func(ctx context.Context, call Call) (any, error)
}

// Call is one tools/call.
type Call struct {
	Name      string
	Arguments json.RawMessage
	// Progress sends notifications/progress for the call, when its client asked for them; otherwise nothing.
	Progress func(n int, message string)
}

type server struct {
	cfg Config
	out *lineWriter
	// ended is closed once the input ended: the calls still running are canceled then, and answered.
	ended chan struct{}

	// initialized says the client sent initialize: its session is of 2025-11-25 or older whatever it asked for, since
	// the SDK answers initialize with no later revision (go-sdk mcp/shared.go:77-96, negotiatedVersion), and it is
	// told of a changed list on the connection. A 2026-07-28 session starts with server/discover instead.
	initialized atomic.Bool

	listMu sync.Mutex
	// listed is the tools/list last answered, encoded; nil until the client lists.
	listed []byte
}

// lineWriter is the server's output, one message a Write: the SDK writes each message with one Write
// (go-sdk mcp/transport.go, ioConn.Write), and a notice of a changed list is written through the same lock. It
// notes the answers written, for the input to wait on.
type lineWriter struct {
	mu      sync.Mutex
	w       io.Writer
	pending *pending
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.w.Write(p)
	if err == nil {
		l.pending.saw(p, false)
	}

	return n, err
}

// Close leaves the output open: whoever started the server owns it.
func (l *lineWriter) Close() error { return nil }

// pending are the requests read and not yet answered, by id. The SDK ends the session as its input ends, before
// the answers of requests still running (go-sdk mcp/transport.go, ioConn); this server answered them first, as a
// client that writes its requests and closes its input expects, so its input ends once none is left. A request
// the client canceled is not waited for: a 2026-07-28 session drops its answer (ioConn.DropResponse).
type pending struct {
	mu      sync.Mutex
	changed *sync.Cond
	ids     map[string]bool
}

func newPending() *pending {
	p := &pending{ids: map[string]bool{}}
	p.changed = sync.NewCond(&p.mu)

	return p
}

// message is what tells a request from an answer: a request has a method and an id, an answer an id and no
// method; a cancellation names the request it ends.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		RequestID json.RawMessage `json:"requestId"`
	} `json:"params"`
}

// saw notes the messages of whole lines, read from the client or written to it; a batch is each of its messages.
func (p *pending) saw(lines []byte, read bool) {
	var msgs []message

	for line := range bytes.SplitSeq(lines, []byte("\n")) {
		line = bytes.TrimSpace(line)

		var one message

		var batch []message

		switch {
		case len(line) == 0:
		case line[0] == '[' && json.Unmarshal(line, &batch) == nil:
			msgs = append(msgs, batch...)
		case json.Unmarshal(line, &one) == nil:
			msgs = append(msgs, one)
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	for _, m := range msgs {
		hasID := len(m.ID) > 0 && string(m.ID) != "null"

		switch {
		case read && hasID && m.Method == "subscriptions/listen":
			// A stream of notices, which lasts as long as the session: nothing answers it before.
		case read && hasID && m.Method != "":
			p.ids[idKey(m.ID)] = true
		case read && m.Method == "notifications/cancelled": //nolint:misspell // the MCP method is spelled this way
			delete(p.ids, idKey(m.Params.RequestID))
		case !read && hasID && m.Method == "":
			delete(p.ids, idKey(m.ID))
		}
	}

	p.changed.Broadcast()
}

// idKey is a JSON-RPC id by its value, not its spelling: the SDK answers "\u0061" as "a", and 1.0 as 1. A string
// and a number stay apart, as JSON-RPC keeps them.
func idKey(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var v any
	if decoder.Decode(&v) != nil {
		return "raw:" + string(raw)
	}

	switch id := v.(type) {
	case string:
		return "string:" + id
	case json.Number:
		// By its exact value: 1000000.0, 1e6 and 1000000 are one id, as the SDK answers each as 1000000.
		if n, ok := new(big.Rat).SetString(string(id)); ok {
			return "number:" + n.RatString()
		}
	}

	return "raw:" + string(raw)
}

// wait returns once every request read was answered or canceled, or ctx ended.
func (p *pending) wait(ctx context.Context) {
	stop := context.AfterFunc(ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()

		p.changed.Broadcast()
	})
	defer stop()

	p.mu.Lock()
	defer p.mu.Unlock()

	for len(p.ids) > 0 && ctx.Err() == nil {
		p.changed.Wait()
	}
}

// input is the server's input, whose requests it notes. At its end the calls still running are canceled, as the
// server canceled them before it answered them (end), and the end is held back until they were answered.
type input struct {
	ctx     context.Context //nolint:containedctx // The server's, which bounds the wait at the end; Read has none.
	r       io.Reader
	pending *pending
	end     func()
	partial []byte
	// ended says the input ended in a read that still gave bytes: they go to the SDK first, and the end with the
	// next read, once they could be answered.
	ended bool
}

func (in *input) Read(b []byte) (int, error) {
	if in.ended {
		return 0, in.finish()
	}

	n, err := in.r.Read(b)

	in.partial = append(in.partial, b[:n]...)
	if i := bytes.LastIndexByte(in.partial, '\n'); i >= 0 {
		in.pending.saw(in.partial[:i+1], true)
		in.partial = append(in.partial[:0], in.partial[i+1:]...)
	}

	if !errors.Is(err, io.EOF) {
		return n, err
	}

	if n > 0 {
		in.ended = true

		return n, nil
	}

	return 0, in.finish()
}

// finish notes the last line, cancels the calls still running, and waits until what was read was answered.
func (in *input) finish() error {
	in.pending.saw(in.partial, true)
	in.partial = nil
	in.end()
	in.pending.wait(in.ctx)

	return io.EOF
}

func (in *input) Close() error { return nil }

// Serve answers MCP requests on in until it closes or ctx ends.
func Serve(ctx context.Context, in io.Reader, out io.Writer, cfg Config) error {
	waiting := newPending()
	ended := make(chan struct{})
	end := sync.OnceFunc(func() { close(ended) })

	defer end()

	s := &server{cfg: cfg, out: &lineWriter{w: out, pending: waiting}, ended: ended}

	srv := mcp.NewServer(&mcp.Implementation{Name: cfg.Name, Version: "1"}, &mcp.ServerOptions{
		// Tools only, which change: no logging, deprecated in 2026-07-28 (SEP-2577), and nothing else.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
	})
	srv.AddReceivingMiddleware(s.middleware)

	err := srv.Run(ctx, &mcp.IOTransport{Reader: &input{ctx: ctx, r: in, pending: waiting, end: end}, Writer: s.out})
	if errors.Is(err, io.EOF) || errors.Is(err, mcp.ErrConnectionClosed) || ctx.Err() != nil {
		return nil
	}

	return err
}

func (s *server) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		switch method {
		case "initialize":
			s.initialized.Store(true)

			return next(ctx, method, req)
		case "tools/list":
			return s.list(ctx)
		case "tools/call":
			r, ok := req.(*mcp.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}

			return s.call(ctx, r), nil
		default:
			return next(ctx, method, req)
		}
	}
}

func (s *server) list(ctx context.Context) (*mcp.ListToolsResult, error) {
	listed := []map[string]any{}

	if s.cfg.List != nil {
		tools, _ := s.cfg.List(ctx)
		listed = append(listed, tools...)
	}

	s.remember(listed)

	// The SDK's own lists fill the cache fields 2026-07-28 requires (go-sdk mcp/protocol.go:1282-1292, normalize);
	// this answer is not one of them. A list a call may change is stale at once: ttlMs 0.
	out := &mcp.ListToolsResult{Tools: []*mcp.Tool{}, Cacheable: mcp.Cacheable{CacheScope: "public"}}
	if err := roundTrip(listed, &out.Tools); err != nil {
		return nil, fmt.Errorf("listing the tools: %w", err)
	}

	return out, nil
}

func (s *server) call(ctx context.Context, req *mcp.CallToolRequest) *mcp.CallToolResult {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		select {
		case <-s.ended:
			cancel()
		case <-ctx.Done():
		}
	}()

	result, err := s.run(ctx, req)
	// Before the answer, so that the client lists again before its model's next request.
	s.notifyIfChanged(ctx, req.Session)

	if err != nil {
		result = Text(err.Error(), true)
	}

	out := &mcp.CallToolResult{}
	if err := roundTrip(result, out); err != nil {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "the tool's result could not be " +
			"read: " + err.Error()}}, IsError: true}
	}

	return out
}

func (s *server) run(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
	p := req.Params
	if p == nil {
		return nil, errors.New("invalid call: no params")
	}

	if s.cfg.Call == nil {
		return nil, fmt.Errorf("unknown tool %q", p.Name)
	}

	progress := func(int, string) {}
	if token := p.GetProgressToken(); token != nil {
		progress = func(n int, message string) {
			_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: float64(n), Message: message,
			})
		}
	}

	return s.cfg.Call(ctx, Call{Name: p.Name, Arguments: p.Arguments, Progress: progress})
}

// roundTrip reads a value of the shape MCP has as the SDK's type.
func roundTrip(from, to any) error {
	raw, err := json.Marshal(from)
	if err != nil {
		return err
	}

	return json.Unmarshal(raw, to)
}

// remember keeps the list answered, to compare a later one with.
func (s *server) remember(listed []map[string]any) {
	raw, err := json.Marshal(listed)
	if err != nil {
		return
	}

	s.listMu.Lock()
	defer s.listMu.Unlock()

	s.listed = raw
}

// notifyIfChanged lists again and tells the client when the list differs
// from the one it last had. A client that never listed, or a list that
// could not be read whole, is not told. A 2026-07-28 client is told on its
// subscriptions/listen stream, through the SDK; an older one on the
// connection, before the answer of the call.
func (s *server) notifyIfChanged(ctx context.Context, session *mcp.ServerSession) {
	if s.cfg.List == nil {
		return
	}

	s.listMu.Lock()
	listedOnce := s.listed != nil
	s.listMu.Unlock()

	if !listedOnce {
		return
	}

	tools, err := s.cfg.List(ctx)
	if err != nil {
		return
	}

	if tools == nil {
		tools = []map[string]any{}
	}

	raw, err := json.Marshal(tools)
	if err != nil {
		return
	}

	s.listMu.Lock()
	changed := !bytes.Equal(raw, s.listed)
	if changed {
		// Told once: the client's next tools/list answers the same.
		s.listed = raw
	}
	s.listMu.Unlock()

	if !changed {
		return
	}

	if !s.initialized.Load() {
		_ = session.NotifyToolListChanged(ctx, nil)

		return
	}

	// The SDK tells an older client only of a change to its own tools, after a pause (go-sdk mcp/server.go:764-790,
	// changeAndNotify); this list is the control plane's.
	_, _ = s.out.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}` + "\n"))
}

// Text is a tool's result as MCP has it: one text, and whether it is an
// error.
func Text(text string, isError bool) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isError}
}
