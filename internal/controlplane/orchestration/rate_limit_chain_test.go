package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func upsertGatewayCooling(w *world, route, model string, until time.Time) {
	w.t.Helper()
	_, err := w.db.ExecContext(w.t.Context(), `INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (route, model) DO UPDATE SET observed_at = excluded.observed_at, resets_at = excluded.resets_at`,
		route, model, w.clock.Now().UnixMilli(), until.UnixMilli())
	require.NoError(w.t, err)
}

// Scenario (issue #1827): a Task on a role chain hits rate_limited on entry 1
// with a short reset (4m) while entry 2 is also cooling. When entry 1's reset
// passes, entry 1 is retried once (normal single short rate-limit). That retry
// hits rate_limited again with a moving, later reset (12m later). Once the
// resets pass, the scheduler must advance to entry 2 instead of looping on
// entry 1 forever.
func TestMovingRateLimitResetAdvancesToNextChainEntry(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	// Implementer narrow has chain:
	//   1: codex-subscription/gpt-6.2-sol
	//   2: claude-subscription/claude-opus-5-5
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "fix moving reset"})[0]

	// Both entries initially free: task starts on entry 1 (Codex).
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", first.Model)
	require.NotNil(t, first.ChainEntry)
	require.Equal(t, 1, *first.ChainEntry)

	// Entry 2 (Claude) is cooling until t0+16m while entry 1 gets a short 4m reset.
	reset1 := t0.Add(4 * time.Minute)
	claudeReset := t0.Add(16 * time.Minute)
	upsertGatewayCooling(w, "/v1/responses", first.Model, reset1)
	upsertGatewayCooling(w, "/v1/messages", "claude-subscription/claude-opus-5-5", claudeReset)
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureRateLimited, ResetsAt: &reset1}))

	// At t0, both entries are resting, so the Task waits.
	require.Empty(t, w.schedule().Created)

	// At t0+4m05s, entry 1's first short reset has passed; normal single
	// rate-limit retries on entry 1.
	w.advance(4*time.Minute + 5*time.Second)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", second.Model, "single short rate-limit retries same entry")
	require.NotNil(t, second.ChainEntry)
	assert.Equal(t, 1, *second.ChainEntry)

	// Entry 1 immediately hits rate_limited again with a moving reset (t0+16m).
	reset2 := t0.Add(16 * time.Minute)
	upsertGatewayCooling(w, "/v1/responses", second.Model, reset2)
	require.NoError(t, w.finish(w.begin(second.ID), Outcome{Class: FailureRateLimited, ResetsAt: &reset2}))

	// Advance past t0+16m: BOTH entry 1 and entry 2 have no active cooldown.
	// Without the fix, placeTask sees entry 1 is not cooling and loops on entry 1.
	// With the fix, entry 1 exhausted its rate-limit retry budget, so the
	// scheduler advances to entry 2 (Claude).
	w.advance(12 * time.Minute)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	third := w.dispatchOf(created[0])
	assert.Equal(t, "claude-subscription/claude-opus-5-5", third.Model,
		"must advance to entry 2 instead of looping on entry 1")
	require.NotNil(t, third.ChainEntry)
	assert.Equal(t, 2, *third.ChainEntry)
	assert.True(t, third.Handoff)
}

// Scenario (issue #1827): a normal single short rate-limit retries on the same
// entry once its reset passes, even when entry 2 is also free at that time.
func TestSingleShortRateLimitRetriesSameEntry(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "single short rate limit"})[0]

	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", first.Model)

	// Entry 1 gets a single 4m reset while entry 2 is cooling for 4m too.
	reset1 := t0.Add(4 * time.Minute)
	upsertGatewayCooling(w, "/v1/responses", first.Model, reset1)
	upsertGatewayCooling(w, "/v1/messages", "claude-subscription/claude-opus-5-5", reset1)
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureRateLimited, ResetsAt: &reset1}))
	require.Empty(t, w.schedule().Created)

	// Advance past 4m: both entries are free, but entry 1 had only one rate
	// limit, so it retries on entry 1.
	w.advance(4*time.Minute + 5*time.Second)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	second := w.dispatchOf(created[0])
	assert.Equal(t, "codex-subscription/gpt-6.2-sol", second.Model)
	require.NotNil(t, second.ChainEntry)
	assert.Equal(t, 1, *second.ChainEntry)
}

// Scenario (issue #1827 + #1424): once entry 1 is exhausted by moving resets
// and the Task advances to entry 2, a rate limit on entry 2 must NOT bounce
// the Task back up to entry 1 (via placeEarlierEntry) when entry 1's reset has
// passed; instead it advances to entry 3.
func TestExhaustedEarlierEntryIsNotReenteredByPlaceEarlierEntry(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	// Author runs on Tencent (hy4-flash-free), so the reviewer chain is:
	//   1: codex-subscription/gpt-6.2-sol
	//   2: claude-subscription/claude-opus-5-5
	//   3: opencode-go/deepseek-v4.1-flash
	author := w.tasks(NewTask{
		Ref: "author", Runtime: "omp", Model: "opencode-go/hy4-flash-free", Spec: "code",
	})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("done")))

	task := w.tasks(NewTask{Ref: "rev", Profile: "reviewer", Kind: "narrow", ReviewOf: author.ID, Spec: "review"})[0]

	created = w.schedule().Created
	require.Len(t, created, 1)
	d1 := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", d1.Model)

	// Hold entries 2..3 until t0+16m so entry 1 gets two moving rate limits.
	reset1 := t0.Add(4 * time.Minute)
	later := t0.Add(16 * time.Minute)
	upsertGatewayCooling(w, "/v1/responses", d1.Model, reset1)
	upsertGatewayCooling(w, "/v1/messages", "claude-subscription/claude-opus-5-5", later)
	upsertGatewayCooling(w, "/v1/chat/completions", "opencode-go/deepseek-v4.1-flash", later)
	require.NoError(t, w.finish(w.begin(d1.ID), Outcome{Class: FailureRateLimited, ResetsAt: &reset1}))
	require.Empty(t, w.schedule().Created)

	w.advance(4*time.Minute + 5*time.Second)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	d2 := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", d2.Model)
	upsertGatewayCooling(w, "/v1/responses", d2.Model, later)
	require.NoError(t, w.finish(w.begin(d2.ID), Outcome{Class: FailureRateLimited, ResetsAt: &later}))

	// Advance past t0+16m: entry 1 is exhausted, so it advances to entry 2 (Claude).
	w.advance(12 * time.Minute)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d3 := w.dispatchOf(created[0])
	require.Equal(t, "claude-subscription/claude-opus-5-5", d3.Model)
	require.NotNil(t, d3.ChainEntry)
	require.Equal(t, 2, *d3.ChainEntry)

	// Entry 2 hits rate_limited (before answering). Entry 1 is NOT cooling,
	// but was already exhausted; must advance to entry 3 (DeepSeek), not bounce
	// back to entry 1.
	claudeReset := w.clock.Now().Add(time.Hour)
	upsertGatewayCooling(w, "/v1/messages", d3.Model, claudeReset)
	require.NoError(t, w.finish(w.begin(d3.ID), Outcome{Class: FailureRateLimited, ResetsAt: &claudeReset}))

	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d4 := w.dispatchOf(created[0])
	assert.Equal(t, "opencode-go/deepseek-v4.1-flash", d4.Model,
		"must advance to entry 3, not bounce back to exhausted entry 1")
	require.NotNil(t, d4.ChainEntry)
	assert.Equal(t, 3, *d4.ChainEntry)
}

// Scenario (issue #1827 + #1424): when a new account for an exhausted entry is
// freed after its last rate limit, the entry is eligible again.
func TestFreedAccountClearsRateLimitExhaustion(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "freed account clears exhaustion"})[0]

	created := w.schedule().Created
	require.Len(t, created, 1)
	d1 := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", d1.Model)

	reset1 := t0.Add(4 * time.Minute)
	later := t0.Add(16 * time.Minute)
	upsertGatewayCooling(w, "/v1/responses", d1.Model, reset1)
	upsertGatewayCooling(w, "/v1/messages", "claude-subscription/claude-opus-5-5", later)
	require.NoError(t, w.finish(w.begin(d1.ID), Outcome{Class: FailureRateLimited, ResetsAt: &reset1}))
	require.Empty(t, w.schedule().Created)

	w.advance(4*time.Minute + 5*time.Second)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	d2 := w.dispatchOf(created[0])
	require.Equal(t, "codex-subscription/gpt-6.2-sol", d2.Model)
	upsertGatewayCooling(w, "/v1/responses", d2.Model, later)
	require.NoError(t, w.finish(w.begin(d2.ID), Outcome{Class: FailureRateLimited, ResetsAt: &later}))

	// A new Codex account is signed in at t0+5m (after d2 settled at t0+4m05s).
	w.advance(time.Minute)
	w.alive(w.node)
	w.signIn("codex", "fresh-codex")

	// Even though entry 2 is still cooling (or even if entry 2 were free), the
	// fresh Codex account clears exhaustion and lets entry 1 probe immediately.
	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d3 := w.dispatchOf(created[0])
	assert.Equal(t, "codex-subscription/gpt-6.2-sol", d3.Model)
}

// Scenario (issue #1827): when an exhausted entry is the last entry in the
// chain, it keeps waiting for its reset and retries there instead of failing
// the Task.
func TestLastChainEntryKeepsWaitingAfterRepeatedRateLimits(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	// Start on entry 2 (last entry of implementer narrow) while entry 1 rests for 2h.
	upsertGatewayCooling(w, "/v1/responses", "codex-subscription/gpt-6.2-sol", t0.Add(2*time.Hour))
	task := w.tasks(NewTask{Ref: "role", Kind: "narrow", Spec: "last entry waits"})[0]

	created := w.schedule().Created
	require.Len(t, created, 1)
	d1 := w.dispatchOf(created[0])
	require.Equal(t, "claude-subscription/claude-opus-5-5", d1.Model)

	reset1 := t0.Add(4 * time.Minute)
	upsertGatewayCooling(w, "/v1/messages", d1.Model, reset1)
	require.NoError(t, w.finish(w.begin(d1.ID), Outcome{Class: FailureRateLimited, ResetsAt: &reset1}))
	require.Empty(t, w.schedule().Created)

	w.advance(4*time.Minute + 5*time.Second)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	d2 := w.dispatchOf(created[0])
	require.Equal(t, "claude-subscription/claude-opus-5-5", d2.Model)

	reset2 := t0.Add(16 * time.Minute)
	upsertGatewayCooling(w, "/v1/messages", d2.Model, reset2)
	require.NoError(t, w.finish(w.begin(d2.ID), Outcome{Class: FailureRateLimited, ResetsAt: &reset2}))
	require.Empty(t, w.schedule().Created)

	// After reset2 passes, entry 2 is still the last usable entry (entry 1 still
	// rests for 2h), so it retries entry 2 and never fails the Task.
	w.advance(12 * time.Minute)
	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	d3 := w.dispatchOf(created[0])
	assert.Equal(t, "claude-subscription/claude-opus-5-5", d3.Model)
	assert.Equal(t, TaskRunning, w.task(task.ID).Status)
}
