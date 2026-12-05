package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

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
// state; a lookup of a branch finds branchPR while it is open. cannot answers every read with ErrCannotFollow, and
// err, when set, every read of a pull request by its number with it.
type fakeHost struct {
	states   map[int]githost.RequestState
	branchPR int
	cannot   bool
	err      error
	// exact counts the reads of a pull request by its number, not by a branch.
	exact int
}

// The answers of a host as githost.ReadRequest gives them: a pull request or a repository that is gone, and errors
// that say nothing of the pull request.
var (
	errGone        = fmt.Errorf("github.com answered HTTP 404 about a pull request: %w", githost.ErrRequestGone)
	errBadGateway  = errors.New("github.com answered HTTP 502 about a pull request")
	errRateLimited = errors.New("github.com answered HTTP 429 about a pull request")
	errTimedOut    = fmt.Errorf("asking github.com for a pull request: %w", context.DeadlineExceeded)
)

func (h *fakeHost) read(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
	if h.cannot {
		return githost.Request{}, githost.RequestState{}, ErrCannotFollow
	}

	repo := githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}

	if f.Hint != nil {
		h.exact++

		if h.err != nil {
			return githost.Request{}, githost.RequestState{}, h.err
		}

		st, ok := h.states[f.Hint.Number]
		if !ok {
			return githost.Request{}, githost.RequestState{}, errGone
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

// failingFollow is the minute's pass while the host fails: what the pass says of the failed reads only goes to the
// log.
func (h *fakeHost) failingFollow(t *testing.T, w *world) {
	t.Helper()
	_ = w.s.FollowPullRequests(t.Context(), h.read, true)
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

	for _, c := range []struct {
		name   string
		cannot bool
		err    error
	}{
		{name: "no token", cannot: true},
		{name: "gone", err: errGone},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			p := newPRRun(t, w)
			h := &fakeHost{
				states:   map[int]githost.RequestState{1802: {Status: githost.RequestOpen, Head: "b5abccde5aee"}},
				branchPR: 1802,
			}
			h.follow(t, w)
			p.deliver(t)

			// The repository's token is removed, or the repository deleted.
			h.cannot, h.err = c.cannot, c.err
			w.advance(lookupReadAgain)

			pass := func() {
				if c.err != nil {
					h.failingFollow(t, w)
				} else {
					h.follow(t, w)
				}

				p.deliver(t)
			}

			for try := 1; try < lookupUnreadableAfter; try++ {
				pass()
				w.advance(lookupRetryAfter)
				assert.Empty(t, w.sweep(t), "try %d: it may still be read", try)
			}

			assert.Empty(t, finishedPayload(t, w))

			pass()
			w.advance(autoFinishAfter)
			assert.Equal(t, []string{w.run.ID}, w.sweep(t), "unreadable after its tries, it no longer holds the Run")
			assert.Equal(t, []any{fixPR}, finishedPayload(t, w)["unreadable_pull_requests"], "the finish names it")
			wakes := undeliveredWakes(t, w, p.chat)
			require.NotEmpty(t, wakes)
			assert.Contains(t, wakes[len(wakes)-1], "could not read its pull requests "+fixPR,
				"and tells the coordinator")
		})
	}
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

// lookupStates are the states kept on the lookups that found fixPR.
func lookupStates(t *testing.T, w *world) []string {
	t.Helper()

	rows, err := w.db.QueryContext(t.Context(),
		`SELECT coalesce(state, '') FROM pull_request_lookups WHERE lower(url) = lower(?)`, fixPR)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	var states []string

	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		states = append(states, s)
	}

	require.NoError(t, rows.Err())

	return states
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

// Review round 1 of PR #2103.

// earlierDispatchPR is a Run whose Task found pull request 1802 on its first Dispatch only: its fix round's branch
// has none, and 1802 is open.
func earlierDispatchPR(t *testing.T, w *world) (prRun, *fakeHost) {
	t.Helper()

	p, h := fixRound(t, w)
	h.states[1802] = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1"}
	h.branchPR = 0
	endRound(t, w, p.task)

	return p, h
}

func TestAHostErrorThatSaysNothingOfThePullRequestNeverMarksItUnreadable(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		err  error
	}{
		{"bad gateway", errBadGateway}, {"rate limited", errRateLimited}, {"timed out", errTimedOut},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			p, h := earlierDispatchPR(t, w)
			h.err = c.err

			for range 2 * lookupUnreadableAfter {
				h.failingFollow(t, w)
				p.deliver(t)
				w.advance(lookupRetryAfter)
			}

			assert.Empty(t, w.sweep(t), "its pull request is open: the host only failed to answer")
			assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))

			h.err = nil
			h.states[1802] = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
			h.follow(t, w)
			p.deliver(t)
			w.advance(autoFinishAfter)
			assert.Equal(t, []string{w.run.ID}, w.sweep(t))
			assert.Empty(t, finishedPayload(t, w)["unreadable_pull_requests"])
		})
	}
}

func TestAReadThatSucceedsInAnyPartOfAPassStartsTheTriesOver(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	h := &fakeHost{
		states:   map[int]githost.RequestState{1802: {Status: githost.RequestOpen, Head: "b5abccde5aee"}},
		branchPR: 1802,
	}
	h.follow(t, w)
	p.deliver(t)

	// Each failed read is followed a minute later by one that succeeds, in the followed pass, while the pull
	// request is not due in the pass that counts the tries.
	for range 2 * lookupUnreadableAfter {
		w.advance(lookupRetryAfter - time.Minute)
		h.err = errGone
		h.failingFollow(t, w)
		w.advance(time.Minute)
		h.err = nil
		h.follow(t, w)
		p.deliver(t)
	}

	w.advance(autoFinishAfter)
	assert.Empty(t, w.sweep(t), "its pull request is open and was read")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
}

func TestAPassReadsAPullRequestOnceEvenWhenTheReadFails(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	h := &fakeHost{
		states:   map[int]githost.RequestState{1802: {Status: githost.RequestOpen, Head: "b5abccde5aee"}},
		branchPR: 1802,
	}
	h.follow(t, w)
	p.deliver(t)

	w.advance(lookupReadAgain)
	h.err = errBadGateway
	before := h.exact
	h.failingFollow(t, w)
	assert.Equal(t, before+1, h.exact, "the followed pass read it; the pass does not read it again")
}

func TestAReopeningWhileAnEarlierDispatchsPullRequestIsReadKeepsTheRunOpen(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := earlierDispatchPR(t, w)
	ctx := t.Context()

	req := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
	closed := githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}
	raced := false

	// While the pass reads 1802, the App says it closed, then reopened; the read answers the stale closed.
	staleClosed := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		if f.Hint == nil || raced {
			return h.read(ctx, f)
		}

		raced = true
		_, err := w.s.SettleClosedPullRequest(ctx, req, closed)
		require.NoError(t, err)
		_, err = w.s.ReopenPullRequest(ctx, req)
		require.NoError(t, err)

		return req, closed, nil
	}

	require.NoError(t, w.s.FollowPullRequests(ctx, staleClosed, true))
	require.True(t, raced)
	assert.NotContains(t, lookupStates(t, w), "closed", "the stale read is not kept on the lookup")
	p.deliver(t)

	for range 3 {
		w.advance(lookupRetryAfter)
		h.follow(t, w)
		p.deliver(t)
	}

	w.advance(autoFinishAfter)
	assert.Empty(t, w.sweep(t), "it is open again")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
}

func TestAClosedPullRequestReadForAnotherRunsReviewSettlesTheRunThatFoundIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := earlierDispatchPR(t, w)
	ctx := t.Context()
	found := w.run

	// Another Run reviewed 1802 three times, incorrect each time: it waits for the owner, and each pass reads 1802
	// for it before the pass that settles the Run that found it.
	chat, err := w.s.CreateChat(ctx, "", "Review 1802")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Review", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)

	for round := 1; round <= maxReviewRounds; round++ {
		review := w.tasks(NewTask{
			Ref: fmt.Sprintf("review-%d", round), Profile: "reviewer",
			Spec: "Review pull request: " + fixPR + "\n\nReview the change.",
		})[0]
		finishReview(w, review.ID, fmt.Sprintf("Verdict: incorrect\nHead: %08x%032x\n\nFindings:\n- [P1] wrong.",
			round, round), []Evidence{{Kind: "pull_request", Ref: fixPR}})
	}

	require.NotNil(t, w.reviewStall(t))
	require.True(t, w.reviewStall(t).WaitingForOwner)
	w.run = found

	h.states[1802] = githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}

	for range 4 {
		w.advance(lookupReadAgain)
		h.follow(t, w)
		p.deliver(t)
	}

	w.advance(autoFinishAfter)
	assert.Equal(t, "closed", lastPullRequestState(t, w))
	assert.Contains(t, w.sweep(t), found.ID)
}

// Review round 2 of PR #2103.

// waitForTheOwner reviews fixPR in the Run maxReviewRounds times, incorrect each time: the Run waits for the owner.
func waitForTheOwner(t *testing.T, w *world) {
	t.Helper()

	for round := 1; round <= maxReviewRounds; round++ {
		review := w.tasks(NewTask{
			Ref: fmt.Sprintf("review-%d", round), Profile: "reviewer",
			Spec: "Review pull request: " + fixPR + "\n\nReview the change.",
		})[0]
		finishReview(w, review.ID, fmt.Sprintf("Verdict: incorrect\nHead: %08x%032x\n\nFindings:\n- [P1] wrong.",
			round, round), []Evidence{{Kind: "pull_request", Ref: fixPR}})
	}

	require.NotNil(t, w.reviewStall(t))
	require.True(t, w.reviewStall(t).WaitingForOwner)
}

func TestAPullRequestOfAnEarlierDispatchIsNotSettledWhileItsRunWaitsForTheOwner(t *testing.T) {
	t.Parallel()

	for _, waiting := range []bool{true, false} {
		t.Run(fmt.Sprintf("waiting=%v", waiting), func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			p, h := earlierDispatchPR(t, w)

			if waiting {
				waitForTheOwner(t, w)
			}

			// The App says 1802 closed.
			req := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
			closed := githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}
			_, err := w.s.SettleClosedPullRequest(t.Context(), req, closed)
			require.NoError(t, err)

			if !waiting {
				assert.Equal(t, "closed", lastPullRequestState(t, w), "the delivery settles it")

				return
			}

			assert.Empty(t, lastPullRequestState(t, w), "the owner decides first: the delivery leaves it")

			// Nor does the minute's pass settle it.
			h.states[1802] = closed

			for range 3 {
				w.advance(lookupReadAgain)
				h.follow(t, w)
				p.deliver(t)
			}

			assert.Empty(t, lastPullRequestState(t, w), "the owner decides first: the pass leaves it")
			assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
		})
	}
}

func TestAPassReadsAPullRequestOnceWhenItsReadFailsInTheFollowedPartAndItHasAReviewStall(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p := newPRRun(t, w)
	h := &fakeHost{
		states:   map[int]githost.RequestState{1802: {Status: githost.RequestOpen, Head: "b5abccde5aee"}},
		branchPR: 1802,
	}
	h.follow(t, w)
	p.deliver(t)

	// Another Run waits for the owner on its review of 1802: its to-do is followed too.
	found := w.run
	chat, err := w.s.CreateChat(t.Context(), "", "Review 1802")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(t.Context(), NewRun{Objective: "Review", CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(t, err)
	waitForTheOwner(t, w)
	w.run = found

	w.advance(lookupReadAgain)
	h.err = errBadGateway
	before := h.exact
	h.failingFollow(t, w)
	assert.Equal(t, before+1, h.exact, "the followed pass read it; neither the review stall's part nor the "+
		"pull requests of open Runs read it again")
}

// Review round 3 of PR #2103.

// ownerGoesOn is the owner's "one more round" on the Run's review stall: the coordinator adds a Task, which ends.
func ownerGoesOn(t *testing.T, w *world) {
	t.Helper()

	task := w.tasks(NewTask{Ref: "one-more-round", Profile: "implementer", Spec: "fix the findings"})[0]
	_, c := w.start(task.ID)
	done := success("Fixed the findings.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))
	require.False(t, w.reviewStall(t) != nil && w.reviewStall(t).WaitingForOwner, "the Run no longer waits")
}

func TestAReopeningWhileTheRunWaitsForTheOwnerMakesAReadInFlightStale(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := earlierDispatchPR(t, w)
	waitForTheOwner(t, w)
	ctx := t.Context()

	req := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
	closed := githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}

	// The App says 1802 closed while the Run waits for the owner: nothing is settled.
	_, err := w.s.SettleClosedPullRequest(ctx, req, closed)
	require.NoError(t, err)
	require.Empty(t, lastPullRequestState(t, w))

	// A pass reads 1802; meanwhile the App says it reopened, and the owner goes on: a Task is added and ends. The
	// read answers the stale closed.
	raced := false
	staleClosed := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		if f.Hint == nil || raced {
			return h.read(ctx, f)
		}

		raced = true
		_, err := w.s.ReopenPullRequest(ctx, req)
		require.NoError(t, err)
		ownerGoesOn(t, w) //nolint:contextcheck // the read is the test's, as its world's calls are

		return req, closed, nil
	}

	require.NoError(t, w.s.FollowPullRequests(ctx, staleClosed, true))
	require.True(t, raced)
	assert.NotEqual(t, "closed", lastPullRequestState(t, w), "the read began before the reopening: it is stale")
	p.deliver(t)

	// 1802 is open at the host.
	for range 3 {
		w.advance(lookupReadAgain)
		h.follow(t, w)
		p.deliver(t)
	}

	w.advance(autoFinishAfter)
	assert.Empty(t, w.sweep(t), "1802 is open again")
	assert.Equal(t, RunOpen, w.runStatus(t, w.run.ID))
}

func TestAPullRequestClosedWhileTheRunWaitedForTheOwnerSettlesItOnceTheOwnerGoesOn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	p, h := earlierDispatchPR(t, w)
	waitForTheOwner(t, w)

	req := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
	closed := githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}
	_, err := w.s.SettleClosedPullRequest(t.Context(), req, closed)
	require.NoError(t, err)
	require.Empty(t, lastPullRequestState(t, w))

	h.states[1802] = closed
	ownerGoesOn(t, w)
	p.deliver(t)

	w.advance(lookupReadAgain)
	h.follow(t, w)
	p.deliver(t)
	assert.Equal(t, "closed", lastPullRequestState(t, w), "read after the delivery, the close is real")

	w.advance(autoFinishAfter)
	assert.Equal(t, []string{w.run.ID}, w.sweep(t))
}

// Issue #2128: a successful read is not repeated within one pass when the followed and ended-Task parts share a PR,
// and a pull request named only in a Task's report is read by the pass instead of holding its Run forever.

func TestAPassReadsAPullRequestOnceWhenFollowedAndEndedTasksShareIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	// Old Run A: Task finds 1802, gets a follow-up, and is canceled (so it is in endedTaskPullRequests).
	pA, h := fixRound(t, w)
	runA := w.run
	require.NoError(t, w.s.CancelTask(ctx, pA.task.ID))
	pA.deliver(t)

	// New Run B: a Task continues old Run A's canceled Task on the same branch and succeeds; 1802 is found for it.
	_, err := w.db.ExecContext(ctx, `UPDATE nodes SET task_branches = 1`)
	require.NoError(t, err)
	chatB, err := w.s.CreateChat(ctx, "", "Continue on same branch")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(ctx, NewRun{
		Objective: "Continue", CreatedBy: "pi", ChatID: chatB.ID, Repo: "kl3inIT/hypomnema",
	})
	require.NoError(t, err)
	runB := w.run

	taskB := w.tasks(NewTask{
		Ref: "continue", Profile: "implementer", Spec: "finish the PR", Continues: pA.task.ID,
	})[0]
	_, c := w.start(taskB.ID)
	done := success("Auto-merge on.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))

	h.states[1802] = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1", AutoMerge: true}
	h.follow(t, w)
	_, err = w.s.WakeChats(ctx)
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(ctx, chatB.ID, 1<<40))

	// Open state: both Run B (followed) and Run A (ended Task) want 1802, but the host is called only once.
	w.advance(lookupReadAgain)
	before := h.exact
	h.follow(t, w)
	assert.Equal(t, before+1, h.exact, "the followed pass read 1802; the ended-Task part reuses it")

	// Merged state: still only one host call, and both Runs settle and finish.
	h.states[1802] = githost.RequestState{Status: githost.RequestMerged, Head: "0c0ffee1"}
	w.advance(lookupReadAgain)
	before = h.exact
	h.follow(t, w)
	assert.Equal(t, before+1, h.exact, "merged read is also shared once across followed and ended-Task parts")

	pA.deliver(t)
	_, err = w.s.WakeChats(ctx)
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(ctx, chatB.ID, 1<<40))

	w.advance(autoFinishAfter)
	assert.ElementsMatch(t, []string{runA.ID, runB.ID}, w.sweep(t))
	assert.Equal(t, RunFinished, w.runStatus(t, runA.ID))
	assert.Equal(t, RunFinished, w.runStatus(t, runB.ID))
}

func TestACachedClosedReadFromFollowedPartDoesNotOverwriteReopenedEndedTask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	pA, h := fixRound(t, w)
	runA := w.run
	require.NoError(t, w.s.CancelTask(ctx, pA.task.ID))
	pA.deliver(t)

	_, err := w.db.ExecContext(ctx, `UPDATE nodes SET task_branches = 1`)
	require.NoError(t, err)
	chatB, err := w.s.CreateChat(ctx, "", "Continue on same branch")
	require.NoError(t, err)
	w.run, err = w.s.CreateRun(ctx, NewRun{
		Objective: "Continue", CreatedBy: "pi", ChatID: chatB.ID, Repo: "kl3inIT/hypomnema",
	})
	require.NoError(t, err)

	taskB := w.tasks(NewTask{
		Ref: "continue", Profile: "implementer", Spec: "finish the PR", Continues: pA.task.ID,
	})[0]
	_, c := w.start(taskB.ID)
	done := success("Auto-merge on.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))

	h.states[1802] = githost.RequestState{Status: githost.RequestOpen, Head: "0c0ffee1", AutoMerge: true}
	h.follow(t, w)
	pA.deliver(t)

	req := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1802}
	closed := githost.RequestState{Status: githost.RequestClosed, Head: "0c0ffee1"}
	calls := 0

	// During the followed part's read of 1802, the App delivers closed then reopened; the read returns stale closed.
	staleClosed := func(ctx context.Context, _ FollowedRequest) (githost.Request, githost.RequestState, error) {
		calls++

		_, err := w.s.SettleClosedPullRequest(ctx, req, closed)
		require.NoError(t, err)
		_, err = w.s.ReopenPullRequest(ctx, req)
		require.NoError(t, err)

		return req, closed, nil
	}

	w.advance(lookupReadAgain)
	require.NoError(t, w.s.FollowPullRequests(ctx, staleClosed, true))
	assert.Equal(t, 1, calls, "cached read is reused without a second host call")

	// Run A's ended Task must still see reopened, not the stale cached closed.
	w.run = runA
	assert.Equal(t, string(PullRequestReopened), lastPullRequestState(t, w))
	pA.deliver(t)
	w.advance(autoFinishAfter)
	assert.NotContains(t, w.sweep(t), runA.ID)
	assert.Equal(t, RunOpen, w.runStatus(t, runA.ID))
}

func TestAReportOnlyPullRequestStopsHoldingTheRun(t *testing.T) {
	t.Parallel()

	t.Run("fresh no token", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		ctx := t.Context()
		chat, err := w.s.CreateChat(ctx, "", "Ship")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{
			Objective: "Ship", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema",
		})
		require.NoError(t, err)

		task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Spec: "fix"})[0]
		_, c := w.start(task.ID)
		require.NoError(t, w.finish(c, withPR(success("Waited for checks."), fixPR)))

		h := &fakeHost{cannot: true}
		deliver := func() {
			_, err := w.s.WakeChats(ctx)
			require.NoError(t, err)
			require.NoError(t, w.s.MarkDelivered(ctx, chat.ID, 1<<40))
		}

		for try := 1; try < lookupUnreadableAfter; try++ {
			h.follow(t, w)
			deliver()
			w.advance(lookupRetryAfter)
			assert.Empty(t, w.sweep(t), "try %d: report-only PR is not unreadable yet", try)
		}

		h.follow(t, w)
		deliver()
		w.advance(autoFinishAfter)
		assert.Equal(t, []string{w.run.ID}, w.sweep(t), "unreadable after its tries, it stops holding the Run")
		assert.Equal(t, []any{fixPR}, finishedPayload(t, w)["unreadable_pull_requests"])
	})

	t.Run("pre-existing unfollowed without lookup", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		ctx := t.Context()
		chat, err := w.s.CreateChat(ctx, "", "Ship")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{
			Objective: "Ship", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema",
		})
		require.NoError(t, err)

		task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Spec: "fix"})[0]
		_, c := w.start(task.ID)
		require.NoError(t, w.finish(c, withPR(success("Waited for checks."), fixPR)))

		h := &fakeHost{cannot: true}
		deliver := func() {
			_, err := w.s.WakeChats(ctx)
			require.NoError(t, err)
			require.NoError(t, w.s.MarkDelivered(ctx, chat.ID, 1<<40))
		}

		// Simulate a pre-existing Run settled as unfollowed before #2128: no pull_request_lookups row.
		h.follow(t, w)
		deliver()
		_, err = w.db.ExecContext(ctx, `DELETE FROM pull_request_lookups`)
		require.NoError(t, err)

		for try := 1; try < lookupUnreadableAfter; try++ {
			h.follow(t, w)
			deliver()
			w.advance(lookupRetryAfter)
			assert.Empty(t, w.sweep(t), "try %d: seeded report-only PR is not unreadable yet", try)
		}

		h.follow(t, w)
		deliver()
		w.advance(autoFinishAfter)
		assert.Equal(t, []string{w.run.ID}, w.sweep(t), "seeded and marked unreadable, the Run finishes")
		assert.Equal(t, []any{fixPR}, finishedPayload(t, w)["unreadable_pull_requests"])
	})

	t.Run("ended task report-only with token", func(t *testing.T) {
		t.Parallel()

		w := newWorld(t)
		ctx := t.Context()
		chat, err := w.s.CreateChat(ctx, "", "Ship")
		require.NoError(t, err)
		w.run, err = w.s.CreateRun(ctx, NewRun{
			Objective: "Ship", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema",
		})
		require.NoError(t, err)

		task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Spec: "fix"})[0]
		_, c := w.start(task.ID)
		failed := withPR(success("failed after opening PR"), fixPR)
		failed.Class = FailureWorkerError
		require.NoError(t, w.finish(c, failed))
		require.NoError(t, w.s.CancelTask(ctx, task.ID))

		h := &fakeHost{
			states: map[int]githost.RequestState{1802: {Status: githost.RequestMerged, Head: "0c0ffee1"}},
		}
		h.follow(t, w)
		_, err = w.s.WakeChats(ctx)
		require.NoError(t, err)
		require.NoError(t, w.s.MarkDelivered(ctx, chat.ID, 1<<40))

		w.advance(autoFinishAfter)
		assert.Equal(t, []string{w.run.ID}, w.sweep(t), "seeded from report, read, settled, and finished")
		assert.Empty(t, finishedPayload(t, w)["unreadable_pull_requests"])
	})
}
