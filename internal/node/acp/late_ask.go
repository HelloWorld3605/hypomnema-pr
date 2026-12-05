package acp

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/workertools"
)

const (
	// agyMCPCallTimeout is agy's fixed 180 s MCP tools/call deadline (Hermes parked/parked_mcp.py:30,530-534;
	// verified offline in agy 1.5.24 (*McpClientSessionInstance).callToolMCP context.WithTimeoutCause).
	agyMCPCallTimeout = 180 * time.Second
	// agyAskHold bounds how long a native agy worker's MCP ask call blocks before returning an early result and
	// keeping the question open for late delivery in the next session/prompt (issue #2058; omp HOLD_LIMIT_MS =
	// 165_000 in packages/ai/src/providers/antigravity-cli/host.ts:56-58,209-213).
	agyAskHold = 165 * time.Second
	// agyAskCancelMargin is omp's CANCEL_TIMEOUT_MS (host.ts:58,209-213): agyAskHold + agyAskCancelMargin must
	// finish before agyMCPCallTimeout.
	agyAskCancelMargin = 5 * time.Second
)

type lateAsk struct {
	seq     int
	id      string
	body    string
	isError bool
}

// lateAskResultPrompt formats a detached ask answer or refusal as the next session/prompt text for a native agy
// worker, following omp's late-tool-result.md:1-2 and reconcile.ts:155-169 (issue #2058).
func lateAskResultPrompt(questionID, body string, isError bool) string {
	errAttr := ""
	if isError {
		errAttr = ` error="true"`
	}

	//nolint:misspell // omp's own wording (late-tool-result.md:1)
	return fmt.Sprintf("The previous turn was cancelled before the tool transport deadline while the host "+
		"continued running `ask`. That execution has now finished. This is its actual result; "+
		"do not repeat the completed call.\n<tool_result id=%q name=\"ask\"%s>\n%s\n</tool_result>",
		questionID, errAttr, body)
}

func lateQuestionID(dir string, seq int) string {
	if qid, ok := bridge.Marked(dir, seq, "question"); ok && strings.TrimSpace(qid) != "" {
		return strings.TrimSpace(qid)
	}

	return "ask_" + strconv.Itoa(seq)
}

// parkOrDeliverLateAsk checks whether a native agy worker whose prompt just ended without finish has a detached
// (or still-open) ask question on the bridge. If an answer or refusal is already ready, it immediately starts the
// next session/prompt on the same session; if one is still open, it parks the session idle without closing the
// shim or triggering a gap 9 nudge. Returns true when the turn remains open (issue #2058).
func (t *turn) parkOrDeliverLateAsk(ctx context.Context, w *runner.Worker) bool {
	t.mu.Lock()
	canPark := t.failure == "" && t.fault == nil && t.session != ""
	t.mu.Unlock()

	if !canPark {
		return false
	}

	bridgeDir := bridge.Dir(w.Dir())

	qs, err := bridge.Questions(bridgeDir)
	if err != nil || len(qs) == 0 {
		return false
	}

	var (
		ready      *lateAsk
		hasWaiting bool
	)

	for _, q := range qs {
		if bridge.Withdrawn(bridgeDir, q.Seq) || bridge.Delivered(bridgeDir, q.Seq) {
			continue
		}

		answer, answered, err := bridge.Answered(bridgeDir, q.Seq)
		if err != nil {
			answered = false
		}

		reason, refused := bridge.Refused(bridgeDir, q.Seq)
		detached := bridge.Detached(bridgeDir, q.Seq)

		switch {
		case detached && answered:
			if ready == nil {
				ready = &lateAsk{
					seq: q.Seq, id: lateQuestionID(bridgeDir, q.Seq), body: "The answer: " + answer,
				}
			}
		case detached && refused:
			if ready == nil {
				ready = &lateAsk{
					seq: q.Seq, id: lateQuestionID(bridgeDir, q.Seq), body: workertools.Refusal(reason),
					isError: true,
				}
			}
		case detached:
			hasWaiting = true
		case !answered && !refused:
			// agy ended its prompt while ask was still open (e.g., it canceled the MCP call at 180 s right
			// before workertools wrote the detached mark): detach it here so ownership passes cleanly to the
			// runner and Poll delivers the answer in the next session/prompt.
			_ = bridge.Detach(bridgeDir, q.Seq)
			hasWaiting = true
		}
	}

	if ready != nil {
		t.sendLateAskPrompt(ctx, w, *ready)

		return true
	}

	if !hasWaiting {
		return false
	}

	t.mu.Lock()
	session := t.session
	t.promptIdle = true
	t.text.Reset()
	t.replyNotice = ""
	t.turnWorked = false
	t.mu.Unlock()

	w.Logger().InfoContext(ctx, "agy turn ended with an open ask; waiting for late answer on the same session",
		slog.String("event", "node.agy_waiting_late_ask"), slog.String("dispatch_id", w.ID()),
		slog.String("session", session))

	return true
}

// pollLateAsks checks for an answer or refusal to any detached ask while a native agy worker is parked between
// prompts and sends it as the next session/prompt on the same session (issue #2058).
func (t *turn) pollLateAsks(ctx context.Context, w *runner.Worker) bool {
	if w == nil {
		return false
	}

	t.mu.Lock()
	idle := t.promptIdle && !t.done && t.failure == "" && t.fault == nil && t.session != ""
	t.mu.Unlock()

	if !idle {
		return false
	}

	bridgeDir := bridge.Dir(w.Dir())

	qs, err := bridge.Questions(bridgeDir)
	if err != nil {
		return false
	}

	for _, q := range qs {
		if !bridge.Detached(bridgeDir, q.Seq) || bridge.Withdrawn(bridgeDir, q.Seq) || bridge.Delivered(bridgeDir, q.Seq) {
			continue
		}

		if answer, ok, err := bridge.Answered(bridgeDir, q.Seq); err == nil && ok {
			t.sendLateAskPrompt(ctx, w, lateAsk{
				seq: q.Seq, id: lateQuestionID(bridgeDir, q.Seq), body: "The answer: " + answer,
			})

			return true
		}

		if reason, refused := bridge.Refused(bridgeDir, q.Seq); refused {
			t.sendLateAskPrompt(ctx, w, lateAsk{
				seq: q.Seq, id: lateQuestionID(bridgeDir, q.Seq), body: workertools.Refusal(reason), isError: true,
			})

			return true
		}
	}

	return false
}

func (t *turn) sendLateAskPrompt(ctx context.Context, w *runner.Worker, late lateAsk) {
	bridgeDir := bridge.Dir(w.Dir())
	_ = bridge.MarkDelivered(bridgeDir, late.seq)

	t.mu.Lock()
	session := t.session
	reqID := t.nextPromptIDLocked()
	t.promptIdle = false
	t.text.Reset()
	t.replyNotice = ""
	t.fault = nil
	t.turnWorked = false
	t.nudges = 0
	t.mu.Unlock()

	prompt := lateAskResultPrompt(late.id, late.body, late.isError)
	w.Logger().InfoContext(ctx, "delivering late ask result in the next session/prompt",
		slog.String("event", "node.agy_late_ask_delivered"), slog.String("dispatch_id", w.ID()),
		slog.String("session", session), slog.String("question_id", late.id), slog.Int("seq", late.seq),
		slog.Bool("is_error", late.isError))
	w.Report(ctx, w.Send(ctx, request(reqID, "session/prompt", map[string]any{
		"sessionId": session,
		"prompt":    []any{map[string]any{"type": "text", "text": prompt}},
	})))
}
