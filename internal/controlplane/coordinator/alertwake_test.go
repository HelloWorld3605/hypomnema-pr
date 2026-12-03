package coordinator

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (review round 1 of PR #1782, issue #1757): the alerting layer wakes the main Bot, and the owner writes in
// its main chat after the wake-up is recorded and before pi takes it. pi is given the wake-up alone, a turn of the
// control plane's: while it runs, the turn is not the owner's, though his message is the chat's newest. Once his
// message is his own turn, it is his; and a wake-up recorded during his turn ends it, given to pi or not.
func TestReviewAlertWakeWithAnOwnerMessageWaiting(t *testing.T) {
	t.Parallel()

	svc, clock := newStore(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

	clock.set(start)
	chat, err := svc.WakeMainChat(ctx, orchestration.DefaultBotID, "A new finding fired in the alerting layer.")
	require.NoError(t, err)

	clock.set(start.Add(time.Second))
	_, err = svc.AddChatMessage(ctx, chat, orchestration.ChatOwner, "what is my WhatsApp saying?")
	require.NoError(t, err)

	owner := func() bool {
		t.Helper()

		mine, err := svc.OwnerTurn(ctx, chat)
		require.NoError(t, err)

		return mine
	}

	sup, p, pi := scriptedSupervisor(t, svc, chat)

	require.NoError(t, sup.deliver(ctx, chat))
	require.Len(t, pi.prompts, 1)
	assert.Contains(t, pi.prompts[0], "A new finding fired in the alerting layer.")
	assert.NotContains(t, pi.prompts[0], "WhatsApp", "the wake-up is a turn of its own")
	assert.False(t, owner(), "pi was given only the wake-up: the turn is not the owner's")

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	require.NoError(t, sup.deliver(ctx, chat))
	require.Len(t, pi.prompts, 2)
	assert.Equal(t, "what is my WhatsApp saying?", pi.prompts[1])
	assert.True(t, owner(), "his message given to pi is his turn")

	clock.set(start.Add(2 * time.Second))
	_, err = svc.WakeMainChat(ctx, orchestration.DefaultBotID, "A finding escalated to critical.")
	require.NoError(t, err)
	assert.False(t, owner(), "a wake-up recorded during his turn ends it before pi takes it")

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	require.NoError(t, sup.deliver(ctx, chat))
	require.Len(t, pi.prompts, 3)
	assert.Contains(t, pi.prompts[2], "A finding escalated to critical.")
	assert.False(t, owner(), "the wake-up's turn is not his")
}

// Scenario (review round 2 of PR #1782): pi works on the owner's turn and he queues another message; the alerting
// layer then wakes the Bot. His queued message goes first, written into the chat after the wake-up (a higher seq),
// and the wake-up is pi's next turn of its own: while it runs, the turn is not his, though his message is the chat's
// newest row.
func TestReviewQueuedOwnerBeforeAlert(t *testing.T) {
	t.Parallel()

	svc, clock := newStore(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	clock.set(start)

	chat, _, err := svc.OpenMainChat(ctx, orchestration.DefaultBotID, "", "", orchestration.ChatModel{})
	require.NoError(t, err)

	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "read my unread mail")
	require.NoError(t, err)

	owner := func() bool {
		t.Helper()

		mine, err := svc.OwnerTurn(ctx, chat.ID)
		require.NoError(t, err)

		return mine
	}

	sup, p, pi := scriptedSupervisor(t, svc, chat.ID)
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 1)
	require.True(t, owner())

	clock.set(start.Add(time.Second))
	_, queued, err := svc.SendOwnerMessage(ctx, chat.ID,
		orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: "and what is my WhatsApp saying?"}, true)
	require.NoError(t, err)
	require.NotNil(t, queued)

	clock.set(start.Add(2 * time.Second))
	_, err = svc.WakeMainChat(ctx, orchestration.DefaultBotID, "A new finding fired in the alerting layer.")
	require.NoError(t, err)

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 2)
	assert.Equal(t, "and what is my WhatsApp saying?", pi.prompts[1], "his queued message waited longest")

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 3)
	assert.Contains(t, pi.prompts[2], "A new finding fired in the alerting layer.")
	assert.NotContains(t, pi.prompts[2], "WhatsApp", "the wake-up is a turn of its own")
	assert.False(t, owner(), "pi was given only the wake-up: the turn is not the owner's")
}

// Scenario (review round 2 of PR #1782): before pi takes a turn, the owner writes, the alerting layer wakes the Bot,
// and he writes again. pi is given his two messages first, as one turn, then the wake-up alone: that turn is not his,
// though his second message has a higher seq than the wake-up.
func TestReviewOwnerMessagesAroundAnAlert(t *testing.T) {
	t.Parallel()

	svc, clock := newStore(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	clock.set(start)

	chat, _, err := svc.OpenMainChat(ctx, orchestration.DefaultBotID, "", "", orchestration.ChatModel{})
	require.NoError(t, err)

	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "read my unread mail")
	require.NoError(t, err)

	clock.set(start.Add(time.Second))
	_, err = svc.WakeMainChat(ctx, orchestration.DefaultBotID, "A new finding fired in the alerting layer.")
	require.NoError(t, err)

	clock.set(start.Add(2 * time.Second))
	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "and my WhatsApp")
	require.NoError(t, err)

	owner := func() bool {
		t.Helper()

		mine, err := svc.OwnerTurn(ctx, chat.ID)
		require.NoError(t, err)

		return mine
	}

	sup, p, pi := scriptedSupervisor(t, svc, chat.ID)
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 1)
	assert.Equal(t, "read my unread mail\n\nand my WhatsApp", pi.prompts[0])
	assert.False(t, owner(), "the wake-up written during his turn, not yet given, ends it")

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 2)
	assert.Contains(t, pi.prompts[1], "A new finding fired in the alerting layer.")
	assert.False(t, owner(), "pi was given only the wake-up: the turn is not the owner's")
}

// Scenario (review round 3 of PR #1782): as TestReviewQueuedOwnerBeforeAlert, but the owner queued more messages
// than any fixed window of recent rows holds. All of them go first, written after the wake-up; then pi is given the
// wake-up alone, and that turn is not his.
func TestReviewManyQueuedOwnerMessagesBeforeAlert(t *testing.T) {
	t.Parallel()

	svc, clock := newStore(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	clock.set(start)

	chat, _, err := svc.OpenMainChat(ctx, orchestration.DefaultBotID, "", "", orchestration.ChatModel{})
	require.NoError(t, err)

	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "read my unread mail")
	require.NoError(t, err)

	sup, p, pi := scriptedSupervisor(t, svc, chat.ID)
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 1)

	clock.set(start.Add(time.Second))

	for i := range 25 {
		_, queued, err := svc.SendOwnerMessage(ctx, chat.ID,
			orchestration.NewChatMessage{Role: orchestration.ChatOwner, Text: fmt.Sprintf("and item %d", i)}, true)
		require.NoError(t, err)
		require.NotNil(t, queued)
	}

	clock.set(start.Add(2 * time.Second))
	_, err = svc.WakeMainChat(ctx, orchestration.DefaultBotID, "A new finding fired in the alerting layer.")
	require.NoError(t, err)

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 2)
	require.Contains(t, pi.prompts[1], "and item 24", "his queued messages go first, as one turn")

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	require.NoError(t, sup.deliver(ctx, chat.ID))
	require.Len(t, pi.prompts, 3)
	assert.Contains(t, pi.prompts[2], "A new finding fired in the alerting layer.")
	assert.NotContains(t, pi.prompts[2], "and item", "the wake-up is a turn of its own")

	mine, err := svc.OwnerTurn(ctx, chat.ID)
	require.NoError(t, err)
	assert.False(t, mine, "pi was given only the wake-up: the turn is not the owner's")
}
