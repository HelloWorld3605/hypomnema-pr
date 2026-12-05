// Package agy runs the official Antigravity CLI, `agy`, on the node for the model gateway (issue #1867): one chat
// turn at a time over the Agent Client Protocol (`agy acp`), with the client's tools on a loopback MCP bridge, and the
// account's quota read with `agy -p /usage`. The control plane owns the account's tokens and writes a fresh snapshot
// with every request; the node keeps one warm agy worker per account home.
//
// Ported from 9router-go (github.com/luqman-v1/9router-go at d3ca164c72, MIT; internal/acp/agy/* and
// internal/proxy/executor/agy_acp.go), with the usage reading, the launch environment and the minimum version from
// Orca (github.com/stablyai/orca at 3a86f7b12f, MIT; src/main/rate-limits/providers/antigravity,
// src/main/antigravity). See third_party/9router-go/NOTICE for what each file is ported from.
//
// The protocol is newline-delimited JSON-RPC 2.0 over the child process's stdin and stdout.
package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
)

// rpcMessage is the envelope exchanged with the ACP subprocess.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("acp error %d: %s", e.Code, e.Message)
}

// JSON-RPC error codes agy uses for the model switch.
const (
	jsonRPCMethodNotFound = -32601
	jsonRPCInvalidParams  = -32602
)

// maxLineBytes bounds one line of agy's output: ACP answers carry model rosters and tool schemas.
const maxLineBytes = 16 << 20

// stderrTailBytes is how much of agy's standard error is kept, for a reason; no token is logged.
const stderrTailBytes = 8 << 10

// notification carries an unsolicited method and params from the agent.
type notification struct {
	Method string
	Params json.RawMessage
}

// Client owns one ACP subprocess and multiplexes JSON-RPC requests and notifications. It serves one prompt at a
// time, ACP's own rule; more workers are spawned for concurrency.
type Client struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser

	writeMu sync.Mutex
	mu      sync.Mutex
	pending map[string]chan rpcMessage
	nextID  atomic.Int64

	notifyMu sync.Mutex
	notifyCh chan notification
	done     chan struct{}
	waitDone chan struct{} // closed after cmd.Wait returns
	errMu    sync.Mutex
	exitErr  error
	// stderrTail holds a bounded tail for a reason. Guarded by errMu.
	stderrTail []byte
}

// Start spawns the command and begins reading its output. The caller must Close the client.
func Start(cmd *exec.Cmd) (*Client, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()

		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()

		return nil, fmt.Errorf("acp stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()

		return nil, fmt.Errorf("acp start: %w", err)
	}

	c := newClient(cmd, stdin, stdout, stderr)
	c.waitDone = make(chan struct{})

	go c.readLoop()
	go c.waitLoop()
	go func() {
		// Drain stderr so the child never blocks on a full pipe.
		buf := make([]byte, 32<<10)
		for {
			n, err := stderr.Read(buf)
			if n > 0 {
				c.appendStderr(buf[:n])
			}

			if err != nil {
				return
			}
		}
	}()

	return c, nil
}

func newClient(cmd *exec.Cmd, stdin io.WriteCloser, stdout, stderr io.ReadCloser) *Client {
	return &Client{
		cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr,
		pending:  make(map[string]chan rpcMessage),
		notifyCh: make(chan notification, 256),
		done:     make(chan struct{}),
	}
}

func (c *Client) appendStderr(p []byte) {
	c.errMu.Lock()
	defer c.errMu.Unlock()

	if len(c.stderrTail) < stderrTailBytes {
		c.stderrTail = append(c.stderrTail, p...)
		if len(c.stderrTail) > stderrTailBytes {
			c.stderrTail = c.stderrTail[:stderrTailBytes]
		}
	}
}

func (c *Client) stderrLen() int {
	c.errMu.Lock()
	defer c.errMu.Unlock()

	return len(c.stderrTail)
}

func (c *Client) stderrSince(offset int) string {
	c.errMu.Lock()
	defer c.errMu.Unlock()

	if offset >= len(c.stderrTail) {
		return ""
	}

	return string(c.stderrTail[offset:])
}

func (c *Client) waitLoop() {
	err := c.cmd.Wait()

	c.errMu.Lock()
	c.exitErr = err
	c.errMu.Unlock()

	close(c.waitDone)
	c.closeDone()
}

func (c *Client) closeDone() {
	c.mu.Lock()
	defer c.mu.Unlock()

	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

func (c *Client) readLoop() {
	defer c.closeDone()

	r := bufio.NewReaderSize(c.stdout, 64<<10)
	buf := make([]byte, 0, 64<<10)

	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			buf = append(buf, line...)
			if len(buf) > maxLineBytes {
				buf = buf[len(buf)-maxLineBytes:]
			}

			if bytes.IndexByte(buf, '\n') >= 0 {
				c.dispatch(bytes.TrimSpace(buf))
				buf = buf[:0]
			}
		}

		if err != nil {
			if err != io.EOF {
				c.errMu.Lock()
				c.exitErr = err
				c.errMu.Unlock()
			}

			return
		}
	}
}

func (c *Client) dispatch(line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		return // A banner or other output that is not JSON.
	}

	if msg.Method != "" && len(msg.ID) == 0 {
		c.notifyMu.Lock()
		select {
		case c.notifyCh <- notification{Method: msg.Method, Params: msg.Params}:
		default: // A bounded queue: dropped rather than blocking the agent.
		}
		c.notifyMu.Unlock()

		return
	}

	if len(msg.ID) == 0 {
		return
	}

	key := string(msg.ID)

	c.mu.Lock()
	ch := c.pending[key]
	delete(c.pending, key)
	c.mu.Unlock()

	if ch != nil {
		select {
		case ch <- msg:
		default:
		}
	}
}

// Call sends a JSON-RPC request and waits for its answer. It fails at once when the subprocess exits.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	idBytes, _ := json.Marshal(id) //nolint:errchkjson // An int always encodes.

	payload, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  any             `json:"params"`
	}{"2.0", idBytes, method, params})
	if err != nil {
		return nil, fmt.Errorf("acp marshal %s: %w", method, err)
	}

	ch := make(chan rpcMessage, 1)

	c.mu.Lock()
	c.pending[string(idBytes)] = ch
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, string(idBytes))
		c.mu.Unlock()
	}()

	if err := c.writeLine(payload); err != nil {
		return nil, fmt.Errorf("acp write %s: %w", method, err)
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}

		return resp.Result, nil
	case <-c.done:
		return nil, c.processError()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Notification sends a JSON-RPC notification, such as session/cancel, which has no answer.
func (c *Client) Notification(method string, params any) error {
	payload, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", method, params})
	if err != nil {
		return err
	}

	return c.writeLine(payload)
}

func (c *Client) writeLine(payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	_, err := c.stdin.Write(append(payload, '\n'))

	return err
}

// Notifications are the bounded queue of the agent's notifications.
func (c *Client) Notifications() <-chan notification { return c.notifyCh }

func (c *Client) processError() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()

	switch {
	case c.exitErr != nil && len(c.stderrTail) > 0:
		return fmt.Errorf("acp subprocess exited: %w (stderr: %s)", c.exitErr, string(c.stderrTail))
	case c.exitErr != nil:
		return fmt.Errorf("acp subprocess exited: %w", c.exitErr)
	default:
		return fmt.Errorf("acp subprocess exited")
	}
}

// alive says the subprocess still runs.
func (c *Client) alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// Close ends the subprocess and releases its pipes; it waits for the process to exit. Idempotent.
func (c *Client) Close() {
	c.closeDone()

	_ = c.stdin.Close()
	_ = c.stdout.Close()
	_ = c.stderr.Close()

	if c.cmd != nil && c.cmd.Process != nil && c.waitDone != nil {
		_ = c.cmd.Process.Kill()
		<-c.waitDone
	}
}
