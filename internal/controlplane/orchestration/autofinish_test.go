package orchestration

import (
	"context"
	"testing"
	"time"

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
	chat  string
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

	return prRun{chat: chat.ID, w: w, task: task, state: state, read: func(context.Context, FollowedRequest) (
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

// deliver wakes the Run's chat and gives pi everything, as a coordinator that is idle does.
func (p prRun) deliver(t *testing.T) {
	t.Helper()

	_, err := p.w.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.NoError(t, p.w.s.MarkDelivered(t.Context(), p.chat, 1<<40))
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
			p.deliver(t)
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
	p.deliver(t)

	w.advance(autoFinishAfter / 2)
	next := w.tasks(NewTask{Ref: "next", Profile: "implementer", Spec: "the follow-up"})[0]
	w.advance(autoFinishAfter - 1)
	assert.Empty(t, w.sweep(t), "a Task is unfinished")

	w.succeed(next.ID, "done")
	p.follow(t)
	p.deliver(t)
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

// Review round 1 of PR #1810: a Run never finishes while work may still come.

func TestARunStaysOpenWhileAWakeOfTheCoordinatorIsNotDelivered(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)

	_, err := w.s.WakeChats(t.Context())
	require.NoError(t, err)
	w.advance(10 * autoFinishAfter)
	assert.Empty(t, w.sweep(t), "the Bot is busy: the wake waits in its queue, and its next Task must be accepted")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

	require.NoError(t, w.s.MarkDelivered(t.Context(), p.chat, 1<<40))
	assert.Empty(t, w.sweep(t), "the turn it starts is quiet time that starts now")

	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
}

func TestASweepAfterAStopBeforeTheFirstLookupLeavesTheRunOpen(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)

	w.advance(time.Hour)
	assert.Empty(t, w.sweep(t), "the branch's pull request was not looked up yet")

	p.follow(t)
	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
}

func TestAPullRequestNamedByEvidenceThatIsNotFollowedKeepsTheRunOpen(t *testing.T) {
	t.Parallel()

	const pr = "https://github.com/kl3inIT/hypomnema/pull/1802"

	w := newWorld(t)
	ctx := t.Context()
	chat, err := w.s.CreateChat(ctx, "", "Ship")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Ship", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)
	task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Spec: "fix"})[0]
	_, c := w.start(task.ID)
	require.NoError(t, w.finish(c, withPR(success("Waited for the checks."), pr)))

	noToken := func(context.Context, FollowedRequest) (githost.Request, githost.RequestState, error) {
		return githost.Request{}, githost.RequestState{}, ErrCannotFollow
	}
	require.NoError(t, w.s.FollowPullRequests(ctx, noToken, true))
	_, err = w.s.WakeChats(ctx)
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(ctx, chat.ID, 1<<40))

	w.advance(24 * time.Hour)
	assert.Empty(t, w.sweep(t), "the control plane could not read it: the coordinator or the owner finishes the Run")
}

func TestACanceledFollowUpDoesNotHideTheOpenPullRequestOfItsSucceededDispatch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	p.state.Failed = []string{"Required"}
	p.follow(t)
	require.Equal(t, TaskReady, w.task(p.task.ID).Status, "the author was sent a follow-up")
	require.NoError(t, w.s.CancelTask(t.Context(), p.task.ID))
	p.deliver(t)

	w.advance(24 * time.Hour)
	assert.Empty(t, w.sweep(t), "its pull request is still open")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
}

func TestTheWaitForTheCIOnTheBaseDoesNotHoldARunForEver(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	*p.state = githost.RequestState{
		Status: githost.RequestMerged, Head: "0c0ffee1", Base: "main", MergeCommit: "ABC123def",
	}
	p.follow(t)
	p.deliver(t)

	w.advance(mergedCIHold / 2)
	assert.Empty(t, w.sweep(t), "the base's CI may still tell")

	w.advance(mergedCIHold)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t), "a base that runs no CI for the commit")
}

func TestAReopenedPullRequestIsOpenAgainAndFollowedAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	*p.state = githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}
	p.follow(t)
	p.deliver(t)

	r := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
	n, err := w.s.ReopenPullRequest(t.Context(), r)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	n, err = w.s.ReopenPullRequest(t.Context(), r)
	require.NoError(t, err)
	assert.Zero(t, n, "once")
	p.deliver(t)

	w.advance(24 * time.Hour)
	assert.Empty(t, w.sweep(t), "it is open again")

	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t), "followed again, it merged")
}

// Review round 2 of PR #1810: a pull request found for a Dispatch is still settled after its Task ended other than
// succeeded, so the Run does not stay open for ever.

func TestATrackedPullRequestSettlesAfterItsFollowUpIsCanceled(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	p.state.Failed = []string{"Required"}
	p.follow(t)
	require.Equal(t, TaskReady, w.task(p.task.ID).Status, "the author was sent a follow-up")
	require.NoError(t, w.s.CancelTask(t.Context(), p.task.ID))
	p.deliver(t)

	w.advance(24 * time.Hour)
	assert.Empty(t, w.sweep(t), "its pull request is still open")

	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t), "the pull request found before the cancel is read and settled")
	assert.Equal(t, RunFinished, w.runStatus(t, w.run.ID))
}

// Issue #1843: a stale closed poll must not overwrite a reopened pull request, and the startup sweep must wake the
// coordinator before finishing a Run.

func TestAStaleClosedPollDoesNotOverwriteAReopenedPullRequestOfAnEndedTask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	ctx := t.Context()

	p.state.Failed = []string{"Required"}
	p.follow(t)
	require.Equal(t, TaskReady, w.task(p.task.ID).Status, "the author was sent a follow-up")
	require.NoError(t, w.s.CancelTask(ctx, p.task.ID))
	p.deliver(t)

	d, err := store.New(w.db).LastDispatchOfTask(ctx, p.task.ID)
	require.NoError(t, err)

	req := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
	closed := githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}

	// First race: while the minute poll is reading the host (before any close), the App records closed then reopened,
	// and the poll returns the stale closed state.
	staleClosedDuringReopen := func(ctx context.Context, _ FollowedRequest) (
		githost.Request, githost.RequestState, error,
	) {
		n, err := w.s.SettleClosedPullRequest(ctx, req, closed)
		require.NoError(t, err)
		require.Equal(t, 1, n)

		n, err = w.s.ReopenPullRequest(ctx, req)
		require.NoError(t, err)
		require.Equal(t, 1, n)

		return req, closed, nil
	}

	require.NoError(t, w.s.FollowPullRequests(ctx, staleClosedDuringReopen, true))

	states, err := store.New(w.db).PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
		TaskID: nullString(p.task.ID), DispatchID: nullString(d.ID),
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"failed", "closed", "reopened"}, states, "stale closed poll must not overwrite reopened")

	p.deliver(t)
	*p.state = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1"}
	p.follow(t)
	w.advance(24 * time.Hour)
	assert.Empty(t, w.sweep(t), "the pull request is open again, so the Run stays open")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

	// Second race: already reopened before the poll started; another close+reopen occurs during the poll.
	require.NoError(t, w.s.FollowPullRequests(ctx, staleClosedDuringReopen, true))

	states, err = store.New(w.db).PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
		TaskID: nullString(p.task.ID), DispatchID: nullString(d.ID),
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"failed", "closed", "reopened", "closed", "reopened"}, states,
		"stale closed poll must not overwrite a second reopen either")

	p.deliver(t)
	w.advance(24 * time.Hour)
	assert.Empty(t, w.sweep(t))
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

	// A genuine close with no concurrent reopen still settles and finishes the Run.
	*p.state = closed
	p.follow(t)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
	assert.Equal(t, RunFinished, w.runStatus(t, w.run.ID))
}

func TestAStaleClosedPollDoesNotOverwriteAReopenedFollowedPullRequest(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	ctx := t.Context()

	p.follow(t)
	p.deliver(t)

	d, err := store.New(w.db).LastDispatchOfTask(ctx, p.task.ID)
	require.NoError(t, err)

	req := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
	closed := githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}

	staleClosedDuringReopen := func(ctx context.Context, _ FollowedRequest) (
		githost.Request, githost.RequestState, error,
	) {
		n, err := w.s.SettleClosedPullRequest(ctx, req, closed)
		require.NoError(t, err)
		require.Equal(t, 1, n)

		n, err = w.s.ReopenPullRequest(ctx, req)
		require.NoError(t, err)
		require.Equal(t, 1, n)

		return req, closed, nil
	}

	require.NoError(t, w.s.FollowPullRequests(ctx, staleClosedDuringReopen, true))

	states, err := store.New(w.db).PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
		TaskID: nullString(p.task.ID), DispatchID: nullString(d.ID),
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"closed", "reopened"}, states, "stale closed poll must not overwrite reopened")

	p.deliver(t)
	w.advance(24 * time.Hour)
	assert.Empty(t, w.sweep(t), "the pull request is open again, so the Run stays open")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
}

func TestAStartupSweepWakesTheCoordinatorBeforeFinishingTheRun(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	ctx := t.Context()

	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)
	// Simulate a stop right after the merge event was recorded, before WakeChats wrote the wake-up.
	w.advance(10 * autoFinishAfter)

	assert.Empty(t, w.sweep(t), "the startup sweep writes pending wakes first and leaves the Run open")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

	require.NoError(t, w.s.MarkDelivered(ctx, p.chat, 1<<40))
	assert.Empty(t, w.sweep(t), "the quiet window starts when the wake is delivered")

	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
	assert.Equal(t, RunFinished, w.runStatus(t, w.run.ID))
}
