package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #1480: the tests of going back up the reviewer chain in account_freed_test.go pin the chain of v0.9.148
// (DeepSeek last). These two run on the default chain of role_routing.yaml as it is, Hy4 last, so a later change to
// that chain cannot silently break "back up the chain".

// reviewHeldOnTheDefaultChainsLastEntry is a review of a Claude author whose first Dispatch went to the last entry of
// the default chain: Codex and DeepSeek rest, the author's own vendor is left out of its chain.
func reviewHeldOnTheDefaultChainsLastEntry(
	t *testing.T, w *world, codexUntil, goUntil time.Time,
) (Task, Dispatch, NodeCall) {
	t.Helper()
	author := w.tasks(NewTask{Ref: "author", Runtime: "claude", Model: "claude-subscription/claude-opus-5-5",
		Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("done")))
	w.codexWaits(codexUntil)
	w.gatewayCooling(ompRoute, deepseekModel, goUntil)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
	created = w.schedule().Created
	require.Len(t, created, 1)
	hy4 := w.dispatchOf(created[0])
	require.Equal(t, hy4Model, hy4.Model)
	require.NotNil(t, hy4.ChainEntry)
	require.Equal(t, 3, *hy4.ChainEntry, "Hy4 is the last entry of the default chain")
	call := w.begin(hy4.ID)
	w.gatewayCooling(ompRoute, hy4Model, goUntil)
	return review, hy4, call
}

// Scenario: Hy4's gateway 429 before any model answered goes back to Codex once it is free, in a new Conversation in
// the same worktree, without waiting for Hy4's reset.
func TestAReviewHeldOnHy4GoesBackToCodexWhenItIsFree(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	codexUntil, goUntil := t0.Add(2*time.Hour), t0.Add(15*time.Hour)
	review, hy4, call := reviewHeldOnTheDefaultChainsLastEntry(t, w, codexUntil, goUntil)
	w.answered(hy4.ID, "no_account", 0)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	require.NotNil(t, w.task(review.ID).NotBefore)

	for range 4 {
		w.advance(25 * time.Minute)
		w.alive(w.node)
		require.Empty(t, w.schedule().Created, "Codex, DeepSeek and Hy4 still rest")
	}
	w.advance(codexUntil.Sub(w.clock.Now()) + time.Second)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	back := w.dispatchOf(created[0])
	assert.Equal(t, codexModel, back.Model)
	require.NotNil(t, back.ChainEntry)
	assert.Equal(t, 1, *back.ChainEntry)
	assert.NotEqual(t, hy4.ConversationID, back.ConversationID)
	assert.Equal(t, w.conversation(hy4.ConversationID).Worktree, w.conversation(back.ConversationID).Worktree)
	assert.Nil(t, w.task(review.ID).NotBefore)
}

// Scenario: Hy4 answered before the 429. That Conversation was worked on: it stays on Hy4 after the reset, although
// Codex is free.
func TestAReviewThatWorkedOnHy4StaysThere(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	codexUntil, goUntil := t0.Add(2*time.Hour), t0.Add(15*time.Hour)
	review, hy4, call := reviewHeldOnTheDefaultChainsLastEntry(t, w, codexUntil, goUntil)
	w.answered(hy4.ID, "ok", 120)
	w.answered(hy4.ID, "no_account", 0)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))

	w.advance(codexUntil.Sub(w.clock.Now()) + time.Second)
	for w.clock.Now().Before(goUntil) {
		w.alive(w.node)
		require.Empty(t, w.schedule().Created)
		w.advance(time.Hour)
	}
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	again := w.dispatchOf(created[0])
	assert.Equal(t, hy4.ConversationID, again.ConversationID)
	assert.Equal(t, hy4Model, again.Model)
	assert.Equal(t, 2, w.dispatchCount(review.ID))
}
