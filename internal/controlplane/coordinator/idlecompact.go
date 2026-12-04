package coordinator

import (
	"context"
	"log/slog"
	"time"
)

// Idle compaction for Bot chats waking after Anthropic's 1h prompt-cache TTL has expired (issue #1928).
// From: Hermes idle_compact_after_seconds (cli-config.yaml.example:812-820, agent/turn_context_compaction.py:144-215)
// and OpenClaw contextPruning.mode: cache-ttl (src/agents/embedded-agent-runner/cache-ttl.ts).
const (
	// idleCompactAfter is how long a chat must have been idle since its last model turn settled before its expired
	// prompt-cache history is compacted up front (Anthropic 1h prompt-cache TTL).
	idleCompactAfter = time.Hour
	// idleCompactMinTokens is the minimum stored context size that warrants idle compaction, so short idle chats are
	// not summarized needlessly (Hermes's floor check in agent/turn_context_compaction.py:170-186).
	idleCompactMinTokens = 80_000
)

// maybeIdleCompact compacts an idle chat with a large context before sending the next turn so expired history is not
// rewritten cold at cache-write pricing. It fails open on any error so it never blocks the owner's message.
func (s *Supervisor) maybeIdleCompact(ctx context.Context, chatID string, p *proc) {
	st, err := s.svc.ChatIdleState(ctx, chatID)
	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Logger.WarnContext(ctx, "reading chat idle state failed; skipping idle compaction",
				slog.String("event", "coordinator.idle_compact_check_failed"),
				slog.String("chat_id", chatID), slog.Any("error", err))
		}

		return
	}

	if !st.HasLastTurn || st.Idle < idleCompactAfter || !st.HasTokens || st.ContextTokens <= idleCompactMinTokens {
		return
	}

	s.mu.Lock()
	if s.idleCompactTried[chatID] == st.LastTurnAt {
		s.mu.Unlock()

		return
	}

	s.idleCompactTried[chatID] = st.LastTurnAt
	s.mu.Unlock()

	if !p.beginCompact() {
		return
	}

	p.setWorking(true)

	s.cfg.Logger.InfoContext(ctx, "compacting idle chat before next turn",
		slog.String("event", "coordinator.idle_compact"),
		slog.String("chat_id", chatID),
		slog.Duration("idle", st.Idle),
		slog.Int64("context_tokens", st.ContextTokens))

	_, err = p.callWithin(ctx, map[string]any{"type": "compact"}, compactTimeout)
	if err != nil && ctx.Err() == nil {
		s.cfg.Logger.WarnContext(ctx, "idle compaction failed; proceeding with prompt",
			slog.String("event", "coordinator.idle_compact_failed"),
			slog.String("chat_id", chatID), slog.Any("error", err))
	}

	p.stopSettled()

	p.mu.Lock()
	p.compacting = false
	p.mu.Unlock()

	p.setWorking(false)
}
