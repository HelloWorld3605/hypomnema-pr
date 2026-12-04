package orchestration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Issue #1424, problem 1: a wait stored for a model (the gateway's gateway_model_cooling, a rate-limited Dispatch's
// resets_at, the Task's not_before) says every account that could serve it rested when it was written. An account
// that becomes able to serve after that (added, signed in again, enabled, its rest ended early) makes it stale, as
// 9router works out the earliest wait only from the connections there are now (src/sse/services/auth.js:87-125).

// codexWaits is the gateway writing, now, that no Codex account serves the model until until; a later write
// replaces it, as the gateway's RecordModelCooling does.
func (w *world) codexWaits(until time.Time) {
	w.t.Helper()
	_, err := w.db.ExecContext(w.t.Context(), `INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at)
		VALUES ('/v1/responses', ?, ?, ?)
		ON CONFLICT (route, model) DO UPDATE SET observed_at = excluded.observed_at, resets_at = excluded.resets_at`,
		codexModel, w.clock.Now().UnixMilli(), until.UnixMilli())
	require.NoError(w.t, err)
}

// signIn is a Codex sign-in on the control plane: a new account, or the same one again for the same id.
func (w *world) signIn(runtime, label string) string {
	w.t.Helper()
	a, err := w.s.SaveAccountLogin(w.t.Context(), AccountLogin{Runtime: runtime, ExternalID: label, Label: label},
		func(id string) string { return "vault:" + id })
	require.NoError(w.t, err)
	return a.ID
}

// answered records what the gateway answered one request of a Dispatch: outcome "no_account" is its own 429 before
// any model answered, "ok" a model's answer.
func (w *world) answered(dispatchID, outcome string, completion int) {
	w.t.Helper()
	key := "key_" + dispatchID + "_" + outcome
	_, err := w.db.ExecContext(w.t.Context(), `
		INSERT INTO gateway_keys (id, name, key_hash, models, created_at, dispatch_id)
		VALUES (?1, ?1, ?1, '["*"]', ?2, ?3);
		INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		    completion_tokens, duration_ms, created_at)
		VALUES (?1, ?1, 'model', 'provider', 'model', 1, 1, ?4, CASE ?4 WHEN 'ok' THEN 200 ELSE 429 END, ?5, 10, ?2);`,
		key, w.clock.Now().UnixMilli(), dispatchID, outcome, completion)
	require.NoError(w.t, err)
}

func (w *world) dispatchCount(taskID string) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		"SELECT count(*) FROM dispatches WHERE task_id = ?", taskID).Scan(&n))
	return n
}

// Scenario: every Codex account rests and a Task waits for gpt-6.2-sol until the stored time. An account that can
// serve it is added, signed in again, enabled, or its rest ends early: the Task is placed at the next pass. Before
// the event, the same account changed nothing.
func TestAnAccountThatCanServeEndsTheWaitOfItsModel(t *testing.T) {
	t.Parallel()
	for _, event := range []struct {
		name   string
		before func(w *world) string
		act    func(w *world, id string)
	}{
		{"added", func(*world) string { return "" }, func(w *world, _ string) { w.signIn("codex", "new") }},
		{"signed in again", func(w *world) string { return w.signIn("codex", "again") },
			func(w *world, id string) { require.Equal(w.t, id, w.signIn("codex", "again")) }},
		{"enabled", func(w *world) string {
			id := w.signIn("codex", "off")
			require.NoError(w.t, w.s.DisableAccount(w.t.Context(), id))
			return id
		}, func(w *world, id string) { require.NoError(w.t, w.s.EnableAccount(w.t.Context(), id)) }},
		{"rest ended early", func(w *world) string {
			id := w.signIn("codex", "asked")
			_, err := w.s.MarkAccountVerification(w.t.Context(), id, 0, "https://verify", "verify", time.Hour)
			require.NoError(w.t, err)
			return id
		}, func(w *world, id string) {
			cleared, err := w.s.ClearAccountVerification(w.t.Context(), id, 0)
			require.NoError(w.t, err)
			require.True(w.t, cleared)
		}},
	} {
		t.Run(event.name, func(t *testing.T) {
			t.Parallel()
			w := roleWorld(t)
			id := event.before(w)
			w.advance(time.Second)
			w.codexWaits(t0.Add(2 * time.Hour))
			task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})[0]
			require.Empty(t, w.schedule().Created)
			w.advance(time.Minute)
			w.alive(w.node)
			require.Empty(t, w.schedule().Created, "nothing changed since the wait was written")

			event.act(w, id)
			w.alive(w.node)
			created := w.schedule().Created
			require.Len(t, created, 1)
			assert.Equal(t, task.ID, w.dispatchOf(created[0]).TaskID)
			assert.Equal(t, codexModel, w.dispatchOf(created[0]).Model)
		})
	}
}

// Scenario: a Task pinned to Codex ran and met the gateway's 429. All three stored waits hold it: the gateway's time
// for the model, the Dispatch's resets_at and the Task's not_before. A Codex account added then ends all three: the
// Task continues its Conversation at once.
func TestAnAddedAccountEndsEveryStoredWaitOfARateLimitedTask(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	reset := t0.Add(2 * time.Hour)
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	call := w.begin(first.ID)
	w.codexWaits(reset)
	w.answered(first.ID, "no_account", 0)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	require.NotNil(t, w.task(task.ID).NotBefore)
	assert.Equal(t, reset, *w.task(task.ID).NotBefore)
	row, err := w.s.read().GetDispatch(t.Context(), first.ID)
	require.NoError(t, err)
	assert.Equal(t, reset.UnixMilli(), row.ResetsAt.Int64)

	w.advance(time.Minute)
	w.alive(w.node)
	require.Empty(t, w.schedule().Created)

	w.signIn("codex", "new")
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	again := w.dispatchOf(created[0])
	assert.Equal(t, first.ConversationID, again.ConversationID)
	assert.Nil(t, w.task(task.ID).NotBefore)
}

// Scenario: a Task of a profile without fallbacks runs on Codex through the gateway, and its not_before alone holds
// it after the gateway's 429 (no time was stored for the model). An account signed in again ends it.
func TestASignInEndsTheNotBeforeOfAGatewayRateLimit(t *testing.T) {
	t.Parallel()
	w := newSchedWorld(t)
	w.gatewayAccount("codex")
	_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "", "name: coder\ndescription: codex\nruntime: codex\n"+
		"model: {provider: codex-subscription, name: gpt-6.1-sol}\n")
	require.NoError(t, err)
	both := w.addNode("node_codex", 4, "codex")
	require.NoError(t, w.s.DrainNode(t.Context(), w.node.ID))
	task := w.tasks(NewTask{Ref: "c", Profile: "coder", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureRateLimited}))
	require.NotNil(t, w.task(task.ID).NotBefore)

	w.advance(10 * time.Second)
	w.alive(both)
	require.Empty(t, w.schedule().Created)
	w.signIn("codex", "again")
	w.alive(both)
	assert.Len(t, w.schedule().Created, 1)
}

// Scenario: the account that comes is no help. It rests itself, it is of another runtime, or the Task waits a
// back-off after a failure rather than a rate limit: the Task still waits, and no Dispatch is made.
func TestAnAccountThatCannotServeLeavesTheWait(t *testing.T) {
	t.Parallel()
	t.Run("the new account rests", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		w.codexWaits(t0.Add(2 * time.Hour))
		task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})[0]
		require.Empty(t, w.schedule().Created)
		w.advance(time.Minute)
		id := w.signIn("codex", "tired")
		require.NoError(t, w.s.CoolAccount(t.Context(), "codex", id, t0.Add(3*time.Hour), CoolingRateLimit, "used"))
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created)
		assert.Equal(t, gatewayCoolingReason(codexModel, t0.Add(2*time.Hour).UnixMilli()), w.task(task.ID).WaitingReason)
	})
	t.Run("another runtime's account", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		w.codexWaits(t0.Add(2 * time.Hour))
		w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})
		require.Empty(t, w.schedule().Created)
		w.advance(time.Minute)
		w.signIn("claude", "other")
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created)
	})
	t.Run("a back-off after a failure", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureWorkerError}))
		held := w.task(task.ID).NotBefore
		require.NotNil(t, held)
		w.advance(time.Second)
		w.signIn("codex", "new")
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created)
		assert.Equal(t, held, w.task(task.ID).NotBefore)
	})
}

// Scenario: three Tasks wait for gpt-6.2-sol and a Codex account is added that the gateway then finds cannot serve
// it (its list lacks the model, or it needs signing in, which only the gateway sees). One Task goes to ask; the
// others wait while it has no answer, and wait on when the gateway writes its 429 again. With a second account
// that serves, the one Task's answer lets the others go. At most one Dispatch of the model is out with no answer
// (litellm's half-open breaker admits one probe: litellm/rust/crates/circuit-breaker/src/breaker.rs:72-124 at
// 5e1ad1b).
func TestAddedAccountsLetOneTaskAskAtATime(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.codexWaits(t0.Add(2 * time.Hour))
	var tasks []Task
	for i := range 3 {
		tasks = append(tasks, w.tasks(NewTask{Ref: fmt.Sprint("role", i), Kind: "narrow", Runtime: "codex",
			Spec: "work"})[0])
	}
	require.Empty(t, w.schedule().Created)
	w.advance(time.Minute)

	w.signIn("codex", "no-model")
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1, "one Task asks")
	probe := w.dispatchOf(created[0])
	w.advance(time.Second)
	w.alive(w.node)
	assert.Empty(t, w.schedule().Created, "the others wait while it has no answer")

	call := w.begin(probe.ID)
	w.advance(time.Second)
	w.codexWaits(t0.Add(2 * time.Hour))
	w.answered(probe.ID, "no_account", 0)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	for range 3 {
		w.advance(time.Minute)
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created, "the gateway's new 429 holds them all again")
	}
	for _, task := range tasks {
		want := 0
		if task.ID == probe.TaskID {
			want = 1
		}
		assert.Equal(t, want, w.dispatchCount(task.ID))
	}

	w.signIn("codex", "serves")
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	w.begin(second.ID)
	w.advance(time.Second)
	w.alive(w.node)
	assert.Empty(t, w.schedule().Created)
	w.answered(second.ID, "ok", 40)
	w.alive(w.node)
	assert.Len(t, w.schedule().Created, 2, "a model answered: the rest go")
}

// reviewHeldOnTheLastEntry is the live case of 2026-11-29: a review of a Claude author runs down [Codex gpt-6.2-sol,
// DeepSeek]. It met Codex's wait, went to DeepSeek, and DeepSeek's Go key answered with the gateway's own 429 until
// its reset: the review is held on DeepSeek's entry by its not_before.
func reviewHeldOnTheLastEntry(t *testing.T, w *world, codexUntil, goUntil time.Time) (Task, Dispatch, NodeCall) {
	t.Helper()
	// The reviewer chain as it was live (v0.9.148): DeepSeek last. Main's default has gained entries since (Hy4 flash
	// Free, #1437), which would hand DeepSeek's 429 off rather than hold the review by its not_before.
	const hy4 = "    - {runtime: omp, provider: opencode-go, model: hy4-flash-free}\n"
	require.Contains(t, profilestore.DefaultRoleRouting, hy4)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(),
		strings.Replace(profilestore.DefaultRoleRouting, hy4, "", 1)))
	author := w.tasks(NewTask{Ref: "author", Runtime: "claude", Model: "claude-subscription/claude-opus-5-5",
		Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("done")))
	w.codexWaits(codexUntil)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
	created = w.schedule().Created
	require.Len(t, created, 1)
	deepseek := w.dispatchOf(created[0])
	require.Equal(t, "opencode-go/deepseek-v4.1-flash", deepseek.Model)
	require.NotNil(t, deepseek.ChainEntry)
	require.Equal(t, 2, *deepseek.ChainEntry)
	call := w.begin(deepseek.ID)
	_, err := w.db.ExecContext(t.Context(), `INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at)
		VALUES ('/v1/chat/completions', ?, ?, ?)`, deepseek.Model, w.clock.Now().UnixMilli(), goUntil.UnixMilli())
	require.NoError(t, err)
	return review, deepseek, call
}

// Scenario: the live case. While Codex still rests, nothing runs, DeepSeek's entry included. Once Codex is free the
// review goes back to it, in a new Conversation in the same worktree, without waiting for DeepSeek's reset: its
// DeepSeek attempt ended in the gateway's 429 before any model answered.
func TestAReviewHeldOnDeepSeekGoesBackToCodexWhenItIsFree(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	codexUntil, goUntil := t0.Add(2*time.Hour), t0.Add(15*time.Hour)
	review, deepseek, call := reviewHeldOnTheLastEntry(t, w, codexUntil, goUntil)
	w.answered(deepseek.ID, "no_account", 0)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	require.NotNil(t, w.task(review.ID).NotBefore)
	require.Equal(t, goUntil, *w.task(review.ID).NotBefore)

	for range 4 {
		w.advance(25 * time.Minute)
		w.alive(w.node)
		require.Empty(t, w.schedule().Created, "Codex still rests and DeepSeek's key too")
	}
	w.advance(codexUntil.Sub(w.clock.Now()) + time.Second)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	back := w.dispatchOf(created[0])
	assert.Equal(t, codexModel, back.Model)
	require.NotNil(t, back.ChainEntry)
	assert.Equal(t, 1, *back.ChainEntry)
	assert.NotEqual(t, deepseek.ConversationID, back.ConversationID)
	assert.Equal(t, deepseek.NodeID, back.NodeID)
	assert.Equal(t, w.conversation(deepseek.ConversationID).Worktree, w.conversation(back.ConversationID).Worktree)
	assert.Nil(t, w.task(review.ID).NotBefore)
}

// Scenario: the same review, but a DeepSeek model had answered before the 429: that Conversation was worked on and
// stays on its model. It waits for DeepSeek's reset although Codex is free.
func TestAReviewThatWorkedOnDeepSeekStaysThere(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	codexUntil, goUntil := t0.Add(2*time.Hour), t0.Add(15*time.Hour)
	review, deepseek, call := reviewHeldOnTheLastEntry(t, w, codexUntil, goUntil)
	w.answered(deepseek.ID, "ok", 120)
	w.answered(deepseek.ID, "no_account", 0)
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
	assert.Equal(t, deepseek.ConversationID, w.dispatchOf(created[0]).ConversationID)
	assert.Equal(t, 2, w.dispatchCount(review.ID))
}

// Scenario: a review of a Codex author never goes back to Codex, which its chain left out (the reviewer is of
// another vendor than the author), however free Codex is.
func TestAReviewNeverGoesBackToItsAuthorsVendor(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	author := w.tasks(NewTask{Ref: "author", Runtime: "codex", Model: codexModel, Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("done")))
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", ReviewOf: author.ID, Spec: "review"})[0]
	created = w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.NotEqual(t, "codex", first.Runtime)
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureRateLimited}))
	w.signIn("codex", "new")
	for range 3 {
		w.advance(10 * time.Minute)
		w.alive(w.node)
		for _, id := range w.schedule().Created {
			assert.NotEqual(t, codexModel, w.dispatchOf(id).Model)
			require.NoError(t, w.finish(w.begin(id), Outcome{Class: FailureRateLimited}))
		}
	}
	assert.Positive(t, w.dispatchCount(review.ID))
}

// Scenario: the upgrade. The accounts there are get no freed time, so no stored wait is made stale by it: every row
// of gateway_model_cooling, dispatches and tasks is as it was, and the live reviews held on DeepSeek become placeable
// by the scheduler's rules alone (TestAReviewHeldOnDeepSeekGoesBackToCodexWhenItIsFree). Rolled back, the column goes.
func TestTheFreedAtMigrationChangesNoWait(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	version := migrationVersion(t, "_account_freed_at.sql")
	db, migrations := databaseAt(t, version-1)
	_, err := db.ExecContext(ctx, `
		INSERT INTO accounts (id, runtime, label, status, position, secret_ref, created_at, updated_at)
		VALUES ('acc_codex', 'codex', 'codex', 'active', 1, 'vault:codex', 1, 1);
		INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at)
		VALUES ('/v1/responses', 'codex-subscription/gpt-6.2-sol', 10, 20);`)
	require.NoError(t, err)
	_, err = migrations.UpTo(ctx, version)
	require.NoError(t, err)
	var freed *int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT freed_at FROM accounts WHERE id = 'acc_codex'`).Scan(&freed))
	assert.Nil(t, freed)
	var observed, resets int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT observed_at, resets_at FROM gateway_model_cooling`).
		Scan(&observed, &resets))
	assert.Equal(t, []int64{10, 20}, []int64{observed, resets})
	_, err = migrations.DownTo(ctx, version-1)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `SELECT freed_at FROM accounts`)
	require.Error(t, err)
}

// Scenario: the 6 live reviews waiting for gpt-6.2-sol after the upgrade. The Codex account added before it is active
// and rests not, but the migration gave it no freed time: the reviews keep their stored time, and run at it. Signed in
// again before then, the same account ends their wait at once.
func TestReviewsWaitingForCodexKeepTheirTimeWhenTheAccountHasNoFreedTime(t *testing.T) {
	t.Parallel()
	for _, signIn := range []bool{false, true} {
		t.Run(fmt.Sprint("signed in again: ", signIn), func(t *testing.T) {
			t.Parallel()
			w := roleWorld(t)
			reset := t0.Add(2 * time.Hour)
			author := w.tasks(NewTask{Ref: "author", Runtime: "claude", Model: "claude-subscription/claude-opus-5-5",
				Spec: "work"})[0]
			created := w.schedule().Created
			require.Len(t, created, 1)
			require.NoError(t, w.finish(w.begin(created[0]), success("done")))
			w.codexWaits(reset)
			// Every later entry rests too, so the reviews wait for Codex.
			for _, fact := range [][2]string{
				{"/v1/chat/completions", "opencode-go/deepseek-v4.1-flash"},
				{"/v1/chat/completions", "opencode-go/hy4-flash-free"},
			} {
				_, err := w.db.ExecContext(t.Context(), `INSERT INTO gateway_model_cooling
					(route, model, observed_at, resets_at) VALUES (?, ?, ?, ?)`, fact[0], fact[1],
					w.clock.Now().UnixMilli(), t0.Add(15*time.Hour).UnixMilli())
				require.NoError(t, err)
			}
			var reviews []Task
			for i := range 6 {
				reviews = append(reviews, w.tasks(NewTask{Ref: fmt.Sprint("review", i), Profile: "reviewer",
					ReviewOf: author.ID, Spec: "review"})[0])
			}
			w.advance(time.Minute)
			// The account added before the upgrade, as the migration leaves it: active, no rest, no freed time.
			_, err := w.db.ExecContext(t.Context(), `INSERT INTO accounts (id, runtime, label, status, position,
				external_id, secret_ref, created_at, updated_at) VALUES ('acc_5egac4', 'codex', 'added', 'active', 9,
				'added', 'vault:added', ?1, ?1)`, w.clock.Now().UnixMilli())
			require.NoError(t, err)
			w.advance(time.Minute)
			w.alive(w.node)
			require.Empty(t, w.schedule().Created)
			for _, review := range reviews {
				// Codex's wait first, as before, then why each other entry cannot run (issue #1424).
				assert.Equal(t, gatewayCoolingReason(codexModel, reset.UnixMilli())+"\n"+
					"claude-subscription/claude-opus-5-5: skipped, the same vendor as the author (anthropic)\n"+
					"opencode-go/deepseek-v4.1-flash: no account free until "+t0.Add(15*time.Hour).Format(time.RFC3339)+
					"\nopencode-go/hy4-flash-free: no account free until "+t0.Add(15*time.Hour).Format(time.RFC3339),
					w.task(review.ID).WaitingReason)
			}

			if signIn {
				require.Equal(t, "acc_5egac4", w.signIn("codex", "added"))
				w.alive(w.node)
				assert.Len(t, w.schedule().Created, 1, "one asks first")
				return
			}
			for w.clock.Now().Before(reset) {
				w.alive(w.node)
				require.Empty(t, w.schedule().Created)
				w.advance(20 * time.Minute)
			}
			w.alive(w.node)
			assert.Len(t, w.schedule().Created, len(reviews))
		})
	}
}

// Scenario (issue #1413 kept after #1917): once every vendor in the chain has refused a Task (blocking it with
// blocked:policy_refusal) while Codex rests, a Codex account added afterwards neither makes the Task ready nor moves
// it to another account or entry: it stays blocked.
func TestAFreedAccountLeavesASafetyRefusalBlocked(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	w.codexWaits(t0.Add(2 * time.Hour))
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailurePolicyRefusal,
		Result: Result{Summary: "refused for safety"}}))
	// Cross-vendor fallback (#1917) advances to Claude; when Claude also refuses, the Task blocks.
	created = w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailurePolicyRefusal,
		Result: Result{Summary: "refused for safety"}}))
	require.Equal(t, "blocked:policy_refusal", w.statuses()["work"])

	w.advance(time.Minute)
	w.signIn("codex", "new")
	for range 3 {
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created)
		w.advance(time.Minute)
	}
	assert.Equal(t, "blocked:policy_refusal", w.statuses()["work"])
	assert.Equal(t, 2, w.dispatchCount(task.ID))
}

// Scenario (issue #1438 kept): the owner ends a Codex account's used-up limit early. #1438 ends the waits set at
// exactly that account's time; a wait for the model the gateway stored at another time stays there, and the ended rest
// makes it stale too: one Task asks at once.
func TestARestEndedEarlyMakesTheOtherWaitsOfItsModelStale(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	rest := t0.Add(5 * time.Hour)
	require.NoError(t, w.s.CoolAccount(t.Context(), "codex", "acc_gateway_codex", rest, CoolingUsageLimit, "used"))
	w.advance(time.Second)
	w.codexWaits(t0.Add(2 * time.Hour))
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})[0]
	require.Empty(t, w.schedule().Created)
	w.advance(time.Minute)

	seen, ok, err := w.s.AccountCooldown(t.Context(), "codex", "acc_gateway_codex")
	require.NoError(t, err)
	require.True(t, ok)
	ended, err := w.s.EndUsageCooldown(t.Context(), seen, func(string) bool { return true })
	require.NoError(t, err)
	assert.Empty(t, ended.Models, "the stored wait is at another time than the account's rest")
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, task.ID, w.dispatchOf(created[0]).TaskID)
}
