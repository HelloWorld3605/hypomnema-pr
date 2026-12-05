package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const (
	// usageTimeout bounds one quota reading (Orca's ANTIGRAVITY_USAGE_TIMEOUT_MS); agy's own deadline is 20 s.
	usageTimeout = 30 * time.Second
	// maxUsageOutput caps what the reading keeps: the envelope is one line under a kilobyte (Orca's
	// ANTIGRAVITY_USAGE_MAX_OUTPUT_BYTES).
	maxUsageOutput = 512 << 10
	// maxErrorText bounds a failure's words sent back.
	maxErrorText = 2048
)

// Service serves the control plane's agy requests on this node.
type Service struct {
	// Home is where each account's own home is kept: <Home>/<account>.
	Home string
	// Binary finds agy: the node's own copy, or the one on the PATH.
	Binary func() (string, error)
	// NodeExe is the running hypomnema-node binary, used to provide a loopback-only `nc` fallback on PATH
	// for `agy --ide-mcp-port` when the machine lacks system `nc` (upgraded or minimal nodes; PR #2030 P1).
	NodeExe string
	Logger  *slog.Logger
	pool    *Pool
	manager *Manager
}

// NewService is a Service with 9router-go's pool and manager bounds.
func NewService(home string, binary func() (string, error), logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Service{
		Home: home, Binary: binary, Logger: logger, pool: NewPool(0, 0), manager: NewManager(0, 0, 0),
	}
}

// Close ends every warm worker.
func (s *Service) Close() { s.pool.Close() }

// Sweep ends the workers idle past their time.
func (s *Service) Sweep() { s.pool.Sweep() }

// Serve answers one request with its events, the last of which is AgyDone, AgyUsageRead or AgyFailed. emit's error
// (the control plane gone) ends the work.
func (s *Service) Serve(ctx context.Context, req nodeproto.AgyRequest, emit func(nodeproto.AgyEvent) error) error {
	var err error

	switch req.Kind {
	case nodeproto.AgyTurn:
		err = s.turn(ctx, req, emit)
	case nodeproto.AgyUsage:
		err = s.usage(ctx, req, emit)
	default:
		err = fmt.Errorf("unknown agy request %q", req.Kind)
	}

	if err == nil || ctx.Err() != nil {
		return err
	}

	return emit(nodeproto.AgyEvent{Kind: nodeproto.AgyFailed, Error: failure(err)})
}

// turn runs one chat turn. The tool calls agy makes go out as they come; the turn's end is one AgyDone.
func (s *Service) turn(ctx context.Context, req nodeproto.AgyRequest, emit func(nodeproto.AgyEvent) error) error {
	var chat ChatRequest
	if err := json.Unmarshal(req.Body, &chat); err != nil {
		return fmt.Errorf("the chat body does not parse: %w", err)
	}

	bin, root, err := s.prepare(req)
	if err != nil {
		return err
	}

	// The account's one worker first, then a place on the node: a turn waiting for its account takes no place
	// another account's turn could use.
	// Both waits share the Manager's one waiter slot and one deadline.
	wctx, admitted, err := s.manager.Admit(ctx)
	if err != nil {
		return err
	}
	defer admitted()

	home, err := s.pool.claim(wctx, root)
	if err != nil {
		return busyOnDeadline(ctx, err)
	}
	defer home()

	release, err := s.manager.take(wctx)
	if err != nil {
		return busyOnDeadline(ctx, err)
	}
	defer release()
	admitted() // The turn has its place: it no longer waits.

	opts := TurnOptions{
		AccountRoot: root, Credentials: req.Credentials,
		MCPTools:   ToolsFromOpenAI(chat.Tools),
		FallbackNC: s.NodeExe,
	}

	var (
		sendErr error
		tokens  *nodeproto.Usage
	)

	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	err = runTurn(turnCtx, s.pool, opts, bin, req.Model, &chat, func(ev TurnEvent) {
		if sendErr != nil {
			return
		}

		var out nodeproto.AgyEvent

		switch ev.Kind {
		case UpdateText:
			out = nodeproto.AgyEvent{Kind: nodeproto.AgyText, Text: ev.Text}
		case UpdateThinking:
			out = nodeproto.AgyEvent{Kind: nodeproto.AgyThinking, Text: ev.Text}
		case UpdateUsage:
			// The nudged turns of one request add up.
			if tokens == nil {
				tokens = &nodeproto.Usage{}
			}

			tokens.Input += ev.Usage.Input
			tokens.Output += ev.Usage.Output
			tokens.CacheRead += ev.Usage.CacheRead
			tokens.CacheWrite += ev.Usage.CacheWrite
			tokens.Reasoning += ev.Usage.Reasoning

			return
		case UpdateToolCall:
			out = nodeproto.AgyEvent{Kind: nodeproto.AgyToolCall, ToolCall: &nodeproto.AgyToolCallPart{
				ID: ev.ToolCall.ID, Name: ev.ToolCall.Name, Arguments: string(ev.ToolCall.Args),
			}}
		default:
			return
		}

		if sendErr = emit(out); sendErr != nil {
			cancel() // The control plane left: the prompt is canceled and the worker kept.
		}
	})

	if sendErr != nil {
		return sendErr
	}

	if err != nil {
		return err
	}

	return emit(nodeproto.AgyEvent{Kind: nodeproto.AgyDone, Tokens: tokens})
}

// prepare finds agy and the account's home.
func (s *Service) prepare(req nodeproto.AgyRequest) (string, string, error) {
	if req.Credentials.AccessToken == "" || req.Credentials.RefreshToken == "" {
		return "", "", fmt.Errorf("%w: the request carries no token pair", ErrAuth)
	}

	if s.Binary == nil {
		return "", "", ErrBinary
	}

	bin, err := s.Binary()
	if err != nil || bin == "" {
		return "", "", fmt.Errorf("%w: %v", ErrBinary, err) //nolint:errorlint // ErrBinary is the kind.
	}

	return bin, filepath.Join(s.Home, accountFolder(req.AccountID)), nil
}

// usage reads the account's quota with `agy -p /usage` and sends agy's envelope as it wrote it (Orca's
// antigravity-usage-fetcher.ts and antigravity-usage-response.ts).
func (s *Service) usage(ctx context.Context, req nodeproto.AgyRequest, emit func(nodeproto.AgyEvent) error) error {
	bin, root, err := s.prepare(req)
	if err != nil {
		return err
	}

	release, err := s.manager.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()

	dir, err := NewAccountDir(root)
	if err != nil {
		return err
	}

	if err := dir.WriteCredentials(req.Credentials, time.Now()); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, usageTimeout)
	defer cancel()

	var stdout, stderr bytes.Buffer

	cmd := s.pool.command(bin, dir).usage(ctx)
	cmd.Stdout = &capped{w: &stdout, left: maxUsageOutput}
	cmd.Stderr = &capped{w: &stderr, left: maxErrorText}

	runErr := cmd.Run()

	if line, ok := usageEnvelope(stdout.String()); ok {
		return emit(nodeproto.AgyEvent{Kind: nodeproto.AgyUsageRead, Usage: line})
	}

	if text := errorEnvelope(stdout.String()); text != "" {
		return classifyError(fmt.Errorf("agy /usage: %s", text))
	}

	var exit *exec.ExitError

	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("agy /usage did not answer within %s", usageTimeout)
	case errors.As(runErr, &exit):
		return classifyError(fmt.Errorf("agy /usage exited with %s: %s", exit.ProcessState, firstLine(stderr.String())))
	case runErr != nil:
		return fmt.Errorf("%w: %w", ErrBinary, runErr)
	default:
		return fmt.Errorf("agy /usage printed no usage")
	}
}

// usageEnvelope finds agy's usage reply among the lines it printed: status SUCCESS and a command named usage. A
// reply that ran a model turn is refused, as Orca stops asking an agy that answers /usage as a prompt
// (didRunModelTurn).
func usageEnvelope(stdout string) (json.RawMessage, bool) {
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}

		var v struct {
			Status         string `json:"status"`
			ConversationID string `json:"conversation_id"`
			NumTurns       int    `json:"num_turns"`
			Command        *struct {
				Name string `json:"name"`
			} `json:"command"`
		}

		if json.Unmarshal([]byte(line), &v) != nil {
			continue
		}

		if v.NumTurns > 0 || v.ConversationID != "" {
			continue
		}

		if v.Status == "SUCCESS" && v.Command != nil && v.Command.Name == "usage" {
			return json.RawMessage(line), true
		}
	}

	return nil, false
}

// errorEnvelope is agy's own words in a {"status":"ERROR","error":…} envelope (Orca's readAntigravityErrorEnvelope).
func errorEnvelope(stdout string) string {
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}

		var v struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}

		if json.Unmarshal([]byte(line), &v) == nil && v.Status == "ERROR" && v.Error != "" {
			return v.Error
		}
	}

	return ""
}

// failure is an error as the node reports it: its kind and bounded words.
func failure(err error) *nodeproto.AgyError {
	kind := nodeproto.AgyErrFailed

	switch {
	case errors.Is(err, ErrAuth):
		kind = nodeproto.AgyErrAuth
	case errors.Is(err, ErrQuota):
		kind = nodeproto.AgyErrQuota
	case errors.Is(err, ErrPolicy):
		kind = nodeproto.AgyErrPolicy
	case errors.Is(err, ErrVerification):
		kind = nodeproto.AgyErrVerification
	case errors.Is(err, ErrRefusal):
		kind = nodeproto.AgyErrRefusal
	case errors.Is(err, ErrStall):
		kind = nodeproto.AgyErrStall
	case errors.Is(err, ErrNoModel):
		kind = nodeproto.AgyErrNoModel
	case errors.Is(err, ErrBusy):
		kind = nodeproto.AgyErrBusy
	case errors.Is(err, ErrBinary):
		kind = nodeproto.AgyErrUnavailable
	}

	message := err.Error()
	if len(message) > maxErrorText {
		message = message[:maxErrorText]
	}

	return &nodeproto.AgyError{Kind: kind, Message: message}
}

// accountFolder is an account's id as a folder name: letters, digits, - and _ (9router-go's sanitizeID).
func accountFolder(id string) string {
	out := make([]rune, 0, len(id))

	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			out = append(out, r)
		} else {
			out = append(out, '_')
		}
	}

	if len(out) == 0 {
		return "default"
	}

	return string(out)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")

	return line
}

// capped keeps at most left bytes and drops the rest.
type capped struct {
	w    *bytes.Buffer
	left int
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > c.left {
		p = p[:c.left]
	}

	c.left -= len(p)
	c.w.Write(p)

	return n, nil
}
