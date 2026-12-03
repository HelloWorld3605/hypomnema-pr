package orchestration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The heads of the pull request in the scenarios of issue #1801: first is pushed when the author finishes, second by
// its fix round.
const (
	firstHead  = "bb0eaebac2b5be9cd87746dc05be515f99e96335"
	secondHead = "c0ffee00c2b5be9cd87746dc05be515f99e96335"
	startedPR  = "https://github.com/kl3inIT/hypomnema/pull/1760"
)

// reviewWorld is a world with an open Run on kl3inIT/hypomnema in a chat, and the pull request the follower reads:
// its state is pr, which a scenario changes.
type reviewWorld struct {
	*world

	chat string
	pr   githost.RequestState
}

func newReviewWorld(t *testing.T) *reviewWorld {
	t.Helper()

	w := &reviewWorld{world: newWorld(t)}
	chat, err := w.s.CreateChat(t.Context(), "", "Ship the fix")
	require.NoError(t, err)
	w.chat = chat.ID
	w.run, err = w.s.CreateRun(t.Context(), NewRun{
		Objective: "Ship the fix", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema",
	})
	require.NoError(t, err)

	return w
}

// green is the pull request open at head, its required check passed at t0 and CodeRabbit's as said: "" for no
// check, "pending" while it reviews, else its conclusion.
func green(head, codeRabbit string) githost.RequestState {
	st := githost.RequestState{
		Status: githost.RequestOpen, Head: head, Branch: "hyp/x", Checks: 1, Completed: t0.UTC().Format(time.RFC3339),
	}

	switch codeRabbit {
	case "pending":
		st.Pending = []string{codeRabbitCheck}
	case "FAILURE", "CANCELLED": //nolint:misspell // GitHub's value
		// Without a required check every check is judged, CodeRabbit's too (githost.ciOf).
		st.Failing = []string{codeRabbitCheck}
	}

	return st
}

// author runs a Task of kind until it succeeds with the pull request.
func (w *reviewWorld) author(kind, spec string) Task {
	w.t.Helper()

	task := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Kind: kind, Spec: spec})[0]
	_, c := w.start(task.ID)
	require.NoError(w.t, w.finish(c, withPR(success("Opened the pull request; a review comes first."), startedPR)))

	return task
}

// follow runs the follower's minute pass over the pull request as it is now.
func (w *reviewWorld) follow() {
	w.t.Helper()

	read := func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		r, ok := githost.ParseRequest(startedPR, githost.KnownKind)
		require.True(w.t, ok)
		r.Repo = f.Repo

		return r, w.pr, nil
	}
	require.NoError(w.t, w.s.FollowPullRequests(w.t.Context(), read, true))
}

// reviews are the reviewer Tasks of the Run, in order.
func (w *reviewWorld) reviews() []Task {
	w.t.Helper()

	tasks, err := w.s.ListTasks(w.t.Context(), w.run.ID)
	require.NoError(w.t, err)

	var out []Task

	for _, t := range tasks {
		if reviewerProfile(t.Profile) {
			out = append(out, t)
		}
	}

	return out
}

// Scenario (issue #1801, PR #1760): a narrow Task's pull request goes green with no review. While its CI runs
// nothing is created; once it is green the control plane creates exactly one reviewer Task, review_of the author in
// the same Run, with the spec the review reference gives; later passes and the GitHub App's delivery add none.
func TestAGreenHeadOfANarrowTasksPullRequestGetsOneReviewerTask(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix the duplicate retry; preserve the response shape.")

	w.pr = green(firstHead, "")
	w.pr.Pending = []string{"Required"}
	w.follow()
	assert.Empty(t, w.reviews(), "no review while its CI runs")

	w.pr = green(firstHead, "")
	w.follow()
	w.follow()

	r, ok := githost.ParseRequest(startedPR, githost.KnownKind)
	require.True(t, ok)
	started, err := w.s.StartReviewOf(t.Context(), r, w.pr)
	require.NoError(t, err)
	assert.Zero(t, started, "the delivery after the pass adds none")

	reviews := w.reviews()
	require.Len(t, reviews, 1, "exactly one reviewer Task")
	review := reviews[0]
	assert.Equal(t, "reviewer", review.Profile)
	assert.Equal(t, "narrow", review.Kind)
	assert.Equal(t, w.run.ID, review.RunID)
	assert.Equal(t, TaskReady, review.Status)
	assert.True(t, strings.HasPrefix(review.Spec, "Review pull request: "+startedPR+"\nHead: "+firstHead+"\n"),
		review.Spec)
	assert.Contains(t, review.Spec, "## The spec the change was made from (Task "+author.ID+")\n\n"+
		"Fix the duplicate retry; preserve the response shape.")
	assert.NotContains(t, review.Spec, "Opened the pull request", "round 1 gets no author's report")

	row, err := w.s.read().GetTask(t.Context(), review.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, row.AuthorVendor, "review_of: the scheduler excludes the author's vendor")

	// No other vendor's entry can run it in this world: it waits like any Task, and says why (#1424).
	w.schedule()
	waiting := w.task(review.ID)
	assert.Equal(t, TaskReady, waiting.Status)
	assert.NotEmpty(t, waiting.WaitingReason, "the Run shows why it waits")
}

// Scenario (issue #1801): a quick Task's pull request needs green CI and no worker review: it gets none.
func TestAQuickTasksGreenPullRequestGetsNoReviewer(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("quick", "Rename the setting.")
	w.pr = green(firstHead, "")
	w.follow()
	assert.Empty(t, w.reviews())
}

// Scenario (issue #1801): the author pushes a new head while the review of the old one has not run yet. The newer
// head supersedes it: the old reviewer Task is canceled and one for the new head is created.
func TestANewPushSupersedesTheOlderReview(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("broad", "Refactor the callers.")
	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)
	old := w.reviews()[0]

	w.pr = green(secondHead, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 2)
	assert.Equal(t, TaskCanceled, w.task(old.ID).Status, "the older head's review is superseded")
	assert.Contains(t, reviews[1].Spec, "Head: "+secondHead)
	assert.Equal(t, TaskReady, reviews[1].Status)

	w.follow()
	assert.Len(t, w.reviews(), 2, "one reviewer Task per head")
}

// Scenario (issue #1801; owner, 2026-12-03: "coderabbit bỏ qua là bỏ qua coderabbit luôn"): CodeRabbit skipped,
// rate limited, failed, canceled or absent does not hold the review; only its review in progress on the head is
// waited for, and only for codeRabbitWait after the rest of the CI ended.
func TestCodeRabbitHoldsTheReviewOnlyWhileItReviewsWithinTheBound(t *testing.T) {
	t.Parallel()

	now := t0
	for _, c := range []string{"", "SKIPPED", "NEUTRAL", "FAILURE", "CANCELLED"} { //nolint:misspell // GitHub's value
		assert.Equal(t, reviewDueNow, reviewDue(green(firstHead, c), now), "CodeRabbit %q", c)
	}

	inProgress := green(firstHead, "pending")
	assert.Equal(t, reviewWaiting, reviewDue(inProgress, now))
	assert.Equal(t, reviewWaiting, reviewDue(inProgress, now.Add(codeRabbitWait-time.Second)))
	assert.Equal(t, reviewDueNow, reviewDue(inProgress, now.Add(codeRabbitWait)), "the bound passed")

	red := green(firstHead, "")
	red.Failing = []string{"Required"}
	assert.Equal(t, reviewNotDue, reviewDue(red, now))

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	w.pr = inProgress
	w.follow()
	assert.Empty(t, w.reviews(), "CodeRabbit reviews the head")

	w.clock.now = t0.Add(codeRabbitWait)
	w.follow()
	assert.Len(t, w.reviews(), 1, "started at the bound without CodeRabbit")
}

// Scenario (issue #1801): the coordinator created the reviewer Task of the head itself, before the control plane
// saw it green, as its guide said until now; or one without its head. Neither is duplicated.
func TestAReviewerTaskTheCoordinatorCreatedIsNotDuplicated(t *testing.T) {
	t.Parallel()

	for name, spec := range map[string]string{
		"at the head":     "Review pull request: " + startedPR + "\nHead: " + firstHead[:8] + "\n\nReview it.",
		"without a head":  "Review pull request: " + startedPR + "\n\nReview it.",
		"in another case": "Review the PR " + startedPR + "\nHead: " + firstHead,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newReviewWorld(t)
			author := w.author("narrow", "Fix it.")
			w.tasks(NewTask{Ref: "review", Profile: "reviewer", Kind: "narrow", ReviewOf: author.ID, Spec: spec})

			w.pr = green(firstHead, "")
			w.follow()
			assert.Len(t, w.reviews(), 1)
		})
	}
}

// Scenario (issue #1801): a head that already has a verdict, from a review of another Run, gets no reviewer Task.
func TestAHeadWithAVerdictGetsNoReviewer(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	other := w.run
	w.run = newRun(t, w.s)
	earlier := w.tasks(NewTask{Ref: "review", Profile: "reviewer",
		Spec: "Review pull request: " + startedPR + "\nHead: " + firstHead})[0]
	finishReview(w.world, earlier.ID, "Verdict: correct\nHead: "+firstHead+"\nEvidence: test-verified", nil)

	w.run = other
	w.author("narrow", "Fix it.")
	w.pr = green(firstHead, "")
	w.follow()
	assert.Empty(t, w.reviews())
}

// Scenario (issue #1801, the review reference's step 7): a review found the change incorrect; the author fixed it
// in a follow-up and pushed a new head that went green. The next round's reviewer Task carries the earlier review
// and the author's answer word for word, the head that review covered, and medium effort.
func TestALaterRoundCarriesTheEarlierReviewAndTheAuthorsAnswer(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	// The first round, as the coordinator made it (this world's reviewer runs on the author's own node).
	first := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Kind: "narrow",
		Spec: "Review pull request: " + startedPR + "\nHead: " + firstHead})[0]
	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)

	verdict := "Verdict: incorrect\nHead: " + firstHead + "\n[P1] the retry still doubles the request."
	finishReview(w.world, first.ID, verdict, nil)

	w.advance(time.Minute)
	_, err := w.s.FollowUpTask(t.Context(), author.ID, AddressCoordinator, verdict)
	require.NoError(t, err)
	next, err := w.create(author.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	acc, err := w.s.AcceptDispatch(t.Context(), w.call(next, 0))
	require.NoError(t, err)
	c := w.call(next, acc.Epoch)
	require.NoError(t, w.s.ReportStarted(t.Context(), c, "pid:43@2", "sess_1"))
	require.NoError(t, w.finish(c, withPR(success("Fixed the doubled retry and added its test."), startedPR)))

	w.pr = green(secondHead, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 2)
	spec := reviews[1].Spec
	assert.Contains(t, spec, "Head: "+secondHead)
	assert.Contains(t, spec, "## Earlier review (Task "+first.ID+")\n\n"+verdict)
	assert.Contains(t, spec, "## The author's answer (Task "+author.ID+")\n\nFixed the doubled retry and added its test.")
	assert.Contains(t, spec, "## Reviewed head\nTask "+first.ID+" gave the verdict incorrect at head "+firstHead)
	assert.Equal(t, "medium", reviews[1].Effort)
}

// Scenario (issue #1801): the reviewer Task cannot be created (here the reviewer profile is gone). The coordinator is
// told once for that head, with why, never left to find out; the next pass does not tell it again.
func TestAReviewThatCannotBeCreatedIsToldOnce(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	author := w.author("narrow", "Fix it.")
	require.NoError(t, w.s.Profiles().DeleteProfile(t.Context(), "reviewer"))
	_, err := w.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(t.Context(), w.chat, 1<<40))

	w.pr = green(firstHead, "")
	w.follow()
	w.follow()
	assert.Empty(t, w.reviews())

	wakes := undeliveredWakes(t, w.world, w.chat)
	require.Len(t, wakes, 1, "told once")
	assert.Contains(t, wakes[0], "The control plane could not create the review of pull request "+startedPR+
		" at head "+firstHead[:12]+", of task "+author.ID)
}

// Scenario (issue #1801): the control plane started the review of a head; the coordinator, following the guide as it
// read it before, asks for the same review. It is refused, naming the Task that reviews it; once that Task ended, a
// new review of that head is the verdict rule's to judge (reviewedHead).
func TestTheCoordinatorCannotDuplicateAReviewUnderway(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)
	started := w.reviews()[0]

	_, err := w.s.CreateTasks(t.Context(), w.run.ID, []NewTask{{Ref: "again", Profile: "reviewer", Kind: "narrow",
		Spec: "Review pull request: " + startedPR + "\nHead: " + firstHead[:12]}})
	require.ErrorIs(t, err, ErrConflict)
	require.ErrorContains(t, err, "review Task "+started.ID+" already reviews "+startedPR)

	require.NoError(t, w.s.CancelTask(t.Context(), started.ID))
	w.tasks(NewTask{Ref: "again", Profile: "reviewer", Kind: "narrow",
		Spec: "Review pull request: " + startedPR + "\nHead: " + firstHead[:12]})
}
