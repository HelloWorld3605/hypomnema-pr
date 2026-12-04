package coordinator

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// idleCompactPi records every command sent to pi and lets tests inject compact or prompt failures.
type idleCompactPi struct {
	t          *testing.T
	p          *proc
	commands   []string
	steers     int
	prompts    []string
	compactErr string
	promptErr  string
}

func (w *idleCompactPi) Write(line []byte) (int, error) {
	var cmd map[string]any
	if err := json.Unmarshal(line, &cmd); err != nil {
		return 0, err
	}

	kind := fmt.Sprint(cmd["type"])
	w.commands = append(w.commands, kind)

	data, success, errText := json.RawMessage(`{}`), true, ""

	switch kind {
	case "compact":
		if w.compactErr != "" {
			success = false
			errText = w.compactErr
		} else {
			data = json.RawMessage(`{"summary":"compacted","tokensBefore":120000}`)
		}
	case "prompt":
		w.prompts = append(w.prompts, fmt.Sprint(cmd["message"]))
		if cmd["streamingBehavior"] == "steer" {
			w.steers++
		}

		if w.promptErr != "" {
			success = false
			errText = w.promptErr
		} else {
			data = json.RawMessage(`{"disposition":"started"}`)
		}
	}

	reply, err := json.Marshal(map[string]any{
		"type": "response", "id": cmd["id"], "command": kind, "success": success, "error": errText, "data": data,
	})
	if err != nil {
		return 0, err
	}

	w.p.handle(w.t.Context(), reply)

	return len(line), nil
}

func (*idleCompactPi) Close() error { return nil }

func newIdleCompactHarness(t *testing.T) (
	*orchestration.Service, *testClock, *Supervisor, *proc, *idleCompactPi, string,
) {
	t.Helper()

	svc, clock := newStore(t)
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	clock.set(start)

	chat, err := svc.CreateChat(t.Context(), "", "")
	require.NoError(t, err)

	sup := New(svc, Config{Command: []string{"pi"}})
	p := &proc{
		s: sup, chatID: chat.ID, token: "idle-test-pi", done: make(chan struct{}), lastActive: start,
		waiting: map[string]chan response{}, calls: map[string]json.RawMessage{},
	}
	pi := &idleCompactPi{t: t, p: p}
	p.stdin = pi
	sup.procs[chat.ID] = p

	return svc, clock, sup, p, pi, chat.ID
}

// settleTurn records a completed model turn at the clock's current time with the given context token count.
func settleTurn(t *testing.T, svc *orchestration.Service, p *proc, tokens *int64) {
	t.Helper()

	ctx := t.Context()
	p.handle(ctx, []byte(`{"type":"agent_start"}`))
	require.NoError(t, svc.SetChatContextUsage(ctx, p.chatID, orchestration.ContextUsage{
		Window: 400_000, Tokens: tokens,
	}))
	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
}

// Scenario (issue #1928): a Bot chat with > 80k stored context tokens wakes after >= 1h idle (past Anthropic's 1h
// prompt-cache TTL). Even though AddChatMessage advances chats.updated_at before deliver runs, last_turn_at keeps the
// previous turn's finish time, so the supervisor compacts before sending the prompt.
func TestIdleCompactionTriggersAfterOneHourAndLargeContext(t *testing.T) {
	t.Parallel()

	svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
	ctx := t.Context()
	t0 := clock.Now()

	tokens := int64(120_000)
	settleTurn(t, svc, p, &tokens)

	chat, err := svc.GetChat(ctx, chatID)
	require.NoError(t, err)
	require.NotNil(t, chat.LastTurnAt)
	assert.Equal(t, t0, *chat.LastTurnAt)

	// Wake the chat exactly at the 1h cache-TTL boundary; AddChatMessage advances updated_at to t0+1h before deliver.
	t1 := t0.Add(time.Hour)
	clock.set(t1)
	_, err = svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "continue where we left off")
	require.NoError(t, err)

	require.NoError(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
	assert.Zero(t, pi.steers, "prompt after idle compaction must start a fresh turn, not steer")
	assert.Equal(t, []string{"continue where we left off"}, pi.prompts)

	// Settling the new turn advances last_turn_at to t1.
	small := int64(25_000)
	settleTurn(t, svc, p, &small)

	chat, err = svc.GetChat(ctx, chatID)
	require.NoError(t, err)
	require.NotNil(t, chat.LastTurnAt)
	assert.Equal(t, t1, *chat.LastTurnAt)
}

func TestIdleCompactionSkipsWarmSmallAndUnmeasuredChats(t *testing.T) {
	t.Parallel()

	t.Run("warm chat under 1h idle", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		tokens := int64(150_000)
		settleTurn(t, svc, p, &tokens)

		clock.set(t0.Add(time.Hour - time.Second))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "quick follow-up")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})

	t.Run("small chat at or below 80k tokens", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		tokens := int64(80_000)
		settleTurn(t, svc, p, &tokens)

		clock.set(t0.Add(2 * time.Hour))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "small idle thread")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})

	t.Run("no measured tokens after prior compaction", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		settleTurn(t, svc, p, nil)

		clock.set(t0.Add(2 * time.Hour))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "already compacted")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})

	t.Run("no recorded last_turn_at", func(t *testing.T) {
		t.Parallel()

		svc, clock, sup, _, pi, chatID := newIdleCompactHarness(t)
		ctx := t.Context()
		t0 := clock.Now()

		tokens := int64(150_000)
		require.NoError(t, svc.SetChatContextUsage(ctx, chatID, orchestration.ContextUsage{
			Window: 400_000, Tokens: &tokens,
		}))

		clock.set(t0.Add(2 * time.Hour))
		_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "pre-migration chat")
		require.NoError(t, err)

		require.NoError(t, sup.deliver(ctx, chatID))
		assert.Equal(t, []string{"prompt"}, pi.commands)
	})
}

// Scenario (issue #1928): idle compaction fails open — a failed compact command never blocks the owner's prompt and
// never injects a failure row into the chat, and a retry on the same stale last_turn_at does not loop on compact.
func TestIdleCompactionFailsOpenAndDoesNotLoop(t *testing.T) {
	t.Parallel()

	svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
	ctx := t.Context()
	t0 := clock.Now()

	tokens := int64(120_000)
	settleTurn(t, svc, p, &tokens)

	clock.set(t0.Add(2 * time.Hour))
	_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "do not block me")
	require.NoError(t, err)

	// First delivery: compact fails and prompt also fails, leaving last_turn_at unchanged.
	pi.compactErr = "Nothing to compact (session too small)"
	pi.promptErr = "temporary send failure"

	require.Error(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt"}, pi.commands)

	// Retry delivery with prompt now succeeding: compact is NOT retried for the same last_turn_at.
	pi.promptErr = ""
	require.NoError(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt", "prompt"}, pi.commands)
	assert.Zero(t, pi.steers)

	msgs, err := svc.ListChatMessages(ctx, chatID, 0, 20)
	require.NoError(t, err)

	for _, m := range msgs {
		assert.NotEqual(t, orchestration.ChatFailed, m.Kind, "idle compaction failure must not add a failed row")
	}
}

// Scenario (issue #1928): stopping an idle pi after DefaultIdleAfter (30m) calls exitedMidTurn -> SettleChatTurn on an
// already-settled chat. Because the turn mark is already clear, last_turn_at must NOT advance, so waking at 1h still
// triggers idle compaction.
func TestIdlePiStopDoesNotAdvanceLastTurnAt(t *testing.T) {
	t.Parallel()

	svc, clock, sup, p, pi, chatID := newIdleCompactHarness(t)
	ctx := t.Context()
	t0 := clock.Now()

	tokens := int64(110_000)
	settleTurn(t, svc, p, &tokens)

	// Simulate idle pi reaping at t0+30m.
	clock.set(t0.Add(DefaultIdleAfter))
	sup.exitedMidTurn(ctx, p)

	chat, err := svc.GetChat(ctx, chatID)
	require.NoError(t, err)
	require.NotNil(t, chat.LastTurnAt)
	assert.Equal(t, t0, *chat.LastTurnAt, "exiting an idle pi must not advance last_turn_at")

	// Wake at t0+1h: idle duration is still 1h, so compaction fires.
	clock.set(t0.Add(time.Hour))
	_, err = svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "wake after idle stop")
	require.NoError(t, err)

	require.NoError(t, sup.deliver(ctx, chatID))
	assert.Equal(t, []string{"compact", "prompt"}, pi.commands)
}
