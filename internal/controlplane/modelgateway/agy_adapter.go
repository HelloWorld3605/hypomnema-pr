package modelgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/antigravity"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/resetwait"
)

// Antigravity through the official agy CLI on the owner's nodes (issue #1867), beside the direct call of
// antigravity_adapter.go: a provider's mode picks one, agy by default (owner, 2026-12-04). The two share the
// accounts, their tokens and their waits; the gateway still picks the account, refreshes its token and rests it.
// What changes is who calls Google: a node runs `agy acp` with a snapshot of the account's tokens, and the control
// plane makes no Cloud Code call for the request.
//
// From 9router-go's agy-acp provider (internal/proxy/executor/agy_acp.go, internal/acp/agy, MIT): one turn a
// request, the conversation folded into one prompt, the client's tools on an MCP bridge, a tool call that ends the
// turn, errors before the first byte as a status the gateway can fail over on. Orca gives the quota notice's reset
// (src/main/acp/acp-dialects/antigravity-quota-notice.ts, provider-reset-wait.ts). Running one account on several
// nodes at once is the owner's (owner, 2026-12-04): no reference does it.

const (
	// agyNodeSlots is how many turns a node runs at once (9router-go's pool of four workers); a node with fewer
	// running is picked first.
	agyNodeSlots = 4
	// agyMissingFor is how long a node that said it has no agy is left out before it is asked again.
	agyMissingFor = 10 * time.Minute
)

// The modes of an Antigravity provider (orchestration.AntigravityAgy and AntigravityDirect).
const (
	AntigravityAgy    = "agy"
	AntigravityDirect = "direct"
)

// AgyNodes is the nodes' side of the agy mode; the control plane's wiring gives it.
type AgyNodes interface {
	// Mode is how a provider's turns are served: AntigravityAgy or AntigravityDirect.
	Mode(ctx context.Context, provider string) (string, error)
	// Nodes are the nodes that may serve agy turns now: active, connected and in the pool.
	Nodes(ctx context.Context) ([]string, error)
	// Open opens an agy stream on a node.
	Open(ctx context.Context, nodeID string) (AgyStream, error)
}

// AgyStream is one agy request on a node.
type AgyStream interface {
	Send(ctx context.Context, req nodeproto.AgyRequest) error
	Next(ctx context.Context) (nodeproto.AgyEvent, error)
	Close()
}

// AgyCredentials is what the accounts give for an agy request: the account's OAuth pair, refreshed first when it
// ends soon, so that agy never refreshes it itself (the control plane owns the refresh).
type AgyCredentials interface {
	AgyCredentials(ctx context.Context, accountID string) (nodeproto.AgyCredentials, error)
}

// agyState is what the gateway keeps of the nodes while it runs: the turns each runs, the accounts it runs them
// for, and the nodes without agy.
type agyState struct {
	nodes AgyNodes

	mu   sync.Mutex
	load map[string]int
	// accounts counts each node's turns by account: a node runs one worker an account, so a turn of an account the
	// node already runs waits there (internal/node/agy's Pool).
	accounts map[agyTurnOf]int
	missing  map[string]time.Time
}

// agyTurnOf is an account on a node.
type agyTurnOf struct{ node, account string }

func newAgyState(nodes AgyNodes) *agyState {
	if nodes == nil {
		return nil
	}

	return &agyState{
		nodes: nodes, load: map[string]int{}, accounts: map[agyTurnOf]int{}, missing: map[string]time.Time{},
	}
}

// usesAgy says a provider's turns go to agy on the nodes.
func (s *Server) usesAgy(ctx context.Context, provider string) bool {
	if s.agy == nil {
		return false
	}

	mode, err := s.agy.nodes.Mode(ctx, provider)
	if err != nil {
		s.logger.WarnContext(ctx, "reading the Antigravity mode", slog.String("provider", provider),
			slog.String("error", err.Error()))

		return false
	}

	return mode == AntigravityAgy
}

// order is the nodes to try for an account: those not running it first, as there its turn does not wait for its
// one worker, then those with the most free places; a node known to lack agy is left out.
func (a *agyState) order(nodes []string, account string, now time.Time) []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	out := make([]string, 0, len(nodes))

	for _, n := range nodes {
		if until, ok := a.missing[n]; ok && now.Before(until) {
			continue
		}

		delete(a.missing, n)
		out = append(out, n)
	}

	slices.SortStableFunc(out, func(x, y string) int {
		if bx, by := a.accounts[agyTurnOf{x, account}] > 0, a.accounts[agyTurnOf{y, account}] > 0; bx != by {
			if bx {
				return 1
			}

			return -1
		}

		return min(a.load[x], agyNodeSlots) - min(a.load[y], agyNodeSlots)
	})

	return out
}

func (a *agyState) enter(node, account string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.load[node]++
	a.accounts[agyTurnOf{node, account}]++
}

func (a *agyState) leave(node, account string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.load[node]--; a.load[node] <= 0 {
		delete(a.load, node)
	}

	of := agyTurnOf{node, account}
	if a.accounts[of]--; a.accounts[of] <= 0 {
		delete(a.accounts, of)
	}
}

func (a *agyState) lacks(node string, until time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.missing[node] = until
}

// agyAttempt serves a request under one account with agy on a node. A token agy refuses is refreshed once and the
// turn sent again, as the direct path does with a 401.
func (s *Server) agyAttempt(ctx context.Context, call chatCall, token AccountToken) (*http.Response, error) {
	// Until a turn reports its tokens (issue #1996), the request is recorded without them, as an older agy's is
	// (issue #1867).
	noteUntokened(ctx)

	model := call.upstream.Model
	accountID := token.AccountID

	if entered, resp, err := s.antigravityEnter(ctx, accountID, model); !entered {
		return resp, err
	}

	release := sync.OnceFunc(func() { s.antigravity.leave(accountID) })

	resp, failure, err := s.agyServe(ctx, call, token, release)
	if err == nil && failure != nil && failure.Kind == nodeproto.AgyErrAuth {
		refused := s.agyFailureResponse(failure)

		resp, err = s.retryRefusedAccount(ctx, refused, &token, listedModel(model), true,
			func(fresh AccountToken) (*http.Response, error) {
				again, f, err := s.agyServe(ctx, call, fresh, release)
				failure = f

				if err == nil && f != nil {
					return s.agyFailureResponse(f), nil
				}

				return again, err
			})

		if err == nil && failure != nil {
			// Refused again, or not renewed: what an auth failure calls for.
			drain(resp)

			// The place is kept until the refusal is recorded, so the request next in line sees the account rest.
			defer release()

			return s.agyRefused(ctx, token, model, failure), nil
		}
	} else if err == nil && failure != nil {
		defer release()

		return s.agyRefused(ctx, token, model, failure), nil
	}

	if err != nil {
		release()

		if errors.Is(err, ErrAccountResting) {
			return antigravityResting(), nil
		}

		return nil, err
	}

	return resp, nil
}

// agyFailureResponse is a failure as the status it stands for, for retryRefusedAccount to read.
func (s *Server) agyFailureResponse(f *nodeproto.AgyError) *http.Response {
	af := agyFailure(f)

	return openAIError(af.Status, typeServer, af.Code, af.Message, 0)
}

// agyServe sends the turn to the nodes in order until one takes it: a node that has no agy, is busy or cannot be
// reached is passed over. It returns the answer once the first event shows the turn is alive, or the failure the
// node reported before it, or no node's 503.
func (s *Server) agyServe(
	ctx context.Context, call chatCall, token AccountToken, release func(),
) (*http.Response, *nodeproto.AgyError, error) {
	creds, err := s.agyCredentials(ctx, token)
	if err != nil {
		return nil, nil, err
	}

	nodes, err := s.agy.nodes.Nodes(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the nodes that run agy: %w", err)
	}

	req := nodeproto.AgyRequest{
		Kind: nodeproto.AgyTurn, AccountID: token.AccountID, Credentials: creds, Model: call.upstream.Model,
		Body: call.req.raw,
	}

	var busy *nodeproto.AgyError

	for _, node := range s.agy.order(nodes, token.AccountID, s.svc.clock.Now()) {
		if err := s.checkAntigravityVerification(ctx, token); err != nil {
			return nil, nil, err
		}

		// The node's place is taken while it is asked, so that a turn opened meanwhile goes to another.
		s.agy.enter(node, token.AccountID)

		stream, first, err := s.agyOpen(ctx, node, req)
		if err != nil {
			s.agy.leave(node, token.AccountID)

			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}

			s.logger.WarnContext(ctx, "a node could not take an agy turn", slog.String("node_id", node),
				slog.String("error", err.Error()))

			continue
		}

		if first.Kind == nodeproto.AgyFailed && first.Error != nil {
			s.agy.leave(node, token.AccountID)

			switch first.Error.Kind {
			case nodeproto.AgyErrUnavailable:
				stream.Close()
				s.agy.lacks(node, s.svc.clock.Now().Add(agyMissingFor))
				s.logger.WarnContext(ctx, "a node has no agy it can run", slog.String("node_id", node),
					slog.String("reason", first.Error.Message))

				continue
			case nodeproto.AgyErrBusy:
				stream.Close()

				busy = first.Error

				continue
			}

			stream.Close()

			return nil, first.Error, nil
		}

		resp, err := s.agyAnswer(ctx, call, token, node, stream, first, release)

		return resp, nil, err
	}

	release()

	if busy != nil {
		return openAIError(http.StatusServiceUnavailable, typeServer, "agy_busy",
			"every node's agy is busy: "+busy.Message, time.Second), nil, nil
	}

	return egressUnavailableResponse("no node can run agy for Antigravity"), nil, nil
}

// agyOpen opens a stream on a node, sends the request and reads the first event.
func (s *Server) agyOpen(
	ctx context.Context, node string, req nodeproto.AgyRequest,
) (AgyStream, nodeproto.AgyEvent, error) {
	stream, err := s.agy.nodes.Open(ctx, node)
	if err != nil {
		return nil, nodeproto.AgyEvent{}, err
	}

	if err := stream.Send(ctx, req); err != nil {
		stream.Close()

		return nil, nodeproto.AgyEvent{}, err
	}

	first, err := stream.Next(ctx)
	if err != nil {
		stream.Close()

		return nil, nodeproto.AgyEvent{}, err
	}

	return stream, first, nil
}

// agyCredentials is the account's token pair for the node.
func (s *Server) agyCredentials(ctx context.Context, token AccountToken) (nodeproto.AgyCredentials, error) {
	accounts, ok := s.accounts.(AgyCredentials)
	if !ok {
		return nodeproto.AgyCredentials{}, fmt.Errorf("%w: the accounts give no token pair for agy", ErrNoAccount)
	}

	creds, err := accounts.AgyCredentials(ctx, token.AccountID)
	if err != nil {
		return nodeproto.AgyCredentials{}, err
	}

	return creds, nil
}

// agyAnswer is the answer of a turn whose first event came: the node's events as a stream the translation reads.
func (s *Server) agyAnswer(
	ctx context.Context, call chatCall, token AccountToken, node string, stream AgyStream, first nodeproto.AgyEvent,
	release func(),
) (*http.Response, error) {
	reader, writer := io.Pipe()

	go func() {
		ev := first

		for {
			data, _ := json.Marshal(ev) //nolint:errchkjson // A struct of strings always encodes.
			if _, err := fmt.Fprintf(writer, "data: %s\n\n", data); err != nil {
				return
			}

			if ev.Kind == nodeproto.AgyDone || ev.Kind == nodeproto.AgyFailed {
				_ = writer.Close()

				return
			}

			var err error
			if ev, err = stream.Next(ctx); err != nil {
				_ = writer.CloseWithError(err)

				return
			}
		}
	}()

	now := s.svc.clock.Now()
	t := newAgyTranslation(s.svc.newID("chatcmpl"), now.Unix(), call.model)
	model := call.upstream.Model
	// Taken on the handler's goroutine; the translation of a stream runs on its own (issue #2106).
	report := agyReportOf(ctx)

	upstream := &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: &agyBody{PipeReader: reader, close: stream.Close},
	}

	return s.translated(ctx, call, upstream, translation{
		event: func(data []byte) [][]byte {
			chunks := t.event(data)
			if t.tokens != nil && report != nil {
				report.tokens.Store(t.tokens)
			}

			return chunks
		},
		finished: t.finished, completion: t.completion,
		failed: func() bool { return t.failure != nil },
		release: func() {
			stream.Close()
			s.agy.leave(node, token.AccountID)
			release()
		},
		opened:    func() { s.accountState.served(token.AccountID) },
		succeeded: func() { s.antigravityVerified(ctx, token) },
		refusal: func(rest bool) *http.Response {
			f := t.failure
			if f == nil {
				return openAIError(http.StatusBadGateway, typeServer, "upstream_truncated",
					"agy ended its answer early", 0)
			}

			if !rest {
				af := agyFailure(f)

				return openAIError(af.Status, typeServer, af.Code, af.Message, 0)
			}

			return s.agyRefused(ctx, token, model, f)
		},
	})
}

// agyBody is the node's events as a body: closing it ends the stream on the node.
type agyBody struct {
	*io.PipeReader

	close func()
}

func (b *agyBody) Close() error {
	b.close()

	return b.PipeReader.Close()
}

// agyRefused does what a failure agy reported calls for, as the direct path does for Google's refusal
// (antigravityRefused): a used-up quota waits until its reset, a banned account is taken out of use, a refused token
// rests for a new sign-in, and the client gets the status.
func (s *Server) agyRefused(ctx context.Context, token AccountToken, model string, f *nodeproto.AgyError,
) *http.Response {
	failure := agyFailure(f)

	switch f.Kind {
	case nodeproto.AgyErrRefusal:
		// The request's content: nothing rests and the turn ends.
		return openAIError(failure.Status, typeInvalidRequest, failure.Code, failure.Message, 0)
	case nodeproto.AgyErrNoModel:
		// The account's agy does not list the model: nothing of the account rests, the next one is tried.
		return openAIError(failure.Status, typeInvalidRequest, failure.Code, failure.Message, 0)
	case nodeproto.AgyErrPolicy:
		// agy reports a ban in words, with no typed TOS_VIOLATION detail and no appeal link: the account rests a day,
		// as before issue #1841 took a typed one off until the owner turns it on (antigravitySuspended).
		s.antigravityPark(ctx, token, s.svc.clock.Now().Add(antigravitySuspended),
			"suspended by Google for its terms of service", failure)

		return openAIError(http.StatusServiceUnavailable, typeServer, "account_suspended",
			"Google has suspended the Antigravity account", 0)
	}

	return s.antigravityRefused(ctx, token, model, failure)
}

// agyFailure is a failure agy reported as the direct path's refusal of the same cause.
func agyFailure(f *nodeproto.AgyError) *antigravity.Failure {
	message := "agy: " + f.Message

	switch f.Kind {
	case nodeproto.AgyErrAuth:
		return &antigravity.Failure{Status: http.StatusUnauthorized, Code: "UNAUTHENTICATED", Message: message}
	case nodeproto.AgyErrQuota:
		reason := antigravity.ReasonRateLimited
		if agyQuotaWords.MatchString(f.Message) || strings.Contains(strings.ToLower(f.Message), "quota") {
			reason = antigravity.ReasonQuotaExhausted
		}

		return &antigravity.Failure{
			Status: http.StatusTooManyRequests, Code: "RESOURCE_EXHAUSTED", Message: message, Reason: reason,
			RetryAfter: resetwait.Parse(f.Message),
		}
	case nodeproto.AgyErrPolicy:
		return &antigravity.Failure{
			Status: http.StatusForbidden, Code: "PERMISSION_DENIED", Message: message,
			Reason: antigravity.ReasonTermsViolation,
		}
	case nodeproto.AgyErrVerification:
		return &antigravity.Failure{
			Status: http.StatusForbidden, Code: "PERMISSION_DENIED", Message: message,
			Reason: antigravity.ReasonVerification,
		}
	case nodeproto.AgyErrRefusal:
		return &antigravity.Failure{Status: http.StatusBadRequest, Code: "content_filter", Message: message}
	case nodeproto.AgyErrNoModel:
		return &antigravity.Failure{Status: http.StatusNotFound, Code: "model_not_found", Message: message}
	case nodeproto.AgyErrStall:
		return &antigravity.Failure{Status: http.StatusBadGateway, Code: "agy_stalled", Message: message}
	default:
		return &antigravity.Failure{Status: http.StatusBadGateway, Code: "agy_failed", Message: message}
	}
}

// agyQuotaWords are the words of a used-up quota (Orca's ANTIGRAVITY_QUOTA_WORDS).
var agyQuotaWords = regexp.MustCompile(`(?i)individual quota reached|exhausted your (?:quota|capacity) on this ` +
	`model|RESOURCE_EXHAUSTED|exceeded your current quota|quota exceeded for|usage limit reached`)

// agyTranslation turns the node's events into OpenAI's chat chunks, as 9router-go's executor builds them
// (agy_acp.go): text as content, thinking as reasoning_content, the tool calls as tool_calls deltas with an index,
// and a last chunk with stop or tool_calls. the done event's tokens, when agy reported them (issue #1996), are the answer's usage.
type agyTranslation struct {
	id      string
	created int64
	model   string

	roleSent  bool
	content   strings.Builder
	reasoning strings.Builder
	calls     []nodeproto.AgyToolCallPart
	finish    string
	failure   *nodeproto.AgyError
	// usage is what the turn consumed, as OpenAI's usage object; nil when agy reported none (issue #1996).
	usage map[string]any
	// tokens is the same as the gateway records it, its zeros kept (issue #2106); nil when agy reported none.
	tokens *Tokens
}

func newAgyTranslation(id string, created int64, model string) *agyTranslation {
	return &agyTranslation{id: id, created: created, model: model}
}

func (t *agyTranslation) finished() bool { return t.finish != "" }

func (t *agyTranslation) event(data []byte) [][]byte {
	var ev nodeproto.AgyEvent
	if json.Unmarshal(data, &ev) != nil || t.finished() || t.failure != nil {
		return nil
	}

	switch ev.Kind {
	case nodeproto.AgyText:
		if ev.Text == "" {
			return nil
		}

		t.content.WriteString(ev.Text)

		return [][]byte{t.chunk(map[string]any{"content": ev.Text}, "")}
	case nodeproto.AgyThinking:
		if ev.Text == "" {
			return nil
		}

		t.reasoning.WriteString(ev.Text)

		return [][]byte{t.chunk(map[string]any{"reasoning_content": ev.Text}, "")}
	case nodeproto.AgyToolCall:
		if ev.ToolCall == nil {
			return nil
		}

		c := *ev.ToolCall
		if c.Arguments == "" || c.Arguments == "null" {
			c.Arguments = "{}"
		}

		t.calls = append(t.calls, c)

		return [][]byte{t.chunk(map[string]any{"tool_calls": []map[string]any{{
			"index": len(t.calls) - 1, "id": c.ID, "type": "function",
			"function": map[string]any{"name": c.Name, "arguments": c.Arguments},
		}}}, "")}
	case nodeproto.AgyDone:
		t.finish = "stop"
		if len(t.calls) > 0 {
			t.finish = "tool_calls"
		}

		out := [][]byte{t.chunk(map[string]any{}, t.finish)}

		if ev.Tokens != nil {
			tokens := agyTokens(*ev.Tokens)
			t.tokens = &tokens
		}

		if t.usage = agyUsage(ev.Tokens); t.usage != nil {
			// A frame of its own with no choices, which the relay keeps from a client that did not ask for it.
			frame, _ := json.Marshal(map[string]any{ //nolint:errchkjson // Maps of strings and numbers.
				"id": t.id, "object": "chat.completion.chunk", "created": t.created, "model": t.model,
				"choices": []any{}, "usage": t.usage,
			})
			out = append(out, frame)
		}

		return out
	case nodeproto.AgyFailed:
		t.failure = ev.Error
		if t.failure == nil {
			t.failure = &nodeproto.AgyError{Kind: nodeproto.AgyErrFailed, Message: "the node failed the turn"}
		}
	}

	return nil
}

func (t *agyTranslation) chunk(delta map[string]any, finish string) []byte {
	if !t.roleSent {
		delta["role"] = "assistant"
		t.roleSent = true
	}

	choice := map[string]any{"index": 0, "delta": delta, "finish_reason": nil}
	if finish != "" {
		choice["finish_reason"] = finish
	}

	out, _ := json.Marshal(map[string]any{ //nolint:errchkjson // Maps of strings always encode.
		"id": t.id, "object": "chat.completion.chunk", "created": t.created, "model": t.model,
		"choices": []any{choice},
	})

	return out
}

func (t *agyTranslation) completion() []byte {
	message := map[string]any{"role": "assistant", "content": nil}
	if t.content.Len() > 0 {
		message["content"] = t.content.String()
	}

	if t.reasoning.Len() > 0 {
		message["reasoning_content"] = t.reasoning.String()
	}

	if len(t.calls) > 0 {
		calls := make([]map[string]any, 0, len(t.calls))
		for _, c := range t.calls {
			calls = append(calls, map[string]any{
				"id": c.ID, "type": "function", "function": map[string]any{"name": c.Name, "arguments": c.Arguments},
			})
		}

		message["tool_calls"] = calls
	}

	body := map[string]any{
		"id": t.id, "object": "chat.completion", "created": t.created, "model": t.model,
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": t.finish}},
	}
	if t.usage != nil {
		body["usage"] = t.usage
	}

	out, _ := json.Marshal(body) //nolint:errchkjson // Maps of strings always encode.

	return out
}

// agyUsage is a turn's consumption as OpenAI's usage object: the prompt counts what agy sent in, read from the cache
// and written to it, as the gateway's other providers' do; the total is input + output + cache read + cache write,
// the thought tokens being a part of the output (omp step-writer.ts:96-108). The figures are what the turn spent
// across agy's own model calls: consumption, never the context's size (Hermes acp-usage-telemetry.md).
func agyUsage(u *nodeproto.Usage) map[string]any {
	if u == nil {
		return nil
	}

	t := agyTokens(*u)

	return map[string]any{
		"prompt_tokens": t.Prompt, "completion_tokens": t.Completion, "total_tokens": t.Prompt + t.Completion,
		"prompt_tokens_details":       map[string]any{"cached_tokens": t.Cached},
		"completion_tokens_details":   map[string]any{"reasoning_tokens": t.Reasoning},
		"cache_creation_input_tokens": t.CacheWrite,
	}
}

// agyTokens is an agy turn's usage as the gateway counts a request's tokens, for its own agy turns and a native agy
// worker's (issue #2118) alike: the prompt is the input with the cache's reads and writes, the reasoning a part of
// the output.
func agyTokens(u nodeproto.Usage) Tokens {
	return Tokens{
		Prompt: u.Input + u.CacheRead + u.CacheWrite, Completion: u.Output, Cached: u.CacheRead,
		CacheWrite: u.CacheWrite, Reasoning: u.Reasoning,
	}
}
