package orchestration

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1772, decision 20): a server's events wake the Bot of the binding they are delivered to, each
// event once, in the main chat it has. The same event delivered again, as a server's retry or a replay after a
// restart does, wakes nobody and keeps nothing more. Past the limit within the window an event is kept but wakes
// nobody, and the next that wakes says how many were skipped. A Bot without a main chat, or one that is gone, is
// woken in none, and no chat is made for it (review round 1 of #1905). Forgetting the binding, or the server,
// forgets its subscriptions and deliveries; a subscription without replay is kept by name all the same.
func TestAnMCPEventWakesItsBotOnceWithinTheLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	a, err := w.s.PutBot(ctx, Bot{Name: "Docs"})
	require.NoError(t, err)

	chat, _, err := w.s.OpenMainChat(ctx, a.ID, "", "Docs", ChatModel{})
	require.NoError(t, err)

	fresh, err := w.s.PutBot(ctx, Bot{Name: "Fresh"})
	require.NoError(t, err)

	cursor := "c1"
	deliver := func(bot, id string) MCPEventResult {
		t.Helper()

		got, err := w.s.DeliverMCPEvent(ctx, MCPEventDelivery{
			Label: "docs", Binding: "b-" + bot, Bot: bot, Name: "page.changed", EventID: id, Cursor: &cursor,
			Text:  func(skipped int) string { return fmt.Sprintf("event %s, %d skipped", id, skipped) },
			Limit: 2, Window: time.Hour, Keep: 24 * time.Hour,
		})
		require.NoError(t, err)

		return got
	}

	first := deliver(a.ID, "e1")
	assert.Equal(t, MCPEventWoke, first.Outcome)
	assert.Equal(t, chat.ID, first.Chat)

	assert.Equal(t, MCPEventDuplicate, deliver(a.ID, "e1").Outcome, "the same event wakes nobody again")

	subs, err := w.s.MCPEventSubscriptions(ctx, "b-"+a.ID)
	require.NoError(t, err)
	require.Contains(t, subs, "page.changed")
	assert.Equal(t, "c1", *subs["page.changed"], "the cursor is kept with the event")

	assert.Equal(t, MCPEventWoke, deliver(a.ID, "e2").Outcome)
	assert.Equal(t, MCPEventRateLimited, deliver(a.ID, "e3").Outcome, "the third within the hour is over the limit")
	assert.Equal(t, MCPEventRateLimited, deliver(a.ID, "e4").Outcome)
	assert.Equal(t, MCPEventDuplicate, deliver(a.ID, "e3").Outcome, "a skipped event is kept as well")

	assert.Equal(t, MCPEventNoChat, deliver(fresh.ID, "e1").Outcome)
	assert.Equal(t, MCPEventNoChat, deliver("bot_gone", "e1").Outcome)

	got, err := w.s.GetBot(ctx, fresh.ID)
	require.NoError(t, err)
	assert.Empty(t, got.MainChat, "an event makes no chat")

	chats, err := w.s.ListChats(ctx, fresh.ID, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, chats)

	w.clock.now = w.clock.now.Add(time.Hour + time.Minute)
	assert.Equal(t, MCPEventWoke, deliver(a.ID, "e6").Outcome, "the window has passed")

	waiting, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)

	var texts []string
	for _, m := range waiting {
		assert.Equal(t, ChatWake, m.Kind)
		texts = append(texts, m.Text)
	}

	assert.Equal(t, []string{"event e1, 0 skipped", "event e2, 0 skipped", "event e6, 2 skipped"}, texts,
		"the Bot's main chat has one wake-up per event that woke it, the last saying what was skipped")

	require.NoError(t, w.s.SetMCPEventSubscription(ctx, "docs", "b-x", "emit.only", nil))

	subs, err = w.s.MCPEventSubscriptions(ctx, "b-x")
	require.NoError(t, err)
	require.Contains(t, subs, "emit.only", "a subscription without replay is kept by its name")
	assert.Nil(t, subs["emit.only"])

	require.NoError(t, w.s.ForgetMCPEventBinding(ctx, "b-"+a.ID))
	assert.Equal(t, MCPEventWoke, deliver(a.ID, "e1").Outcome, "a forgotten binding's events start again")

	require.NoError(t, w.s.ForgetMCPEvents(ctx, "docs"))

	subs, err = w.s.MCPEventSubscriptions(ctx, "b-x")
	require.NoError(t, err)
	assert.Empty(t, subs)
}
