package orchestration

import (
	"encoding/json"
	"strings"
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
architect:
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

// applyBroad gives the implementer's broad kind the entries, the rest as fiveEntryRouting has it.
func applyBroad(t *testing.T, w *world, entries string) {
	t.Helper()
	start := strings.Index(fiveEntryRouting, "  broad:")
	end := strings.Index(fiveEntryRouting, "  narrow:")
	routing := fiveEntryRouting[:start] + "  broad:\n" + entries + fiveEntryRouting[end:]
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), routing))
}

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

// createdPayload is the payload of the dispatch.created event of a Dispatch.
func (w *world) createdPayload(dispatchID string) map[string]any {
	w.t.Helper()
	var raw string
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		"SELECT payload FROM events WHERE kind = 'dispatch.created' AND dispatch_id = ?", dispatchID).Scan(&raw))
	var out map[string]any
	require.NoError(w.t, json.Unmarshal([]byte(raw), &out))
	return out
}

// Scenario (issue #1997, review of PR #2006): a Dispatch whose lease is kept but that sends no progress for 300 s
// ends worker_error and the Task runs on the next entry.
func TestSilentDispatchFallsBackAfterFiveMinutes(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	task := w.tasks(NewTask{Ref: "silent", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	call := w.begin(first.ID)

	for range 5 {
		w.advance(WorkerErrorFirstProgress / 5)
		w.heartbeat(call)
		w.alive(w.node)
	}
	assert.Equal(t, []string{first.ID}, w.reap().Lost)
	got := w.dispatchOf(first.ID)
	assert.Equal(t, DispatchFailed, got.Status)
	assert.Equal(t, FailureWorkerError, got.FailureClass)
	assert.Equal(t, TaskReady, w.task(task.ID).Status)

	w.alive(w.node)
	next := w.schedule().Created
	require.Len(t, next, 1)
	assert.Equal(t, "claude-subscription/claude-opus-5-5", w.dispatchOf(next[0]).Model)
}

// Scenario (issue #1997, review of PR #2006): both entries of a role failed lately; another Task of that role and
// kind waits instead of starting on the entry that failed.
func TestTaskWaitsWhenEveryEntryItCouldTakeFailedLately(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	applyBroad(t, w, `    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
`)
	w.tasks(NewTask{Ref: "a", Spec: "a"})
	failWorkerError(t, w)
	w.alive(w.node)
	failWorkerError(t, w)

	b := w.tasks(NewTask{Ref: "b", Spec: "b"})[0]
	w.advance(time.Second)
	w.alive(w.node)
	assert.Empty(t, w.schedule().Created)
	assert.Equal(t, TaskReady, w.task(b.ID).Status)

	w.advance(WorkerErrorEntryCooldown)
	w.alive(w.node)
	assert.NotEmpty(t, w.schedule().Created)
}

// Scenario (issue #1997, review of PR #2006): the fourth failure on the last entry of the chain fails the Task, with
// no retry, though no entry is left to move to.
func TestFourthWorkerErrorAtTheLastEntryFailsTheTask(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	applyBroad(t, w, `    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}
    - {runtime: omp, provider: opencode-go, model: hy4-flash-free}
`)
	task := w.tasks(NewTask{Ref: "last", Spec: "work"})[0]
	for range 4 {
		failWorkerError(t, w)
		w.alive(w.node)
	}
	got := w.task(task.ID)
	assert.Equal(t, TaskFailed, got.Status)
	assert.Zero(t, got.FailureCount)
}

// Scenario (issue #1997, review of PR #2006): a Dispatch that resumed from an answered Gate carries the owner's
// answer; its worker_error does not hand the Task to another model, which would not get that answer.
func TestGateAnsweredDispatchDoesNotFallBack(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	task := w.tasks(NewTask{Ref: "gate", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	gate := Ask{Text: "Merge it?", Options: []Option{{Label: "yes"}, {Label: "no"}}, To: AddressOwner}
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Gate: &gate, Result: Result{Summary: "ready"}}))
	open, err := w.s.ListQuestions(t.Context(), QuestionFilter{AddressedTo: AddressOwner, Status: QuestionOpen})
	require.NoError(t, err)
	require.Len(t, open, 1)
	_, err = w.s.AnswerQuestion(t.Context(), open[0].ID, AddressOwner, Answer{Option: choice(1)})
	require.NoError(t, err)

	w.alive(w.node)
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.NoError(t, w.finish(w.begin(second.ID), Outcome{Class: FailureWorkerError}))

	assert.Equal(t, 1, w.task(task.ID).FailureCount, "counted as a failure, not moved")
	w.advance(BackoffMax * 2)
	w.alive(w.node)
	for _, id := range w.schedule().Created {
		assert.Equal(t, second.Model, w.dispatchOf(id).Model)
	}
}

// Scenario (issue #1997, review of PR #2006): the next entry rests after another Task's failure, a later entry runs,
// and the event still records the move and why.
func TestHandoffIsRecordedWhenTheNextEntryIsResting(t *testing.T) {
	t.Parallel()

	w := fiveEntryWorld(t)
	tasks := w.tasks(NewTask{Ref: "t", Spec: "t"}, NewTask{Ref: "z", Spec: "z"})
	created := w.schedule().Created
	require.Len(t, created, 2)
	byTask := map[string]Dispatch{}
	for _, id := range created {
		d := w.dispatchOf(id)
		byTask[d.TaskID] = d
	}
	require.Len(t, byTask, 2)
	fail := func(d Dispatch) {
		require.NoError(t, w.finish(w.begin(d.ID), Outcome{Class: FailureWorkerError}))
	}

	// z fails on entry 1, then on entry 2: entry 2 rests. t, still running on entry 1, then fails.
	fail(byTask[tasks[1].ID])
	w.alive(w.node)
	next := w.schedule().Created
	require.Len(t, next, 1)
	second := w.dispatchOf(next[0])
	require.Equal(t, "claude-subscription/claude-opus-5-5", second.Model)
	fail(second)
	fail(byTask[tasks[0].ID])

	w.alive(w.node)
	var got Dispatch
	for _, id := range w.schedule().Created {
		if d := w.dispatchOf(id); d.TaskID == tasks[0].ID {
			got = d
		}
	}
	require.NotEmpty(t, got.ID)
	assert.Equal(t, "opencode-go/deepseek-v4.1-flash", got.Model, "entry 2 rests")
	assert.Equal(t, map[string]any{"from": "codex-subscription/gpt-6.2-sol", "to": "opencode-go/deepseek-v4.1-flash",
		"reason": ChainHandoffWorkerError}, w.createdPayload(got.ID)["chain_handoff"])
}

// Scenario (From: OpenClaw f8d65cf0a, src/agents/cli-runner/execute.ts:631-637): a Dispatch that already started
// a tool call cannot fall back to another model on worker_error or timeout, because replaying on a fallback model
// could repeat those tool side-effects. It counts a failure and stays on its model instead.
func TestWorkerErrorAfterToolCallDoesNotFallBack(t *testing.T) {
	t.Parallel()

	t.Run("worker_error after tool_call stays on same model", func(t *testing.T) {
		t.Parallel()

		w := fiveEntryWorld(t)
		task := w.tasks(NewTask{Ref: "tool-err", Spec: "work"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		call := w.begin(first.ID)

		_, err := w.s.AddItems(t.Context(), w.node.ID, first.ID, []Item{
			{Seq: 1, Kind: ItemToolCall, Tool: "bash", Input: json.RawMessage(`{"cmd":"deploy.sh"}`)},
		})
		require.NoError(t, err)
		require.NoError(t, w.finish(call, Outcome{Class: FailureWorkerError,
			Result: Result{Summary: "stopped without finish"}}))

		assert.Equal(t, 1, w.task(task.ID).FailureCount, "counted as a failure, not moved to a fallback model")
		w.advance(BackoffMax * 2)
		w.alive(w.node)
		next := w.schedule().Created
		require.Len(t, next, 1)
		assert.Equal(t, first.Model, w.dispatchOf(next[0]).Model)
	})

	t.Run("first-prompt timeout after started tool_call does not fall back", func(t *testing.T) {
		t.Parallel()

		w := fiveEntryWorld(t)
		task := w.tasks(NewTask{Ref: "tool-timeout", Spec: "work"})[0]
		created := w.schedule().Created
		require.Len(t, created, 1)
		first := w.dispatchOf(created[0])
		call := w.begin(first.ID)

		// A tool_call was started (with no successful tool_result yet, so progress_at == started_at).
		_, err := w.s.AddItems(t.Context(), w.node.ID, first.ID, []Item{
			{Seq: 1, Kind: ItemToolCall, Tool: "bash", Input: json.RawMessage(`{"cmd":"long-cmd"}`)},
		})
		require.NoError(t, err)
		for range 5 {
			w.advance(WorkerErrorFirstProgress / 5)
			w.heartbeat(call)
			w.alive(w.node)
		}
		assert.Equal(t, []string{first.ID}, w.reap().Lost)
		assert.Equal(t, 1, w.task(task.ID).FailureCount, "counted as a failure, not moved to a fallback model")

		w.advance(BackoffMax * 2)
		w.alive(w.node)
		next := w.schedule().Created
		require.Len(t, next, 1)
		assert.Equal(t, first.Model, w.dispatchOf(next[0]).Model)
	})
}
