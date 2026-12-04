package claude

import (
	"context"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

const (
	settleWait     = 2 * time.Second
	staleWorkGrace = 5 * time.Second
	closeGrace     = 30 * time.Second
)

type continuation struct {
	Held    bool      `json:"held,omitempty"`
	Active  bool      `json:"active,omitempty"`
	Running bool      `json:"running,omitempty"`
	Idle    bool      `json:"idle,omitempty"`
	IdleAt  time.Time `json:"idle_at,omitzero"`
	CloseBy time.Time `json:"close_by,omitzero"`
	Failure string    `json:"failure,omitempty"`
}

// armIdle arms the close of a held result's turn once Claude Code settles, and of a turn whose only result is an
// empty notification's once it reports idle (issue #1604), as the Claude Agent SDK ends a run at "idle" after a
// result (src/claude_agent_sdk/_internal/query.py, _on_session_state).
func (t *turn) armIdle(now time.Time) {
	staleHints := t.result != nil && t.result.Queued > 0 || len(t.toolCalls) > 0

	t.mu.Lock()
	defer t.mu.Unlock()

	held := t.wait.Held && t.result != nil
	if !held && !t.noticeIdleLocked() || !t.wait.CloseBy.IsZero() || t.background ||
		t.wait.Active || t.wait.Running || (staleHints && !t.wait.Idle) {
		t.wait.IdleAt = time.Time{}
	} else if t.wait.IdleAt.IsZero() {
		t.wait.IdleAt = now.Add(settleWait)
		if staleHints {
			t.wait.IdleAt = now.Add(staleWorkGrace)
		}
	}
}

// noticeIdleLocked says Claude Code went idle after an empty notification's result with no real result: no turn follows.
func (t *turn) noticeIdleLocked() bool {
	return t.notice != nil && t.result == nil && t.wait.Idle
}

func (t *turn) closeInput(ctx context.Context, w *runner.Worker, now time.Time) {
	t.mu.Lock()
	t.inputClosed = true
	if (t.wait.Held || t.noticeIdleLocked()) && t.wait.CloseBy.IsZero() {
		t.wait.CloseBy = now.Add(t.closeGrace)
	}
	t.mu.Unlock()
	w.Report(ctx, w.Send(ctx, []byte(shim.CloseLine)))
}

func (t *turn) Poll(ctx context.Context, w *runner.Worker, caughtUp bool) (bool, string) {
	now := time.Now()

	t.mu.Lock()
	reason := t.wait.Failure
	closeBy := t.wait.CloseBy
	idleAt := t.wait.IdleAt
	t.mu.Unlock()

	switch {
	case reason != "":
		return false, reason
	case !closeBy.IsZero() && !now.Before(closeBy):
		reason = "Claude Code did not exit after its input was closed"
	case caughtUp && !idleAt.IsZero() && !now.Before(idleAt):
		t.closeInput(ctx, w, now)
		t.armIdle(now)
		return true, ""
	default:
		return false, ""
	}

	t.mu.Lock()
	t.wait.Failure = reason
	t.mu.Unlock()
	return true, reason
}
