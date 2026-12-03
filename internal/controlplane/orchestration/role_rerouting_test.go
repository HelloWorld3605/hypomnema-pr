package orchestration

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Issue #1446: a Task that waits, and that no model answered in its current Conversation, takes the role routing as
// it is now each time it is placed, as 9router reads the combo for each request (src/sse/handlers/chat.js:110,
// 5ae63d2). One a model answered keeps its model, and takes its next model from the routing as it is now when that
// model's limit is used up and it may be handed off. Its entry is found in the new chain by what it is, not by its
// stored place (omp, retry-fallback-chains.ts findRetryFallbackCandidates, c1d4e56d48).

const (
	codexEntry    = "    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n"
	claudeEntry   = "    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
	deepseekEntry = "    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}\n"
	hy4Entry      = "    - {runtime: omp, provider: opencode-go, model: hy4-flash-free}\n"
	deepseekModel = "opencode-go/deepseek-v4.1-flash"
	hy4Model      = "opencode-go/hy4-flash-free"
	ompRoute      = "/v1/chat/completions"
)

// routeReviews is the owner applying a role routing whose reviewer chain is the entries, in order; the other roles
// keep the default's.
func (w *world) routeReviews(entries ...string) {
	w.t.Helper()
	const head, tail = "reviewer:\n  broad: &independent\n", "  narrow: *independent\n"
	source := testRouting
	start, end := strings.Index(source, head), strings.Index(source, tail)
	require.True(w.t, start >= 0 && end > start, "the default reviewer chain moved")
	require.NoError(w.t, w.s.Profiles().ApplyRoleRouting(w.t.Context(),
		source[:start+len(head)]+strings.Join(entries, "")+source[end:]))
}

// testRouting is the built-in mapping with the chains the routing tests were written against: the implementer's
// narrow kind runs Codex, then Opus (as until 2026-12-03), and the reviewer's chain ends with Hy4 flash Free (as until
// 2026-12-01), so a Task can be put on Codex or Hy4 without pinning its runtime. The built-in mapping's own chains are
// pinned by TestRoleMatrixRoutesKindsAndValidatesAtomically.
var testRouting = legacyChains(profilestore.DefaultRoleRouting)

func legacyChains(source string) string {
	const narrow = "  narrow:\n    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}\n" +
		"    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}\n"
	const old = "  narrow:\n    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
		"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
	const reviewer = "  narrow: *independent\n"
	if !strings.Contains(source, narrow) || !strings.Contains(source, reviewer) {
		panic("the default chains moved")
	}
	source = strings.Replace(source, narrow, old, 1)
	return strings.Replace(source, reviewer, hy4Entry+reviewer, 1)
}

// chainModels is the chain a Dispatch recorded, by model.
func (w *world) chainModels(dispatchID string) []string {
	w.t.Helper()
	var raw string
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		"SELECT role_chain FROM dispatches WHERE id = ?", dispatchID).Scan(&raw))
	var chain []profilestore.RoleEntry
	require.NoError(w.t, json.Unmarshal([]byte(raw), &chain))
	models := make([]string, 0, len(chain))
	for _, entry := range chain {
		models = append(models, entry.Model)
	}
	return models
}

func claudeAuthor(t *testing.T, w *world) Task {
	t.Helper()
	author := w.tasks(NewTask{Ref: "author", Runtime: "claude", Model: "claude-subscription/claude-opus-5-5",
		Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("done")))
	return author
}

// reviewWaitingOnDeepSeek is the live case of 2026-11-29: the review of a Claude author ran on DeepSeek, the last
// entry of its chain then, and met the gateway's own 429 before any model answered. Its not_before holds it until
// DeepSeek's key resets; Codex rests until codexUntil.
func reviewWaitingOnDeepSeek(t *testing.T, w *world) (Task, Dispatch) {
	t.Helper()
	review, deepseek, call := reviewHeldOnTheLastEntry(t, w, t0.Add(2*time.Hour), t0.Add(15*time.Hour))
	w.answered(deepseek.ID, "no_account", 0)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	require.NotNil(t, w.task(review.ID).NotBefore)
	w.advance(time.Minute)
	w.alive(w.node)
	require.Empty(t, w.schedule().Created)
	return review, deepseek
}

func (w *world) approveRequestOf(taskID, dispatchID, runID string) {
	w.t.Helper()
	ctx := w.t.Context()
	require.NoError(w.t, w.s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.InsertApproval(ctx, store.InsertApprovalParams{
			ID: "apr_" + taskID, Integration: "google", Label: "work", Action: "gmail.send", ActionName: "Send a mail",
			DispatchID: nullString(dispatchID), TaskID: nullString(taskID), RunID: nullString(runID),
			AskedBy: "worker", Title: "Send a mail", Payload: "{}", MatchHash: "h", Now: now,
		}); err != nil {
			return err
		}
		_, err := q.DecideApproval(ctx, store.DecideApprovalParams{
			ID: "apr_" + taskID, Status: "approved", Scope: nullString("once"),
			Now: sql.NullInt64{Int64: now, Valid: true},
		})
		return err
	}))
}

// Scenario: the live case. Two reviews ran on DeepSeek, the last entry then: one met the gateway's 429 with no answer
// and waits; the other still runs. Hy4 is added as the reviewer's last entry: the waiting review is placed there, in a
// new Conversation in its worktree, and records the new chain, while its DeepSeek Dispatch keeps the chain it ran
// with. The running review is not touched: it goes on and reports.
func TestAWaitingReviewIsPlacedOnAnEntryAddedToItsRole(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.routeReviews(codexEntry, claudeEntry, deepseekEntry)
	author := claudeAuthor(t, w)
	w.codexWaits(t0.Add(2 * time.Hour))
	reviews := w.tasks(
		NewTask{Ref: "held", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"},
		NewTask{Ref: "running", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"},
	)
	byTask := map[string]Dispatch{}
	for _, id := range w.schedule().Created {
		d := w.dispatchOf(id)
		require.Equal(t, deepseekModel, d.Model)
		byTask[d.TaskID] = d
	}
	held, running := byTask[reviews[0].ID], byTask[reviews[1].ID]
	heldCall, runningCall := w.begin(held.ID), w.begin(running.ID)
	w.gatewayCooling(ompRoute, deepseekModel, t0.Add(15*time.Hour))
	w.answered(held.ID, "no_account", 0)
	require.NoError(t, w.finish(heldCall, Outcome{Class: FailureRateLimited}))
	require.NotNil(t, w.task(reviews[0].ID).NotBefore)
	w.advance(time.Minute)
	w.alive(w.node)
	require.Empty(t, w.schedule().Created)

	w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	moved := w.dispatchOf(created[0])
	assert.Equal(t, reviews[0].ID, moved.TaskID)
	assert.Equal(t, hy4Model, moved.Model)
	require.NotNil(t, moved.ChainEntry)
	assert.Equal(t, 3, *moved.ChainEntry)
	assert.Equal(t, []string{"gpt-6.2-sol", "deepseek-v4.1-flash", "hy4-flash-free"}, w.chainModels(moved.ID))
	assert.Equal(t, []string{"gpt-6.2-sol", "deepseek-v4.1-flash"}, w.chainModels(held.ID))
	assert.NotEqual(t, held.ConversationID, moved.ConversationID)
	assert.Equal(t, w.conversation(held.ConversationID).Worktree, w.conversation(moved.ConversationID).Worktree)
	assert.Nil(t, w.task(reviews[0].ID).NotBefore)

	assert.Equal(t, DispatchRunning, w.dispatchOf(running.ID).Status)
	assert.Equal(t, 1, w.dispatchCount(reviews[1].ID))
	require.NoError(t, w.finish(runningCall, success("reviewed")))
	assert.Equal(t, 1, w.dispatchCount(reviews[1].ID))
}

// Scenario: three reviews wait on DeepSeek with no answer, and Hy4 is added. One asks Hy4 first; the others wait while
// it has no answer, as a stale wait lets one Task ask at a time (#1424, litellm's half-open breaker,
// litellm/rust/crates/circuit-breaker/src/breaker.rs:72-124). Hy4's first answer lets the rest go.
func TestManyWaitingReviewsAskANewEntryOneAtATime(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.routeReviews(codexEntry, claudeEntry, deepseekEntry)
	author := claudeAuthor(t, w)
	w.codexWaits(t0.Add(2 * time.Hour))
	for i := range 3 {
		w.tasks(NewTask{Ref: fmt.Sprint("review", i), Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})
	}
	created := w.schedule().Created
	require.Len(t, created, 3)
	var calls []NodeCall
	for _, id := range created {
		calls = append(calls, w.begin(id))
	}
	w.gatewayCooling(ompRoute, deepseekModel, t0.Add(15*time.Hour))
	for i, id := range created {
		w.answered(id, "no_account", 0)
		require.NoError(t, w.finish(calls[i], Outcome{Class: FailureRateLimited}))
	}
	w.advance(time.Minute)
	w.alive(w.node)
	require.Empty(t, w.schedule().Created)

	w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1, "one review asks the new entry")
	probe := w.dispatchOf(created[0])
	assert.Equal(t, hy4Model, probe.Model)
	w.begin(probe.ID)
	for range 3 {
		w.advance(time.Minute)
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created, "the others wait while it has no answer")
	}

	w.answered(probe.ID, "ok", 40)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 2, "Hy4 answered: the rest go")
	for _, id := range created {
		assert.Equal(t, hy4Model, w.dispatchOf(id).Model)
	}
}

// reviewWorkedOnDeepSeek is a review a DeepSeek model answered on the last entry of its chain. end says how its
// Dispatch ends: a rate limit after the answer, or another failure.
func reviewWorkedOnDeepSeek(t *testing.T, w *world, end FailureClass) (Task, Dispatch) {
	t.Helper()
	review, deepseek, call := reviewHeldOnTheLastEntry(t, w, t0.Add(2*time.Hour), t0.Add(15*time.Hour))
	w.answered(deepseek.ID, "ok", 120)
	if end == FailureRateLimited {
		w.answered(deepseek.ID, "no_account", 0)
	}
	require.NoError(t, w.finish(call, Outcome{Class: end}))
	return review, deepseek
}

// Scenario: a review a DeepSeek model answered keeps its model and Conversation when the routing changes, even once
// DeepSeek is out of the chain. When DeepSeek's limit is used up and it may be handed off, it goes to the entry the
// routing has now; with a request to a service approved for it, it waits for the reset.
func TestAReviewAModelAnsweredKeepsItsModelUntilItsLimitIsUsedUp(t *testing.T) {
	t.Parallel()
	t.Run("it stays on its model", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, deepseek := reviewWorkedOnDeepSeek(t, w, FailureWorkerError)
		_, err := w.db.ExecContext(t.Context(), "DELETE FROM gateway_model_cooling WHERE model = ?", deepseekModel)
		require.NoError(t, err, "DeepSeek's limit is not used up")
		w.routeReviews(hy4Entry, codexEntry, claudeEntry)
		var created []string
		for range 6 {
			w.advance(10 * time.Minute)
			w.alive(w.node)
			if created = w.schedule().Created; len(created) > 0 {
				break
			}
		}
		require.Len(t, created, 1)
		again := w.dispatchOf(created[0])
		assert.Equal(t, review.ID, again.TaskID)
		assert.Equal(t, deepseek.ConversationID, again.ConversationID)
		assert.Equal(t, deepseekModel, again.Model)
		require.NotNil(t, again.ChainEntry)
		assert.Equal(t, 2, *again.ChainEntry)
		assert.Equal(t, []string{"gpt-6.2-sol", "deepseek-v4.1-flash"}, w.chainModels(again.ID),
			"its model is not in the routing now: it records the chain it runs with")
	})
	t.Run("its limit used up, it goes to the new entry", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, deepseek := reviewWorkedOnDeepSeek(t, w, FailureRateLimited)
		require.NotNil(t, w.task(review.ID).NotBefore)
		w.advance(time.Minute)
		w.alive(w.node)
		require.Empty(t, w.schedule().Created)

		w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry)
		w.alive(w.node)
		created := w.schedule().Created
		require.Len(t, created, 1)
		backup := w.dispatchOf(created[0])
		assert.Equal(t, hy4Model, backup.Model)
		assert.True(t, backup.Handoff)
		assert.NotEqual(t, deepseek.ConversationID, backup.ConversationID)
		assert.Equal(t, w.conversation(deepseek.ConversationID).Worktree, w.conversation(backup.ConversationID).Worktree)
		assert.Nil(t, w.task(review.ID).NotBefore)
	})
	t.Run("it may not be handed off and waits", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, deepseek := reviewWorkedOnDeepSeek(t, w, FailureRateLimited)
		w.approveRequestOf(review.ID, deepseek.ID, review.RunID)
		held := w.task(review.ID).NotBefore
		require.NotNil(t, held)

		w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry)
		for range 3 {
			w.advance(10 * time.Minute)
			w.alive(w.node)
			assert.Empty(t, w.schedule().Created)
		}
		assert.Equal(t, held, w.task(review.ID).NotBefore)
	})
}

// Scenario: the rules that hold across a change of routing. A review never goes to its author's vendor, even when the
// new chain puts it first; a review pinned to a model stays on it; one ended by a safety refusal (#1413) stays
// blocked.
func TestARerouteKeepsTheAuthorsVendorPinsAndRefusals(t *testing.T) {
	t.Parallel()
	t.Run("the author's vendor", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, _ := reviewWaitingOnDeepSeek(t, w)
		w.routeReviews(claudeEntry, hy4Entry, deepseekEntry, codexEntry)
		w.alive(w.node)
		created := w.schedule().Created
		require.Len(t, created, 1)
		assert.Equal(t, hy4Model, w.dispatchOf(created[0]).Model)
		for range 3 {
			for _, id := range created {
				require.NotEqual(t, "claude", w.dispatchOf(id).Runtime)
				require.NoError(t, w.finish(w.begin(id), Outcome{Class: FailureRateLimited}))
			}
			w.advance(10 * time.Minute)
			w.alive(w.node)
			created = w.schedule().Created
		}
		for _, id := range created {
			assert.NotEqual(t, "claude", w.dispatchOf(id).Runtime)
		}
		assert.Positive(t, w.dispatchCount(review.ID))
	})
	t.Run("a pinned model", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		w.routeReviews(codexEntry, claudeEntry, deepseekEntry)
		author := claudeAuthor(t, w)
		review := w.tasks(NewTask{Ref: "pinned", Profile: "reviewer", ReviewOf: author.ID, Runtime: "omp",
			Model: deepseekModel,
			Spec:  "review"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		call := w.begin(created[0])
		w.gatewayCooling(ompRoute, deepseekModel, t0.Add(15*time.Hour))
		w.answered(created[0], "no_account", 0)
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))

		w.routeReviews(hy4Entry, codexEntry, claudeEntry, deepseekEntry)
		for range 3 {
			w.advance(10 * time.Minute)
			w.alive(w.node)
			assert.Empty(t, w.schedule().Created)
		}
		assert.Equal(t, 1, w.dispatchCount(review.ID))
	})
	t.Run("a safety refusal", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, deepseek, call := reviewHeldOnTheLastEntry(t, w, t0.Add(2*time.Hour), t0.Add(15*time.Hour))
		require.NoError(t, w.finish(call, Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: "refused"}}))
		require.Equal(t, TaskBlocked, w.task(review.ID).Status)

		w.routeReviews(hy4Entry, codexEntry, claudeEntry)
		for range 3 {
			w.advance(10 * time.Minute)
			w.alive(w.node)
			assert.Empty(t, w.schedule().Created)
		}
		assert.Equal(t, TaskBlocked, w.task(review.ID).Status)
		assert.Equal(t, 1, w.dispatchCount(review.ID))
		assert.Equal(t, deepseekModel, deepseek.Model)
	})
}

// Scenario: the entry a waiting review is on changes. Its entry is found in the new chain by what it is, never by its
// stored number, so an entry is neither run twice nor skipped. Removed, or of a model no longer offered, the review
// starts from the new chain's first entry (omp's findRetryFallbackCandidates returns the whole chain when the model is
// not in it). Moved, it records its new place. A model that answered the review is not handed it again. A role left
// with no entry for it leaves it waiting with the reason, not dropped.
func TestARemovedOrMovedEntryIsNeitherRunTwiceNorSkipped(t *testing.T) {
	t.Parallel()
	t.Run("removed", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, _ := reviewWaitingOnDeepSeek(t, w)
		w.routeReviews(hy4Entry, codexEntry, claudeEntry)
		w.alive(w.node)
		created := w.schedule().Created
		require.Len(t, created, 1)
		next := w.dispatchOf(created[0])
		assert.Equal(t, hy4Model, next.Model)
		require.NotNil(t, next.ChainEntry)
		assert.Equal(t, 1, *next.ChainEntry)
		assert.Equal(t, []string{"hy4-flash-free", "gpt-6.2-sol"}, w.chainModels(next.ID))
		assert.Nil(t, w.task(review.ID).NotBefore)
	})
	t.Run("moved", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, _ := reviewWaitingOnDeepSeek(t, w)
		w.routeReviews(deepseekEntry, claudeEntry, codexEntry)
		for w.clock.Now().Before(t0.Add(2 * time.Hour)) {
			w.alive(w.node)
			require.Empty(t, w.schedule().Created, "DeepSeek and Codex still rest")
			w.advance(20 * time.Minute)
		}
		w.alive(w.node)
		created := w.schedule().Created
		require.Len(t, created, 1)
		next := w.dispatchOf(created[0])
		assert.Equal(t, review.ID, next.TaskID)
		assert.Equal(t, codexModel, next.Model)
		require.NotNil(t, next.ChainEntry)
		assert.Equal(t, 2, *next.ChainEntry, "Codex is second now")
		assert.Equal(t, []string{"deepseek-v4.1-flash", "gpt-6.2-sol"}, w.chainModels(next.ID))
	})
	t.Run("moved after a model answered", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		author := claudeAuthor(t, w)
		review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, codexModel, first.Model)
		call := w.begin(first.ID)
		w.answered(first.ID, "ok", 50)
		w.codexWaits(t0.Add(time.Hour))
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
		created = w.schedule().Created
		require.Len(t, created, 1)
		second := w.dispatchOf(created[0])
		require.Equal(t, deepseekModel, second.Model)
		call = w.begin(second.ID)
		w.answered(second.ID, "ok", 50)

		w.advance(2 * time.Hour) // Codex rests no more.
		w.routeReviews(deepseekEntry, codexEntry, claudeEntry, hy4Entry)
		w.gatewayCooling(ompRoute, deepseekModel, t0.Add(15*time.Hour))
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
		w.alive(w.node)
		created = w.schedule().Created
		require.Len(t, created, 1)
		third := w.dispatchOf(created[0])
		assert.Equal(t, hy4Model, third.Model, "Codex, after DeepSeek now, answered the review already")
		assert.Equal(t, 3, w.dispatchCount(review.ID))
	})
	t.Run("its model no longer offered", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		review, _ := reviewWaitingOnDeepSeek(t, w)
		removed, err := w.s.Profiles().RemoveProviderModel(t.Context(), "opencode-go", "deepseek-v4.1-flash")
		require.NoError(t, err)
		require.True(t, removed)
		w.advance(2 * time.Hour) // Codex rests no more.
		w.alive(w.node)
		created := w.schedule().Created
		require.Len(t, created, 1)
		next := w.dispatchOf(created[0])
		assert.Equal(t, review.ID, next.TaskID)
		assert.Equal(t, codexModel, next.Model)
	})
	t.Run("no entry left", func(t *testing.T) {
		t.Parallel()
		// The reviewer's chain always keeps two vendors, so a review always has an entry; a Task the owner pinned to
		// a runtime is left with none when the routing drops that runtime's entries.
		w := roleWorld(t)
		task := w.tasks(NewTask{Ref: "explore", Profile: "explorer", Kind: "quick", Runtime: "omp", Spec: "look"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, deepseekModel, first.Model)
		call := w.begin(first.ID)
		w.gatewayCooling(ompRoute, deepseekModel, t0.Add(time.Hour))
		w.answered(first.ID, "no_account", 0)
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))

		const flash = "    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}\n" +
			"    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}\n" +
			"    - {runtime: omp, provider: opencode-go, model: glm-5.3-flash}\n"
		require.Contains(t, testRouting, flash)
		require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(testRouting,
			flash, "    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}\n"+
				"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n", 1)))
		w.advance(2 * time.Hour)
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created)
		assert.Equal(t, TaskReady, w.task(task.ID).Status)
		assert.Contains(t, w.task(task.ID).WaitingReason, "no entry")

		require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), testRouting))
		w.alive(w.node)
		created = w.schedule().Created
		require.Len(t, created, 1)
		assert.Equal(t, deepseekModel, w.dispatchOf(created[0]).Model)
	})
}

// Scenario (review round 1 of #1483): a request to a service was approved for a review that waits on DeepSeek with
// no answer. Whatever the routing does to its entry (removed, moved, of a model no longer offered, an entry added
// after it, or no entry left for a runtime-pinned Task), the Task is not moved: what its worker did outside the
// worktree could be done twice (mayHandOff). It stays held on its entry, as before the routing changed.
func TestAnApprovedRequestKeepsAWaitingTaskWhereItIs(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name  string
		apply func(w *world)
	}{
		{"removed", func(w *world) { w.routeReviews(hy4Entry, codexEntry, claudeEntry) }},
		{"moved", func(w *world) { w.routeReviews(deepseekEntry, claudeEntry, codexEntry) }},
		{"an entry added after it", func(w *world) {
			w.routeReviews(codexEntry, claudeEntry, deepseekEntry, hy4Entry)
		}},
		{"its model no longer offered", func(w *world) {
			removed, err := w.s.Profiles().RemoveProviderModel(w.t.Context(), "opencode-go", "deepseek-v4.1-flash")
			require.NoError(w.t, err)
			require.True(w.t, removed)
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			w := roleWorld(t)
			review, deepseek := reviewWaitingOnDeepSeek(t, w)
			w.approveRequestOf(review.ID, deepseek.ID, review.RunID)
			held := w.task(review.ID).NotBefore
			require.NotNil(t, held)

			change.apply(w)
			for range 4 {
				w.alive(w.node)
				assert.Empty(t, w.schedule().Created)
				w.advance(40 * time.Minute) // past Codex's rest at the end
			}
			assert.Equal(t, 1, w.dispatchCount(review.ID))
			assert.Equal(t, held, w.task(review.ID).NotBefore)
		})
	}
	t.Run("no entry left", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		task := w.tasks(NewTask{Ref: "explore", Profile: "explorer", Kind: "quick", Runtime: "omp", Spec: "look"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		call := w.begin(first.ID)
		w.approveRequestOf(task.ID, first.ID, task.RunID)
		w.gatewayCooling(ompRoute, deepseekModel, t0.Add(time.Hour))
		w.answered(first.ID, "no_account", 0)
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
		require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(testRouting,
			"    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}\n"+
				"    - {runtime: omp, provider: opencode-go, model: glm-5.3-flash}\n",
			"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n", 1)))
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created)
		assert.NotContains(t, w.task(task.ID).WaitingReason, "no entry", "it keeps its entry")
		w.advance(2 * time.Hour)
		w.alive(w.node)
		created = w.schedule().Created
		require.Len(t, created, 1, "its own entry, once its reset passed")
		again := w.dispatchOf(created[0])
		assert.Equal(t, deepseekModel, again.Model)
		assert.Equal(t, first.ConversationID, again.ConversationID)
	})
}
