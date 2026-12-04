package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fiveEntryRouting gives the implementer's broad kind five entries, the other roles and kinds one each.
const fiveEntryRouting = `
implementer:
  broad:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}
    - {runtime: omp, provider: opencode-go, model: glm-5.3-flash}
    - {runtime: omp, provider: opencode-go, model: hy4-flash-free}
  narrow: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  quick: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
planner:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  narrow: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  quick: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
explorer:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
  narrow: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
  quick: [{runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}]
reviewer:
  broad: [{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol},
    {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  narrow: [{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol},
    {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
  quick: [{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol},
    {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]
`

func fiveEntryWorld(t *testing.T) *world {
	t.Helper()
	w := roleWorld(t)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), fiveEntryRouting))
	return w
}

// failWorkerError runs the Task's next Dispatch and ends it worker_error; it returns that Dispatch.
func failWorkerError(t *testing.T, w *world) Dispatch {
	t.Helper()
	created := w.schedule().Created
	require.Len(t, created, 1)
	d := w.dispatchOf(created[0])
	require.NoError(t, w.finish(w.begin(d.ID), Outcome{Class: FailureWorkerError,
		Result: Result{Summary: "stopped without finish"}}))
	return d
}

// Scenario (issue #1997): a worker_error moves the Task to the next entry of its chain, three times, without
// counting toward the breaker; the fourth failure ends the Task.
func TestWorkerErrorFallsBackDownTheChainThenFails(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	task := w.tasks(NewTask{Ref: "chain", Spec: "work"})[0]

	want := []string{"codex-subscription/gpt-6.2-sol", "claude-subscription/claude-opus-5-5",
		"opencode-go/deepseek-v4.1-flash", "opencode-go/glm-5.3-flash"}
	for i, model := range want {
		d := failWorkerError(t, w)
		assert.Equal(t, model, d.Model, "attempt %d", i+1)
		require.NotNil(t, d.ChainEntry)
		assert.Equal(t, i+1, *d.ChainEntry)
		// Each fallback begins after the failed entry's cooldown, as the Task itself is not delayed by a back-off.
		w.alive(w.node)
		if i < len(want)-1 {
			assert.Equal(t, TaskReady, w.task(task.ID).Status, "attempt %d", i+1)
		}
	}
	assert.Equal(t, TaskFailed, w.task(task.ID).Status)
}

// Scenario (issue #1997): the entry that failed is skipped by another Task of the same role and kind for a minute.
func TestFailedEntryIsSkippedForAMinuteByOtherTasks(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	w.tasks(NewTask{Ref: "a", Spec: "a"})
	first := failWorkerError(t, w)
	require.Equal(t, "codex-subscription/gpt-6.2-sol", first.Model)

	// Task a moves on, to entry 2; other tasks must not start on entry 1.
	w.tasks(NewTask{Ref: "b", Spec: "b"})
	w.alive(w.node)
	var models []string
	for _, id := range w.schedule().Created {
		models = append(models, w.dispatchOf(id).Model)
	}
	require.Len(t, models, 2)
	assert.NotContains(t, models, "codex-subscription/gpt-6.2-sol")

	w.advance(WorkerErrorEntryCooldown + time.Second)
	w.alive(w.node)
	w.tasks(NewTask{Ref: "c", Spec: "c"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, "codex-subscription/gpt-6.2-sol", w.dispatchOf(created[0]).Model)
}

// Scenario (issue #1997): a Dispatch the owner stopped is canceled, never moved to another entry.
func TestCanceledDispatchDoesNotFallBack(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	task := w.tasks(NewTask{Ref: "stop", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	d := w.dispatchOf(created[0])
	call := w.begin(d.ID)
	require.NoError(t, w.s.CancelTask(t.Context(), task.ID))
	require.NoError(t, w.finish(call, Outcome{Class: FailureWorkerError}))

	assert.Equal(t, TaskCanceled, w.task(task.ID).Status)
	w.alive(w.node)
	assert.Empty(t, w.schedule().Created)
}
