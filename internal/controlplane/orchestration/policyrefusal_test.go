package orchestration

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// refusalMessage is a provider's refusal as Codex prints it, made up for the tests.
const refusalMessage = "This content was flagged for possible cybersecurity risk. If this seems wrong, try " +
	"rephrasing your request. To get authorized for security work, join the Trusted Access for Cyber program."

// refuse runs a Dispatch of the Task that the provider refuses for its safety policy, and returns it.
func (w *world) refuse(taskID string) Dispatch {
	w.t.Helper()

	d, c := w.start(taskID)
	require.NoError(w.t, w.finish(c, Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))

	return d
}

// taskEvents are the Task's task.status events and escalations, as their payloads.
func (w *world) taskEvents(taskID string) []store.Event {
	w.t.Helper()

	page, err := w.s.ListEvents(w.t.Context(), 0, EventFilter{TaskID: taskID}, 1000)
	require.NoError(w.t, err)

	var out []store.Event

	for _, e := range page.Events {
		if e.Kind != EventTaskStatus && e.Kind != EventEscalation {
			continue
		}

		out = append(out, store.Event{
			Seq: e.Seq, Kind: string(e.Kind), RunID: sql.NullString{String: e.RunID, Valid: e.RunID != ""},
			TaskID: sql.NullString{String: e.TaskID, Valid: true}, Payload: string(e.Payload),
		})
	}

	return out
}

// Scenario (issue #1413): the provider refuses a worker's request for its safety policy. The Task is blocked for
// that reason at once, the failure is not counted towards the breaker, and the owner is told once, with the
// provider's own message, the model, the account behind the gateway and the provider's access page; the coordinator
// is told not to get past it. Nothing starts the Task again on its own: not a retry, a day later, the scheduler, a
// restarted control plane, nor the coordinator; only the owner reopens it.
func TestAPolicyRefusalBlocksTheTaskUntilTheOwnerReopensIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.gatewayAccount("claude")
	_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "", "name: implementer\ndescription: d\nruntime: claude\n"+
		"model: {provider: model-gateway, name: claude-opus-5-5}\n")
	require.NoError(t, err)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]

	d, c := w.start(task.ID)
	require.NotEmpty(t, d.Model)
	w.gatewayKey("gwk_refused", d.ID)
	w.gatewayRequest("usage_refused", "gwk_refused", false)
	_, err = w.db.ExecContext(t.Context(), `UPDATE gateway_usage SET outcome = 'upstream_error', status = 400,
		account_id = 'acc_gateway_claude', refusal = 'policy_refusal' WHERE id = 'usage_refused'`)
	require.NoError(t, err)
	// A successful request on the resend's key must not hide the refusal on the first key.
	w.advance(time.Second)
	w.gatewayKey("gwk_resent", d.ID)
	w.gatewayRequest("usage_resent", "gwk_resent", true)
	require.NoError(t, w.finish(c, Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))

	assert.Equal(t, "blocked:policy_refusal", w.statuses()["a"])
	assert.Equal(t, DispatchFailed, w.dispatchOf(d.ID).Status)
	assert.Equal(t, FailurePolicyRefusal, w.dispatchOf(d.ID).FailureClass)
	assert.Zero(t, w.task(task.ID).FailureCount, "a refusal is not counted towards the breaker")

	events := w.taskEvents(task.ID)
	var told []string
	for _, e := range events {
		if text := wakeText(e); text != "" {
			told = append(told, text)
		}
	}
	require.Len(t, told, 1, "the owner is told once: %v", told)
	assert.Contains(t, told[0], refusalMessage)
	assert.Contains(t, told[0], d.Model)
	assert.Contains(t, told[0], "acc_gateway_claude")
	assert.Contains(t, told[0], "https://chatgpt.com/cyber")
	assert.Contains(t, told[0], "Do not reopen")

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(events[len(events)-1].Payload), &payload))
	assert.Equal(t, map[string]any{
		"from": "running", "to": "blocked", "reason": "policy_refusal", "message": refusalMessage,
		"model": d.Model, "account": "acc_gateway_claude", "access_url": "https://chatgpt.com/cyber",
	}, payload)

	_, err = w.create(task.ID, w.spec())
	require.ErrorIs(t, err, ErrConflict, "no Dispatch while it is blocked")

	w.advance(24 * time.Hour)
	w.alive(w.node)
	assert.Empty(t, w.schedule().Created, "nothing starts it a day later")

	n := 0
	restarted := New(w.db, w.clock, func(prefix string) string { n++; return fmt.Sprintf("%s_r%04d", prefix, n) })
	scheduled, err := restarted.Schedule(t.Context())
	require.NoError(t, err)
	assert.Empty(t, scheduled.Created, "nor a restarted control plane")

	require.ErrorIs(t, w.s.ReopenTask(t.Context(), task.ID, false), ErrConflict, "the coordinator cannot reopen it")
	assert.Equal(t, "blocked:policy_refusal", w.statuses()["a"])

	require.NoError(t, w.s.ReopenTask(t.Context(), task.ID, true), "the owner can")
	assert.Equal(t, "ready:", w.statuses()["a"])
	w.dispatch(task.ID)
}

// Scenario (issue #1917, superseding #1413's block-immediately rule when another vendor is in the chain): a Task
// routed down a role's chain is refused on its first entry after its conversation already had an answered turn. The
// Task returns to ready (not counted towards the breaker) and the scheduler hands it off in the same worktree to the
// next different-vendor entry. When that last vendor also refuses, all vendors in the chain have refused, so the Task
// blocks with blocked:policy_refusal and no further Dispatch starts.
func TestAPolicyRefusalFallsBackToNextDifferentVendorAndBlocksWhenAllRefuse(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	task := w.tasks(NewTask{Ref: "role", Spec: "make the change"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.NotNil(t, first.ChainEntry)
	require.Equal(t, 1, *first.ChainEntry)

	call := w.begin(first.ID)
	w.answered(first.ID, "ok", 1)
	require.NoError(t, w.finish(call, Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))
	assert.Equal(t, "ready:", w.statuses()["make the change"])
	assert.Zero(t, w.task(task.ID).FailureCount)

	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.NotNil(t, second.ChainEntry)
	assert.Equal(t, 2, *second.ChainEntry)
	assert.True(t, second.Handoff)
	assert.NotEqual(t, first.Model, second.Model)

	require.NoError(t, w.finish(w.begin(second.ID),
		Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))
	assert.Equal(t, "blocked:policy_refusal", w.statuses()["make the change"])
	assert.Zero(t, w.task(task.ID).FailureCount)

	for range 3 {
		w.advance(time.Hour)
		w.alive(w.node)
		assert.Empty(t, w.schedule().Created)
	}

	latest, err := w.s.LatestDispatch(t.Context(), task.ID)
	require.NoError(t, err)
	assert.Equal(t, second.ID, latest.ID, "no Dispatch once every vendor in the chain has refused")
}

// Scenario (issue #1917): a policy refusal never retries on the same vendor, skips same-vendor chain entries, never
// returns to a refused vendor on a subsequent rate-limit fallback, and blocks immediately when no different-vendor
// entry exists or when the Task is pinned to a runtime.
func TestAPolicyRefusalSkipsSameVendorAndRefusedVendors(t *testing.T) {
	t.Parallel()

	t.Run("same-vendor-only chain blocks immediately", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		_, err := w.s.Profiles().AddProviderModels(t.Context(), "codex-subscription", []string{"gpt-6.2-sol", "gpt-5.4"})
		require.NoError(t, err)
		_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "samevendor", "name: samevendor\ndescription: d\n"+
			"runtime: codex\nmodel: {provider: codex-subscription, name: gpt-6.2-sol}\n"+
			"fallbacks:\n  - codex-subscription/gpt-5.4\n")
		require.NoError(t, err)

		task := w.tasks(NewTask{Ref: "same", Profile: "samevendor", Spec: "same vendor"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.NoError(t, w.finish(w.begin(created[0]),
			Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))

		assert.Equal(t, "blocked:policy_refusal", w.statuses()["same vendor"])
		assert.Empty(t, w.schedule().Created)
		assert.Equal(t, 1, w.dispatchCount(task.ID))
	})

	t.Run("pinned runtime blocks immediately", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		task := w.tasks(NewTask{Ref: "pinned", Runtime: "codex", Kind: "narrow", Spec: "pinned task"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		require.NoError(t, w.finish(w.begin(created[0]),
			Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))

		assert.Equal(t, "blocked:policy_refusal", w.statuses()["pinned task"])
		assert.Empty(t, w.schedule().Created)
		assert.Equal(t, 1, w.dispatchCount(task.ID))
	})

	t.Run("skips same-vendor entry and never returns to refused vendor after rate limit", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		_, err := w.s.Profiles().AddProviderModels(t.Context(), "codex-subscription", []string{"gpt-6.2-sol", "gpt-5.4"})
		require.NoError(t, err)
		routing := `implementer:
  broad:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: codex, provider: codex-subscription, model: gpt-5.4}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}
  narrow:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  quick:
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
architect:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  narrow: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  quick: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
explorer:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
  narrow: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
  quick: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
reviewer:
  broad:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  quick:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
`
		require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), routing))

		task := w.tasks(NewTask{Ref: "mixed", Spec: "mixed chain"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		require.Equal(t, "codex-subscription/gpt-6.2-sol", first.Model)

		// OpenAI refuses: must skip entry 2 (same-vendor gpt-5.4) and land on entry 3 (Claude).
		require.NoError(t, w.finish(w.begin(first.ID),
			Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))
		created = w.schedule().Created
		require.Len(t, created, 1)
		second := w.dispatchOf(created[0])
		assert.Equal(t, "claude-subscription/claude-opus-5-5", second.Model)
		require.NotNil(t, second.ChainEntry)
		assert.Equal(t, 3, *second.ChainEntry)

		// Claude hits rate limit while OpenAI is free: placeEarlierEntry must skip refused OpenAI,
		// and placeRoleBackup must advance to entry 4 (DeepSeek).
		call := w.begin(second.ID)
		w.gatewayCooling("/v1/messages", second.Model, t0.Add(2*time.Hour))
		w.answered(second.ID, "no_account", 0)
		require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))

		created = w.schedule().Created
		require.Len(t, created, 1)
		third := w.dispatchOf(created[0])
		assert.Equal(t, "opencode-go/deepseek-v4.1-flash", third.Model)
		require.NotNil(t, third.ChainEntry)
		assert.Equal(t, 4, *third.ChainEntry)
		assert.Equal(t, 3, w.dispatchCount(task.ID))
	})
}

// Scenario (issue #1413): a refusal reported twice in a row (the owner reopened the Task, and the provider refused it
// again) is told each time as a refusal, never as a repeated failure the breaker retries, and still counts nothing.
func TestARepeatedRefusalRaisesNoRepeatedFailure(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0]

	w.refuse(task.ID)
	require.NoError(t, w.s.ReopenTask(t.Context(), task.ID, true))
	w.refuse(task.ID)

	assert.Equal(t, "blocked:policy_refusal", w.statuses()["a"])
	assert.Empty(t, w.repeatedFailures())
	assert.Zero(t, w.task(task.ID).FailureCount)
}

// Scenario (issue #1413): the classes that were there before a refusal behave as they did. A worker's failure is
// retried after a back-off and counted; a rate limit is not counted; a login blocks the Task, and the coordinator may
// still reopen it.
func TestTheOtherFailureClassesBehaveAsBefore(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "worker", Profile: "implementer", Spec: "worker"},
		NewTask{Ref: "limited", Profile: "implementer", Spec: "limited"},
		NewTask{Ref: "login", Profile: "implementer", Spec: "login"},
	)

	w.failOnce(tasks[0].ID, FailureWorkerError)
	w.failOnce(tasks[1].ID, FailureRateLimited)
	w.failOnce(tasks[2].ID, FailureNeedsAuth)

	statuses := w.statuses()
	assert.Equal(t, "ready:", statuses["worker"])
	assert.Equal(t, 1, w.task(tasks[0].ID).FailureCount)
	assert.Equal(t, "ready:", statuses["limited"])
	assert.Zero(t, w.task(tasks[1].ID).FailureCount)
	assert.Equal(t, "blocked:needs_auth", statuses["login"])

	require.NoError(t, w.s.ReopenTask(t.Context(), tasks[2].ID, false), "the coordinator reopens a login as before")

	for _, e := range w.taskEvents(tasks[0].ID) {
		assert.NotContains(t, wakeText(e), "safety")
	}
}

// Scenario (issue #1413): the migration that adds the refusal goes down and up again with every Task and Dispatch
// kept. Going down, a refused Dispatch reads as the worker's failure and its Task as blocked for a login, which is
// blocked too and never retried; the tables that reference them keep their rows.
func TestThePolicyRefusalMigrationGoesDownAndUpKeepingTheRows(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	tasks := w.tasks(NewTask{Ref: "a", Spec: "a"}, NewTask{Ref: "b", Spec: "b"})
	refused := w.refuse(tasks[0].ID)
	w.succeed(tasks[1].ID, "done")

	count := func(query string) int {
		var n int
		require.NoError(t, w.db.QueryRowContext(ctx, query).Scan(&n))

		return n
	}
	before := [3]int{
		count("SELECT count(*) FROM tasks"), count("SELECT count(*) FROM dispatches"),
		count("SELECT count(*) FROM conversations"),
	}

	p, err := provider(w.db)
	require.NoError(t, err)
	_, err = p.DownTo(ctx, migrationBefore(t, "_policy_refusal.sql"))
	require.NoError(t, err)

	assert.Equal(t, "blocked:needs_auth", w.statuses()["a"])
	var failureClass string
	require.NoError(t, w.db.QueryRowContext(ctx, "SELECT failure_class FROM dispatches WHERE id = ?", refused.ID).
		Scan(&failureClass))
	assert.Equal(t, string(FailureWorkerError), failureClass)

	require.NoError(t, Migrate(ctx, w.db))
	after := [3]int{
		count("SELECT count(*) FROM tasks"), count("SELECT count(*) FROM dispatches"),
		count("SELECT count(*) FROM conversations"),
	}
	assert.Equal(t, before, after)
	assert.Equal(t, "succeeded:", w.statuses()["b"])
	assert.Zero(t, count("SELECT count(*) FROM pragma_foreign_key_check"))

	w.refuse(w.tasks(NewTask{Ref: "c", Spec: "c"})[0].ID)
	assert.Equal(t, "blocked:policy_refusal", w.statuses()["c"])
}

// Scenario (review round 1 of PR #1423): the provider refuses a Codex worker's request with a typed code the gateway
// read and recorded, and the Codex CLI prints only the provider's message, which names no code, as it prints a
// response.failed with cyber_policy (codex-rs/codex-api/src/sse/responses.rs, cyber_policy_error_is_fatal). The node
// reports the worker's failure; the Dispatch still settles as a refusal from the gateway's record, so the Task is
// blocked, not counted and not retried. The same failure on a Dispatch the gateway recorded no refusal for is the
// worker's failure, retried as before.
func TestTheGatewaysRecordOfARefusalSettlesTheDispatch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	tasks := w.tasks(NewTask{Ref: "a", Spec: "refused"}, NewTask{Ref: "b", Spec: "failed"})
	printed := Outcome{Class: FailureWorkerError, Result: Result{
		Summary: "stopped without finish: This request was flagged for cyber policy.",
	}}

	refused, c := w.start(tasks[0].ID)
	w.gatewayKey("gwk_coded", refused.ID)
	w.gatewayRequest("usage_coded", "gwk_coded", false)
	_, err := w.db.ExecContext(t.Context(), `UPDATE gateway_usage SET outcome = 'truncated', account_id = 'acc_1',
		error = 'cyber_policy: This request was flagged for cyber policy.', refusal = 'policy_refusal'
		WHERE id = 'usage_coded'`)
	require.NoError(t, err)
	require.NoError(t, w.finish(c, printed))

	assert.Equal(t, "blocked:policy_refusal", w.statuses()["refused"])
	assert.Equal(t, FailurePolicyRefusal, w.dispatchOf(refused.ID).FailureClass)
	assert.Zero(t, w.task(tasks[0].ID).FailureCount)
	require.NoError(t, w.finish(c, printed), "the node's repeat of its report is the same report")

	var told []string
	for _, e := range w.taskEvents(tasks[0].ID) {
		if text := wakeText(e); text != "" {
			told = append(told, text)
		}
	}
	require.Len(t, told, 1)
	assert.Contains(t, told[0], "This request was flagged for cyber policy.")
	assert.Contains(t, told[0], "acc_1")
	assert.Contains(t, told[0], "https://chatgpt.com/cyber")

	_, c = w.start(tasks[1].ID)
	require.NoError(t, w.finish(c, printed))
	assert.Equal(t, "ready:", w.statuses()["failed"])
	assert.Equal(t, 1, w.task(tasks[1].ID).FailureCount)
}
