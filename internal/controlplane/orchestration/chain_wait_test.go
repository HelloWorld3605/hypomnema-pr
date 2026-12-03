package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// A Task whose whole chain rests says until when each entry rests, its first entry's line first as before (issue
// #1424); once the second entry is free it is placed there and says no wait.
func TestATaskWaitingOnItsChainSaysWhenEachEntryRests(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	first, second := t0.Add(time.Hour), t0.Add(30*time.Minute)
	w.gatewayCooling("/v1/responses", "codex-subscription/gpt-6.2-sol", first)
	w.gatewayCooling("/v1/messages", "claude-subscription/claude-opus-5-5", second)
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "work"})[0]

	require.Empty(t, w.schedule().Created)
	assert.Equal(t, "no account free for codex-subscription/gpt-6.2-sol until "+first.Format(time.RFC3339)+"\n"+
		"claude-subscription/claude-opus-5-5: no account free until "+second.Format(time.RFC3339),
		w.task(task.ID).WaitingReason)

	w.advance(31 * time.Minute)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	placed := w.dispatchOf(created[0])
	assert.Equal(t, "claude-subscription/claude-opus-5-5", placed.Model)
	require.NotNil(t, placed.ChainEntry)
	assert.Equal(t, 2, *placed.ChainEntry)
	assert.Empty(t, w.task(task.ID).WaitingReason)
}

// A review waiting on its chain says which entry the reviewer rule left out: the author's vendor (issue #1424).
func TestAReviewWaitingOnItsChainSaysTheAuthorsVendorWasSkipped(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
		"    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}\n"+
			"    - {runtime: omp, provider: opencode-go, model: hy4-flash-free}\n", "", 1)))
	author := w.tasks(NewTask{Ref: "author", Runtime: "claude", Model: "claude-subscription/claude-opus-5-5",
		Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("done")))
	reset := t0.Add(time.Hour)
	w.gatewayCooling("/v1/responses", "codex-subscription/gpt-6.2-sol", reset)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]

	require.Empty(t, w.schedule().Created)
	assert.Equal(t, "no account free for codex-subscription/gpt-6.2-sol until "+reset.Format(time.RFC3339)+"\n"+
		"claude-subscription/claude-opus-5-5: skipped, the same vendor as the author (anthropic)",
		w.task(review.ID).WaitingReason)
}

// Review of PR #1771: Codex meets its limit under way, with no wait stored for its model, and Claude rests. The Task
// keeps its accounts_cooling line and says when Codex is tried again, the time the scheduler holds it to (a minute,
// RateLimitCooldown, as the gateway knows no reset), as well as when Claude rests until.
func TestReview1771DefaultCodexStreamWaitShowsBothDeadlines(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	claude := t0.Add(2 * time.Hour)
	w.gatewayCooling("/v1/messages", "claude-subscription/claude-opus-5-5", claude)
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", first.Model)
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureRateLimited}))
	codex := t0.Add(RateLimitCooldown)

	w.alive(w.node)
	require.Empty(t, w.schedule().Created)
	assert.Equal(t, "accounts_cooling\n"+
		"codex-subscription/gpt-6.2-sol: tried again at "+codex.Format(time.RFC3339)+"\n"+
		"claude-subscription/claude-opus-5-5: no account free until "+claude.Format(time.RFC3339),
		w.task(task.ID).WaitingReason)
}

// Review of PR #1771: a Task held on Claude says that Codex, before it in its chain, rests; once the routing drops
// Codex, the Task no longer names it.
func TestReview1771ClearsReasonForRemovedEarlierEntry(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	codex := t0.Add(2 * time.Hour)
	w.gatewayCooling("/v1/responses", "codex-subscription/gpt-6.2-sol", codex)
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	onClaude := w.dispatchOf(created[0])
	require.Equal(t, "claude-subscription/claude-opus-5-5", onClaude.Model)
	require.NoError(t, w.finish(w.begin(onClaude.ID), Outcome{Class: FailureRateLimited}))
	claude := t0.Add(RateLimitCooldown)

	w.alive(w.node)
	require.Empty(t, w.schedule().Created)
	reason := w.task(task.ID).WaitingReason
	assert.Contains(t, reason, "codex-subscription/gpt-6.2-sol: no account free until "+codex.Format(time.RFC3339))

	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
		"  narrow:\n    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n", "  narrow:\n", 1)))
	w.alive(w.node)
	require.Empty(t, w.schedule().Created)
	first, _, _ := strings.Cut(reason, "\n")
	assert.Equal(t, first+"\nclaude-subscription/claude-opus-5-5: tried again at "+claude.Format(time.RFC3339),
		w.task(task.ID).WaitingReason)
}

// Review of PR #1771, round 2: a Task held after a rate limit on Opus is moved by the routing to Sonnet, just added,
// whose first request from another Task has no answer yet. The scheduler holds it no more for Opus's not_before
// (heldByRateLimit says stale), so Sonnet's line does not carry that time.
func TestReview1771AMovedTaskDoesNotTakeItsOldEntrysRetryTime(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	opus := "    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
	codex := "    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n"
	sonnet := "    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}\n"
	broad := "  broad: &opus_first\n" + opus + codex
	require.Contains(t, profilestore.DefaultRoleRouting, broad)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
		broad, "  broad: &opus_first\n"+opus, 1)))
	task := w.tasks(NewTask{Ref: "role", Kind: "broad", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	onOpus := w.dispatchOf(created[0])
	require.Equal(t, "claude-subscription/claude-opus-5-5", onOpus.Model)
	require.NoError(t, w.finish(w.begin(onOpus.ID), Outcome{Class: FailureRateLimited}))
	require.True(t, w.task(task.ID).NotBefore != nil, "Opus's rate limit holds it")

	// Another Task asks Sonnet first, and has no answer yet.
	w.tasks(NewTask{Ref: "quick", Kind: "quick", Spec: "other"})
	created = w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, "claude-subscription/claude-sonnet-5-5", w.dispatchOf(created[0]).Model)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
		broad, "  broad: &opus_first\n"+sonnet, 1)))

	w.alive(w.node)
	require.Empty(t, w.schedule().Created, "it waits for Sonnet's first answer, as before")
	assert.Equal(t, ReasonAccountsCooling, w.task(task.ID).WaitingReason)
}
