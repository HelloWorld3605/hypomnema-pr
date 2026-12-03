package orchestration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Scenarios (issue #1802): the control plane finishes a Run by itself once every Task ended and every pull request
// found for them merged or closed, and the Run was quiet for autoFinishAfter; it stays open while a pull request is
// open, a question to the owner is open, or a review stall is active.

// prRun is a Run of a repository whose one Task succeeded and whose pull request the pass found; read answers
// with the state that the test sets.
type prRun struct {
	w     *world
	task  Task
	state *githost.RequestState
	read  ReadPullRequest
}

func newPRRun(t *testing.T, w *world) prRun {
	t.Helper()

	ctx := t.Context()
	chat, err := w.s.CreateChat(ctx, "", "Ship the fix")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Ship", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Spec: "fix the bug"})[0]
	_, c := w.start(task.ID)
	done := success("Auto-merge on.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))

	state := &githost.RequestState{Status: githost.RequestOpen, Head: "b5abccde5aee", AutoMerge: true}
	found := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}

	return prRun{w: w, task: task, state: state, read: func(context.Context, FollowedRequest) (
		githost.Request, githost.RequestState, error,
	) {
		return found, *state, nil
	}}
}

// follow reads the pull request once, as the minute's pass does.
func (p prRun) follow(t *testing.T) {
	t.Helper()
	require.NoError(t, p.w.s.FollowPullRequests(t.Context(), p.read, true))
}

func (w *world) sweep(t *testing.T) []string {
	t.Helper()

	done, err := w.s.FinishSettledRuns(t.Context())
	require.NoError(t, err)

	return done
}

func (w *world) runStatus(t *testing.T, id string) RunStatus {
	t.Helper()

	r, err := w.s.GetRun(t.Context(), id)
	require.NoError(t, err)

	return r.Status
}

func (w *world) finishedEvents(t *testing.T, id string) int {
	t.Helper()

	var n int
	require.NoError(t, w.db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM events WHERE run_id = ? AND kind = 'run.finished'`, id).Scan(&n))

	return n
}

func TestARunFinishesWhenItsLastPullRequestMergesOrCloses(t *testing.T) {
	t.Parallel()

	for _, status := range []githost.RequestStatus{githost.RequestMerged, githost.RequestClosed} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			p := newPRRun(t, w)

			p.follow(t)
			w.advance(autoFinishAfter)
			assert.Empty(t, w.sweep(t), "its pull request is open")
			assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

			*p.state = githost.RequestState{Status: status, Head: "0c0ffee1"}
			p.follow(t)
			assert.Empty(t, w.sweep(t), "the coordinator was just woken: the Run is not quiet yet")

			w.advance(autoFinishAfter)
			assert.Equal(t, []string{w.run.ID}, w.sweep(t))
			assert.Equal(t, RunFinished, w.runStatus(t, w.run.ID))
			assert.Equal(t, 1, w.finishedEvents(t, w.run.ID))

			assert.Empty(t, w.sweep(t), "a finished Run is not finished again")
			assert.Equal(t, 1, w.finishedEvents(t, w.run.ID))
		})
	}
}

func TestACoordinatorThatActsWithinTheQuietTimeKeepsTheRunOpen(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)

	w.advance(autoFinishAfter / 2)
	next := w.tasks(NewTask{Ref: "next", Profile: "implementer", Spec: "the follow-up"})[0]
	w.advance(autoFinishAfter - 1)
	assert.Empty(t, w.sweep(t), "a Task is unfinished")

	w.succeed(next.ID, "done")
	w.advance(autoFinishAfter / 2)
	assert.Empty(t, w.sweep(t), "the new Task's end started the quiet time again")

	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
}

func TestARunStaysOpenWhileAQuestionToTheOwnerIsOpen(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)

	d, err := store.New(w.db).LastDispatchOfTask(t.Context(), p.task.ID)
	require.NoError(t, err)
	require.NoError(t, store.New(w.db).InsertQuestion(t.Context(), store.InsertQuestionParams{
		ID: "qst_open", DispatchID: d.ID, TaskID: p.task.ID, RunID: w.run.ID, Mode: "gate", AddressedTo: "owner",
		Text: "Which one?", Options: "[]", More: "[]", Now: w.clock.now.UnixMilli(),
	}))

	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t))
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
}

func TestARunStaysOpenWhileAReviewStallIsActive(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	chat, err := w.s.CreateChat(t.Context(), "", "Review a PR")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(t.Context(), NewRun{Objective: "Review", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)
	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewPR + "\n\nReview the change."})[0]
	finishReview(w, review.ID, "**Verdict:** `incorrect`\nMergeable: MERGEABLE\nMerge state: BLOCKED\nChecks: FAILING\n"+
		"Findings: test regression", nil)

	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "the Run waits after an incorrect verdict")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

	w.tasks(NewTask{Ref: "fix", Spec: "Fix the PR"})
	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "the fix is unfinished")
}

func TestARunWithoutAPullRequestFinishesWhenItsLastTaskEnds(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	assert.Empty(t, w.sweep(t), "a Run with no Task is not finished")

	task := w.tasks(NewTask{Ref: "a", Spec: "do it"})[0]
	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "its Task has not ended")

	w.succeed(task.ID, "done")
	assert.Empty(t, w.sweep(t), "just ended")

	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
	assert.Equal(t, RunFinished, w.runStatus(t, w.run.ID))
}

func TestTheSweepFinishesARunLeftOpenAndLeavesOneThatDoesNotQualify(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	left := w.run
	w.succeed(w.tasks(NewTask{Ref: "a", Spec: "do it"})[0].ID, "done")

	p := newPRRun(t, w)
	p.follow(t)
	waiting := w.run

	w.advance(30 * 24 * autoFinishAfter)
	assert.Equal(t, []string{left.ID}, w.sweep(t))
	assert.Equal(t, RunFinished, w.runStatus(t, left.ID))
	assert.Equal(t, RunOpen, w.runStatus(t, waiting.ID), "its pull request is open")
}

func TestAManualFinishOrCancelStillWorksAndTheSweepDoesNotDoubleTheEvent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	finished := w.run
	w.succeed(w.tasks(NewTask{Ref: "a", Spec: "do it"})[0].ID, "done")
	require.NoError(t, w.s.FinishRun(t.Context(), finished.ID))

	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t))
	assert.Equal(t, 1, w.finishedEvents(t, finished.ID))

	w.run = newRun(t, w.s)
	canceled := w.run
	w.succeed(w.tasks(NewTask{Ref: "b", Spec: "do it"})[0].ID, "done")
	require.NoError(t, w.s.CancelRun(t.Context(), canceled.ID))
	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t))
	assert.Equal(t, RunCanceled, w.runStatus(t, canceled.ID))
}
