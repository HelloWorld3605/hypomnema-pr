package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	codexModel  = "codex-subscription/gpt-6.2-sol"
	claudeModel = "claude-subscription/claude-opus-5-5"
	codexRef    = "acc_gateway_codex"
)

// waitOnTheGateway runs a Task's first Dispatch into a used-up Codex account: the gateway cools the account until
// until and writes that the model is free again then, and the worker ends on the rate limit.
func (w *world) waitOnTheGateway(task NewTask, route, model string, until time.Time) Task {
	w.t.Helper()
	created := w.tasks(task)[0]
	out := w.schedule().Created
	require.Len(w.t, out, 1)
	d := w.dispatchOf(out[0])
	require.Equal(w.t, model, d.Model)
	call := w.begin(d.ID)
	w.gatewayCooling(route, model, until)
	require.NoError(w.t, w.finish(call, Outcome{Class: FailureRateLimited}))
	return w.task(created.ID)
}

func (w *world) coolingRows() map[string]int64 {
	w.t.Helper()
	rows, err := w.db.QueryContext(w.t.Context(), "SELECT route, model, resets_at FROM gateway_model_cooling")
	require.NoError(w.t, err)
	defer rows.Close() //nolint:errcheck // read only
	out := map[string]int64{}
	for rows.Next() {
		var route, model string
		var resets int64
		require.NoError(w.t, rows.Scan(&route, &model, &resets))
		out[route+" "+model] = resets
	}
	require.NoError(w.t, rows.Err())
	return out
}

func (w *world) dispatchesOf(taskID string) int {
	w.t.Helper()
	var n int
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(), "SELECT count(*) FROM dispatches WHERE task_id = ?",
		taskID).Scan(&n))
	return n
}

func servesCodex(model string) bool { return model == "gpt-6.2-sol" }

// Scenario: a Codex account's quota came back before its usage limit's time (issue #1438). Ending its cooldown ends
// the waits it caused, the gateway's word for its model on every route and the stored wait of a Task held by it, so
// the Task is placed at once. A wait at the same time for a model of another provider, and another Task's back-off,
// stay. When the account meets a new limit, the Task waits again for the new time and is not started in a loop (#803).
func TestAnEndedUsageLimitLetsTheWorkItHeldGoOn(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	until := t0.Add(3 * time.Hour)

	backoff := w.tasks(NewTask{Ref: "backoff", Kind: "narrow", Runtime: "claude", Spec: "work"})[0]
	w.failOnce(backoff.ID, FailureWorkerError)
	backoff = w.task(backoff.ID)
	require.NotNil(t, backoff.NotBefore)

	codex := w.waitOnTheGateway(NewTask{Ref: "codex", Kind: "narrow", Runtime: "codex", Spec: "work"},
		"/v1/responses", codexModel, until)
	require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, until, CoolingUsageLimit, "used up"))
	w.gatewayCooling("/v1/chat/completions", codexModel, until)
	require.NotNil(t, codex.NotBefore)
	assert.Equal(t, until, *codex.NotBefore)

	claude := w.waitOnTheGateway(NewTask{Ref: "claude", Kind: "narrow", Runtime: "claude", Spec: "work"},
		"/v1/messages", claudeModel, until)
	require.NotNil(t, claude.NotBefore)

	w.alive(w.node)
	require.Empty(t, w.schedule().Created, "everything waits")

	seen, cooling, err := w.s.AccountCooldown(ctx, "codex", codexRef)
	require.NoError(t, err)
	require.True(t, cooling)

	ended, err := w.s.EndUsageCooldown(ctx, seen, servesCodex)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{codexModel, codexModel}, ended.Models)
	assert.Equal(t, []string{codex.ID}, ended.Tasks)

	_, cooling, err = w.s.AccountCooldown(ctx, "codex", codexRef)
	require.NoError(t, err)
	assert.False(t, cooling, "the account is in use again")
	assert.Equal(t, map[string]int64{"/v1/messages " + claudeModel: until.UnixMilli()}, w.coolingRows(),
		"another provider's wait at the same time stays")
	assert.Nil(t, w.task(codex.ID).NotBefore)
	assert.Equal(t, *claude.NotBefore, *w.task(claude.ID).NotBefore)
	assert.Equal(t, *backoff.NotBefore, *w.task(backoff.ID).NotBefore, "a retry's back-off stays")

	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1, "the Task goes on without waiting for the old time")
	second := w.dispatchOf(created[0])
	assert.Equal(t, codex.ID, second.TaskID)

	// The account meets a new limit: the gateway cools it again and the Task waits for the new time.
	again := w.clock.Now().Add(2 * time.Hour)
	call := w.begin(second.ID)
	require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, again, CoolingUsageLimit, "used up"))
	w.gatewayCooling("/v1/responses", codexModel, again)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	for range 30 {
		w.advance(time.Minute)
		w.alive(w.node)
		for _, id := range w.schedule().Created {
			assert.NotEqual(t, codex.ID, w.dispatchOf(id).TaskID, "no loop on the account that rests again")
		}
	}
	assert.Equal(t, 2, w.dispatchesOf(codex.ID))
	require.NotNil(t, w.task(codex.ID).NotBefore)
	assert.Equal(t, again, *w.task(codex.ID).NotBefore)
}

// Scenario: a Task that runs down its role's chain is held by its last Dispatch's reset, not by a stored not_before
// (resolve's gatewayUntil). Ending the cooldown that reset came from lets it go on under the same entry.
func TestAnEndedUsageLimitLetsAChainTaskGoOn(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	until := t0.Add(90 * time.Minute)
	w.gatewayCooling("/v1/messages", claudeModel, t0.Add(2*time.Hour))

	task := w.waitOnTheGateway(NewTask{Ref: "role", Kind: "narrow", Spec: "work"}, "/v1/responses", codexModel, until)
	require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, until, CoolingUsageLimit, "used up"))
	w.alive(w.node)
	require.Empty(t, w.schedule().Created)

	seen, _, err := w.s.AccountCooldown(ctx, "codex", codexRef)
	require.NoError(t, err)
	ended, err := w.s.EndUsageCooldown(ctx, seen, servesCodex)
	require.NoError(t, err)
	assert.Equal(t, []string{task.ID}, ended.Tasks)

	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	d := w.dispatchOf(created[0])
	assert.Equal(t, codexModel, d.Model, "the same entry, not a backup")
}

// Scenario: a 429 comes while the quota is read again, after the cooldown was read (issue #1438, step 3). Even with
// the same until, code and reason, it is a newer limit: nothing ends, and the work it holds keeps waiting.
func TestALimitMetMeanwhileKeepsTheAccountOutOfUse(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	until := t0.Add(3 * time.Hour)
	task := w.waitOnTheGateway(NewTask{Ref: "codex", Kind: "narrow", Runtime: "codex", Spec: "work"},
		"/v1/responses", codexModel, until)
	require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, until, CoolingUsageLimit, "used up"))

	seen, _, err := w.s.AccountCooldown(ctx, "codex", codexRef)
	require.NoError(t, err)
	require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, until, CoolingUsageLimit, "used up"))

	_, err = w.s.EndUsageCooldown(ctx, seen, servesCodex)
	require.ErrorIs(t, err, ErrCooldownChanged)

	now, cooling, err := w.s.AccountCooldown(ctx, "codex", codexRef)
	require.NoError(t, err)
	require.True(t, cooling, "the newer limit stays")
	assert.Equal(t, until, now.Until)
	assert.Equal(t, map[string]int64{"/v1/responses " + codexModel: until.UnixMilli()}, w.coolingRows())
	assert.Equal(t, until, *w.task(task.ID).NotBefore)
	w.alive(w.node)
	assert.Empty(t, w.schedule().Created)
}

// Scenario: only a usage limit's cooldown ends early, and only the waits for models the account serves end with it.
func TestOnlyAUsageLimitAndItsOwnWaitsEnd(t *testing.T) {
	t.Parallel()

	t.Run("other codes", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		ctx := t.Context()
		for _, code := range []string{"rate_limit", "billing", "auth", "overloaded", "unknown"} {
			ref := "acc_" + code
			require.NoError(t, w.s.CoolAccount(ctx, "codex", ref, t0.Add(time.Hour), code, "words"))
			seen, cooling, err := w.s.AccountCooldown(ctx, "codex", ref)
			require.NoError(t, err)
			require.True(t, cooling)
			_, err = w.s.EndUsageCooldown(ctx, seen, servesCodex)
			require.ErrorIs(t, err, ErrConflict, code)
			_, cooling, err = w.s.AccountCooldown(ctx, "codex", ref)
			require.NoError(t, err)
			assert.True(t, cooling, code)
		}
	})

	t.Run("a model the account does not serve", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		ctx := t.Context()
		until := t0.Add(3 * time.Hour)
		task := w.waitOnTheGateway(NewTask{Ref: "codex", Kind: "narrow", Runtime: "codex", Spec: "work"},
			"/v1/responses", codexModel, until)
		require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, until, CoolingUsageLimit, "used up"))
		seen, _, err := w.s.AccountCooldown(ctx, "codex", codexRef)
		require.NoError(t, err)

		ended, err := w.s.EndUsageCooldown(ctx, seen, func(string) bool { return false })
		require.NoError(t, err)
		assert.Empty(t, ended.Models)
		assert.Empty(t, ended.Tasks)
		assert.Len(t, w.coolingRows(), 1, "another account's model keeps its wait")
		assert.Equal(t, until, *w.task(task.ID).NotBefore)
	})

	t.Run("a wait for another time", func(t *testing.T) {
		t.Parallel()
		w := roleWorld(t)
		ctx := t.Context()
		other := t0.Add(time.Hour)
		task := w.waitOnTheGateway(NewTask{Ref: "codex", Kind: "narrow", Runtime: "codex", Spec: "work"},
			"/v1/responses", codexModel, other)
		require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, t0.Add(3*time.Hour), CoolingUsageLimit, "used up"))
		seen, _, err := w.s.AccountCooldown(ctx, "codex", codexRef)
		require.NoError(t, err)

		ended, err := w.s.EndUsageCooldown(ctx, seen, servesCodex)
		require.NoError(t, err)
		assert.Empty(t, ended.Tasks, "the first account free at another time is another's")
		assert.Equal(t, other, *w.task(task.ID).NotBefore)
	})
}

// Scenario: the revision column comes with the cooldowns as they are, and goes back without them losing anything.
func TestCooldownRevisionMigrationKeepsCooldowns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	version := migrationVersion(t, "_account_cooldown_revision.sql")
	db, migrations := databaseAt(t, version-1)
	_, err := db.ExecContext(ctx, `INSERT INTO account_cooldowns (runtime, account_ref, until, reason, code)
		VALUES ('codex', 'acc_1', 5, 'used up', 'usage_limit')`)
	require.NoError(t, err)

	_, err = migrations.UpTo(ctx, version)
	require.NoError(t, err)
	var revision int64
	require.NoError(t, db.QueryRowContext(ctx, "SELECT revision FROM account_cooldowns").Scan(&revision))
	assert.Zero(t, revision)

	_, err = migrations.DownTo(ctx, version-1)
	require.NoError(t, err)
	var until int64
	var code string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT until, code FROM account_cooldowns").Scan(&until, &code))
	assert.Equal(t, int64(5), until)
	assert.Equal(t, "usage_limit", code)
}
