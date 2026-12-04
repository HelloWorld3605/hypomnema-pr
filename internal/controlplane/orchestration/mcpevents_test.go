package orchestration

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1772, decision 20): a server's events wake the Bots they are delivered to, each event once. The
// same event delivered again, as a server's retry or a replay after a restart does, wakes nobody and keeps
// nothing more. Past the limit within the window an event is kept but wakes nobody, and the next that wakes says
// how many were skipped. An event of a server no Bot is given wakes nobody. A Bot deleted meanwhile is passed over.
// Forgetting the server's events forgets its cursors and deliveries.
func TestAnMCPEventWakesItsBotsOnceWithinTheLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	a, err := w.s.PutBot(ctx, Bot{Name: "Docs"})
	require.NoError(t, err)
	b, err := w.s.PutBot(ctx, Bot{Name: "Ops"})
	require.NoError(t, err)

	cursor := "c1"
	deliver := func(id string, bots ...string) MCPEventResult {
		t.Helper()

		got, err := w.s.DeliverMCPEvent(ctx, MCPEventDelivery{
			Label: "docs", Binding: "b1", Name: "page.changed", EventID: id, Cursor: &cursor, Bots: bots,
			Text:  func(skipped int) string { return fmt.Sprintf("event %s, %d skipped", id, skipped) },
			Limit: 2, Window: time.Hour, Keep: 24 * time.Hour,
		})
		require.NoError(t, err)

		return got
	}

	first := deliver("e1", a.ID, b.ID, "bot_gone")
	assert.Equal(t, MCPEventWoke, first.Outcome)
	require.Len(t, first.Chats, 2, "the deleted Bot is passed over")

	assert.Equal(t, MCPEventDuplicate, deliver("e1", a.ID, b.ID).Outcome, "the same event wakes nobody again")

	cursors, err := w.s.MCPEventCursors(ctx, "docs", "b1")
	require.NoError(t, err)
	require.Contains(t, cursors, "page.changed")
	assert.Equal(t, "c1", *cursors["page.changed"], "the cursor is kept with the event")

	assert.Equal(t, MCPEventWoke, deliver("e2", a.ID).Outcome)
	assert.Equal(t, MCPEventRateLimited, deliver("e3", a.ID).Outcome, "the third within the hour is over the limit")
	assert.Equal(t, MCPEventRateLimited, deliver("e4", a.ID).Outcome)
	assert.Equal(t, MCPEventDuplicate, deliver("e3", a.ID).Outcome, "a skipped event is kept as well")
	assert.Equal(t, MCPEventNoBot, deliver("e5").Outcome)

	w.clock.now = w.clock.now.Add(time.Hour + time.Minute)
	assert.Equal(t, MCPEventWoke, deliver("e6", a.ID).Outcome, "the window has passed")

	waiting, err := w.s.Undelivered(ctx, first.Chats[0])
	require.NoError(t, err)

	var texts []string
	for _, m := range waiting {
		assert.Equal(t, ChatWake, m.Kind)
		texts = append(texts, m.Text)
	}

	assert.Equal(t, []string{"event e1, 0 skipped", "event e2, 0 skipped", "event e6, 3 skipped"}, texts,
		"the Bot's main chat has one wake-up per event that woke it, the last saying what was skipped")

	got, err := w.s.GetBot(ctx, a.ID)
	require.NoError(t, err)
	assert.Equal(t, first.Chats[0], got.MainChat, "the wake-ups are in the Bot's main chat")

	require.NoError(t, w.s.ForgetMCPEvents(ctx, "docs"))

	cursors, err = w.s.MCPEventCursors(ctx, "docs", "b1")
	require.NoError(t, err)
	assert.Empty(t, cursors)
	assert.Equal(t, MCPEventWoke, deliver("e1", a.ID).Outcome, "a forgotten server's events start again")
}
