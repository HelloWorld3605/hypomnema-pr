package orchestration

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Scenarios (issue #2101): every pull request found for a Dispatch of an open Run is read until it merged or
// closed, whichever Dispatch found it and however its Task ended, so the Run finishes once its pull requests did.
// One the control plane cannot read stops holding the Run after lookupUnreadableAfter tries, and the finish names it.

const fixPR = "https://github.com/kl3inIT/hypomnema/pull/1802"

// fakeHost is a GitHub that knows the pull requests of the Run's repository by number: a read of one answers its
// state; a lookup of a branch finds branchPR while it is open. cannot answers every read with ErrCannotFollow.
type fakeHost struct {
	states   map[int]githost.RequestState
	branchPR int
	cannot   bool
	// exact counts the reads of a pull request by its number, not by a branch.
	exact int
}

func (h *fakeHost) read(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
	if h.cannot {
		return githost.Request{}, githost.RequestState{}, ErrCannotFollow
	}

	repo := githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}

	if f.Hint != nil {
		h.exact++

		st, ok := h.states[f.Hint.Number]
		if !ok {
			return githost.Request{}, githost.RequestState{}, fmt.Errorf("github.com answered HTTP 404 about a pull request")
		}

		return githost.Request{Repo: repo, Number: f.Hint.Number}, st, nil
	}

	st, ok := h.states[h.branchPR]
	if !ok || st.Status != githost.RequestOpen {
		return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
	}

	return githost.Request{Repo: repo, Number: h.branchPR}, st, nil
}

func (h *fakeHost) follow(t *testing.T, w *world) {
	t.Helper()
	require.NoError(t, w.s.FollowPullRequests(t.Context(), h.read, true))
}

// fixRound is a Run whose Task found pull request 1802 on its first Dispatch, failed a required check, and was sent
// a follow-up: a fix round, whose Dispatch has not started.
func fixRound(t *testing.T, w *world) (prRun, *fakeHost) {
	t.Helper()

	p := newPRRun(t, w)
	h := &fakeHost{
		states:   map[int]githost.RequestState{1802: {Status: githost.RequestOpen, Head: "b5abccde5aee", AutoMerge: true}},
		branchPR: 1802,
	}
	st := h.states[1802]
	st.Failed = []string{"Required"}
	h.states[1802] = st
	h.follow(t, w)
	require.Equal(t, TaskReady, w.task(p.task.ID).Status, "the author was sent a follow-up")
	p.deliver(t)

	return p, h
}

// endRound runs the fix round's Dispatch to success, with no pull request in its evidence.
func endRound(t *testing.T, w *world, task Task) {
	t.Helper()

	// The round takes a while: the pull requests read before it are due to be read again.
	w.advance(lookupReadAgain)

	_, c := w.start(task.ID)
	done := success("Fixed; auto-merge on.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))
}

func TestARunFinishesWhenThePullRequestOfAnEarlierDispatchMergedBeforeAnyRead(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := fixRound(t, w)

	// The fix round pushed, auto-merge landed the pull request, and only then did the Dispatch end: its branch has
	// no open pull request, so the followed pass finds none for its last Dispatch.
	h.states[1802] = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	endRound(t, w, p.task)

	h.follow(t, w)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t), "one pass and the quiet time")
	assert.Equal(t, RunFinished, w.runStatus(t, w.run.ID))
}

func TestARunFinishesWhenItsLastDispatchFoundAnotherPullRequest(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := fixRound(t, w)

	// The fix round opened another pull request, 1803, and closed 1802; both are then merged or closed.
	h.states[1802] = githost.RequestState{Status: githost.RequestClosed, Head: "b5abccde5aee"}
	h.states[1803] = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1"}
	h.branchPR = 1803
	endRound(t, w, p.task)
	h.follow(t, w)
	p.deliver(t)

	h.states[1803] = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	w.advance(lookupReadAgain)
	h.follow(t, w)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
}

func TestAnOpenPullRequestOfAnEarlierDispatchKeepsTheRunOpenUntilItMerges(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := fixRound(t, w)

	// The fix round pushed to another branch: its lookup finds nothing, while 1802 is still open.
	h.states[1802] = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1"}
	h.branchPR = 0
	endRound(t, w, p.task)

	for range 3 {
		h.follow(t, w)
		p.deliver(t)
		w.advance(24 * 60 * lookupReadAgain)
	}

	assert.Empty(t, w.sweep(t), "its pull request is open")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

	h.states[1802] = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	h.follow(t, w)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
}

func TestAReopenedPullRequestOfAnEarlierDispatchKeepsTheRunOpen(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := fixRound(t, w)

	h.states[1802] = githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}
	h.branchPR = 0
	endRound(t, w, p.task)
	h.follow(t, w)
	p.deliver(t)

	n, err := w.s.ReopenPullRequest(t.Context(),
		githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802})
	require.NoError(t, err)
	require.Equal(t, 1, n, "the closed escalation this pass wrote is the one a reopening undoes")
	p.deliver(t)

	h.states[1802] = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1"}
	w.advance(24 * 60 * lookupReadAgain)
	h.follow(t, w)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Empty(t, w.sweep(t), "it is open again")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
}

func TestARunWhoseTaskIsStillAtWorkDoesNotFinishWhenItsPullRequestMerged(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := fixRound(t, w)

	h.states[1802] = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	w.advance(lookupReadAgain)
	h.follow(t, w)
	p.deliver(t)
	assert.Equal(t, "merged", lastPullRequestState(t, w), "the merge is recorded on the Dispatch that found it")

	reads := h.exact
	w.advance(lookupReadAgain)
	h.follow(t, w)
	assert.Equal(t, reads, h.exact, "a pull request its Run saw merged is not read again")

	w.advance(24 * 60 * lookupReadAgain)
	assert.Empty(t, w.sweep(t), "its fix round has not run")
	assert.Equal(t, TaskReady, w.task(p.task.ID).Status)

	_, c := w.start(p.task.ID)
	w.advance(24 * 60 * lookupReadAgain)
	assert.Empty(t, w.sweep(t), "its fix round is running")

	done := success("Nothing left: it merged.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))
	h.follow(t, w)
	p.deliver(t)
	w.advance(lookUpWindow + autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
}

func TestAPullRequestTheControlPlaneCannotReadStopsHoldingTheRunAfterItsTries(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	h := &fakeHost{
		states:   map[int]githost.RequestState{1802: {Status: githost.RequestOpen, Head: "b5abccde5aee"}},
		branchPR: 1802,
	}
	h.follow(t, w)
	p.deliver(t)

	// The repository's token is removed: the followed pass says once that it cannot follow it.
	h.cannot = true
	w.advance(lookupReadAgain)

	for try := 1; try < lookupUnreadableAfter; try++ {
		h.follow(t, w)
		p.deliver(t)
		w.advance(lookupRetryAfter)
		assert.Empty(t, w.sweep(t), "try %d: it may still be read", try)
	}

	assert.Empty(t, finishedPayload(t, w))

	h.follow(t, w)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t), "unreadable after its tries, it no longer holds the Run")
	assert.Equal(t, []any{fixPR}, finishedPayload(t, w)["unreadable_pull_requests"], "the finish names it")
	wakes := undeliveredWakes(t, w, p.chat)
	require.NotEmpty(t, wakes)
	assert.Contains(t, wakes[len(wakes)-1], "could not read its pull requests "+fixPR, "and tells the coordinator")
}

func TestAReadThatSucceedsAgainStartsTheTriesOver(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := fixRound(t, w)
	h.branchPR = 0
	endRound(t, w, p.task)

	for round := range 3 {
		h.cannot = round%2 == 0

		for range lookupUnreadableAfter - 1 {
			h.follow(t, w)
			p.deliver(t)
			w.advance(lookupRetryAfter)
		}
	}

	assert.Empty(t, w.sweep(t), "never unreadable for lookupUnreadableAfter tries in a row: its open state holds")
}

func TestAPassReadsAtMostItsBoundOfPullRequests(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	var err error
	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Ship", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	h := &fakeHost{states: map[int]githost.RequestState{}}
	q := store.New(w.db)
	n := lookupReadsPerPass + 1

	for i := range n {
		task := w.tasks(NewTask{Ref: fmt.Sprintf("t%d", i), Profile: "implementer", Spec: "fix"})[0]
		w.succeed(task.ID, "done")

		d, err := q.LastDispatchOfTask(ctx, task.ID)
		require.NoError(t, err)
		require.NoError(t, q.NotePullRequestLookup(ctx, store.NotePullRequestLookupParams{
			DispatchID: d.ID, Url: fmt.Sprintf("https://github.com/kl3inIT/hypomnema/pull/%d", 3000+i),
			Now: w.clock.now.UnixMilli(),
		}))
		h.states[3000+i] = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1"}

		// A fix round of each, not started: no other pass reads the pull request of its first Dispatch.
		_, err = w.s.FollowUpTask(ctx, task.ID, AddressCoordinator, "one more change")
		require.NoError(t, err)
	}

	h.follow(t, w)
	assert.Equal(t, lookupReadsPerPass, h.exact, "the first pass reads its bound")

	h.follow(t, w)
	assert.Equal(t, n, h.exact, "the next pass reads the one left; the others are not due again yet")

	w.advance(lookupReadAgain)
	h.follow(t, w)
	assert.Equal(t, n+lookupReadsPerPass, h.exact, "once due again, the bound holds again")
}

// lastPullRequestState is what the Run's last pull_request escalation about fixPR said.
func lastPullRequestState(t *testing.T, w *world) string {
	t.Helper()

	state, err := store.New(w.db).PullRequestLatestState(t.Context(), store.PullRequestLatestStateParams{
		RunID: nullString(w.run.ID), Url: fixPR,
	})
	require.NoError(t, err)

	return state
}

// finishedPayload is the payload of the Run's run.finished event, empty while it has none.
func finishedPayload(t *testing.T, w *world) map[string]any {
	t.Helper()

	var raw string

	err := w.db.QueryRowContext(t.Context(),
		`SELECT payload FROM events WHERE run_id = ? AND kind = 'run.finished'`, w.run.ID).Scan(&raw)
	if err != nil {
		return nil
	}

	var p map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &p))

	return p
}

// Issue #2101, cause A: the review on the Run's last Task event holds the Run only while it is a stall: waiting for
// the owner, or an incorrect verdict while its pull request is open.

// reviewOf runs a reviewer Task of fixPR to its verdict.
func reviewOf(t *testing.T, w *world, verdict string) {
	t.Helper()

	review := w.tasks(NewTask{
		Ref: "review-" + verdict, Profile: "reviewer", Spec: "Review pull request: " + fixPR + "\n\nReview the change.",
	})[0]
	finishReview(w, review.ID,
		"**Verdict:** `"+verdict+"`\nMergeable: MERGEABLE\nMerge state: CLEAN\nChecks: PASSING\n", nil)
}

func TestAReviewOfAMergedPullRequestDoesNotHoldTheRun(t *testing.T) {
	t.Parallel()

	for _, verdict := range []string{"correct", "unknown"} {
		t.Run(verdict, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			p := newPRRun(t, w)
			*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
			p.follow(t)
			reviewOf(t, w, verdict)
			require.NotNil(t, w.reviewStall(t), "the board still shows the review")

			p.deliver(t)
			w.advance(autoFinishAfter)
			assert.Equal(t, []string{w.run.ID}, w.sweep(t))
		})
	}
}

func TestAnIncorrectReviewHoldsTheRunUntilItsPullRequestMerges(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	p.follow(t)
	reviewOf(t, w, "incorrect")
	require.NotNil(t, w.reviewStall(t), "the board shows the review")
	p.deliver(t)

	w.advance(24 * 60 * lookupReadAgain)
	assert.Empty(t, w.sweep(t), "its pull request is open")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

	*p.state = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	p.follow(t)
	p.deliver(t)
	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t), "merged anyway: the review asks nothing more")
}

func (w *world) reviewStall(t *testing.T) *ReviewStall {
	t.Helper()

	r, err := w.s.GetRun(t.Context(), w.run.ID)
	require.NoError(t, err)

	return r.ReviewStall
}
