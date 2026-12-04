package orchestration

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1772, decision 20): a server's event wakes each Bot given it once, in the main chat it has. The
// same event delivered again, as a server's retry or a replay after a restart does, wakes nobody. Past the limit
// within the window an event is kept for that Bot but does not wake it, and its next wake-up says how many were
// skipped; another Bot's window is its own. A Bot without a main chat, or one that is gone, is given nothing and no
// chat is made (review round 1 of #1905). The window is kept by the server and the Bot: forgetting the server's
// subscriptions keeps it (review round 2). A subscription without replay is kept by name.
func TestAnMCPEventWakesEachBotOnceWithinItsLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	docs, err := w.s.PutBot(ctx, Bot{Name: "Docs"})
	require.NoError(t, err)

	chat, _, err := w.s.OpenMainChat(ctx, docs.ID, "", "Docs", ChatModel{})
	require.NoError(t, err)

	ops, err := w.s.PutBot(ctx, Bot{Name: "Ops"})
	require.NoError(t, err)

	opsChat, _, err := w.s.OpenMainChat(ctx, ops.ID, "", "Ops", ChatModel{})
	require.NoError(t, err)

	fresh, err := w.s.PutBot(ctx, Bot{Name: "Fresh"})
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

	first := deliver("e1", docs.ID, fresh.ID, "bot_gone")
	assert.Equal(t, []string{docs.ID}, first.Woke)
	assert.Equal(t, []string{chat.ID}, first.Chats)
	assert.Equal(t, []string{fresh.ID, "bot_gone"}, first.NoChat)

	got, err := w.s.GetBot(ctx, fresh.ID)
	require.NoError(t, err)
	assert.Empty(t, got.MainChat, "an event makes no chat")

	chats, err := w.s.ListChats(ctx, fresh.ID, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, chats)

	again := deliver("e1", docs.ID, ops.ID)
	assert.Equal(t, []string{docs.ID}, again.Duplicate, "the same event wakes Docs no more")
	assert.Equal(t, []string{ops.ID}, again.Woke, "Ops, given the server since, is woken by it")

	subs, err := w.s.MCPEventSubscriptions(ctx, "docs")
	require.NoError(t, err)
	require.Len(t, subs, 1)
	assert.Equal(t, MCPEventSubscription{Binding: "b1", Name: "page.changed", Cursor: &cursor}, subs[0])

	assert.Equal(t, []string{docs.ID}, deliver("e2", docs.ID).Woke)
	assert.Equal(t, []string{docs.ID}, deliver("e3", docs.ID).RateLimited, "the third within the hour")

	require.NoError(t, w.s.ForgetMCPEvents(ctx, "docs"))

	subs, err = w.s.MCPEventSubscriptions(ctx, "docs")
	require.NoError(t, err)
	assert.Empty(t, subs)

	limited := deliver("e4", docs.ID, ops.ID)
	assert.Equal(t, []string{docs.ID}, limited.RateLimited, "Docs' window outlives the subscriptions")
	assert.Equal(t, []string{ops.ID}, limited.Woke, "Ops' window is its own")

	w.clock.now = w.clock.now.Add(time.Hour + time.Minute)
	assert.Equal(t, []string{docs.ID}, deliver("e6", docs.ID).Woke, "the window has passed")

	var texts []string

	waiting, err := w.s.Undelivered(ctx, chat.ID)
	require.NoError(t, err)

	for _, m := range waiting {
		assert.Equal(t, ChatWake, m.Kind)
		texts = append(texts, m.Text)
	}

	assert.Equal(t, []string{"event e1, 0 skipped", "event e2, 0 skipped", "event e6, 2 skipped"}, texts)

	opsWaiting, err := w.s.Undelivered(ctx, opsChat.ID)
	require.NoError(t, err)
	assert.Len(t, opsWaiting, 2)

	require.NoError(t, w.s.SetMCPEventSubscription(ctx, "docs", "b1", "emit.only", nil))

	subs, err = w.s.MCPEventSubscriptions(ctx, "docs")
	require.NoError(t, err)
	require.Len(t, subs, 2, "the later deliveries kept page.changed's cursor again")
	assert.Equal(t, MCPEventSubscription{Binding: "b1", Name: "emit.only"}, subs[0],
		"a subscription without replay is kept by its name")
}
