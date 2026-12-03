package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1757, decision 10): the alerting layer wakes a Bot that has no main chat yet, then wakes it
// again. The first wake-up makes its main chat; both are wake-ups of the control plane there, waiting for pi, and
// neither is the owner's turn. A Bot that does not exist is not found.
func TestWakeMainChatWakesTheBotInItsMainChat(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	bot, err := w.s.PutBot(ctx, Bot{Name: "SRE"})
	require.NoError(t, err)

	chat, err := w.s.WakeMainChat(ctx, bot.ID, "A new finding fired.")
	require.NoError(t, err)

	got, err := w.s.GetBot(ctx, bot.ID)
	require.NoError(t, err)
	assert.Equal(t, chat, got.MainChat, "the chat made is the Bot's main chat")

	again, err := w.s.WakeMainChat(ctx, bot.ID, "A finding escalated.")
	require.NoError(t, err)
	assert.Equal(t, chat, again)

	waiting, err := w.s.Undelivered(ctx, chat)
	require.NoError(t, err)
	require.Len(t, waiting, 2)

	for i, text := range []string{"A new finding fired.", "A finding escalated."} {
		assert.Equal(t, ChatSystem, waiting[i].Role)
		assert.Equal(t, ChatWake, waiting[i].Kind)
		assert.Equal(t, text, waiting[i].Text)
	}

	turn, err := whoseTurn(ctx, w.s.read(), chat)
	require.NoError(t, err)
	assert.False(t, turn.own, "a wake-up of the alerting layer is not the owner's turn")

	_, err = w.s.WakeMainChat(ctx, "bot_nope", "A new finding fired.")
	require.ErrorIs(t, err, ErrNotFound)

	_, err = w.s.WakeMainChat(ctx, bot.ID, " ")
	require.ErrorIs(t, err, ErrInvalid)
}
