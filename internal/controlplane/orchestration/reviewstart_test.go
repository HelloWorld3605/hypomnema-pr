package orchestration

import (
	"context"
	"io"
	"net/http"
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
	started, err := w.s.StartReviewOf(t.Context(), r, func(context.Context) (githost.RequestState, error) {
		return w.pr, nil
	})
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
func TestAutoMergeWaitsForEachHeadsReview(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	ctx := t.Context()
	_, err := w.s.Profiles().AddProviderModels(ctx, "codex-subscription", []string{"gpt-6.2-sol"})
	require.NoError(t, err)
	w.gatewayAccount("codex")
	reviewerNode := w.addNode("node_review", 4, "codex")
	finishVerdict := func(review Task, summary string) {
		t.Helper()

		w.alive(reviewerNode)
		dispatches := w.schedule().Created
		require.Len(t, dispatches, 1)
		require.Equal(t, review.ID, w.dispatchOf(dispatches[0]).TaskID)
		outcome := success(summary)
		outcome.Result.Evidence = nil
		require.NoError(t, w.finish(w.begin(dispatches[0]), outcome))
	}
	author := w.author("narrow", "Fix it.")
	// GitHub requires green CI and the review status on the current head before honoring auto-merge.
	github := (&statusHost{}).host()
	github.Read = func(context.Context, githost.Kind, githost.Request) (githost.RequestState, error) {
		return w.pr, nil
	}
	statuses := map[string]githost.StatusState{}
	github.Post = func(_ context.Context, status ReviewStatus) error {
		statuses[status.Head] = status.State
		if w.pr.AutoMerge && len(w.pr.Pending) == 0 && len(w.pr.Failing) == 0 &&
			statuses[w.pr.Head] == githost.StatusSuccess {
			w.pr.Status = githost.RequestMerged
		}

		return nil
	}

	w.pr = green(firstHead, "")
	w.pr.AutoMerge = true
	w.pr.Pending = []string{"Required"}
	w.follow()
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), github))
	require.Equal(t, githost.StatusPending, statuses[firstHead], "a followed head is gated while CI runs")
	assert.Empty(t, w.reviews())

	w.pr.Pending = nil
	w.follow()
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), github))
	require.Equal(t, githost.RequestOpen, w.pr.Status, "green CI alone cannot merge")
	reviews := w.reviews()
	require.Len(t, reviews, 1)

	first := reviews[0]
	verdict := "Verdict: incorrect\nHead: " + firstHead + "\n[P1] the retry still doubles the request."
	finishVerdict(first, verdict)
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), github))
	require.Equal(t, githost.StatusFailure, statuses[firstHead])
	require.Equal(t, githost.RequestOpen, w.pr.Status)

	w.advance(time.Minute)
	_, err = w.s.FollowUpTask(t.Context(), author.ID, AddressCoordinator, verdict)
	require.NoError(t, err)
	next, err := w.create(author.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	acc, err := w.s.AcceptDispatch(t.Context(), w.call(next, 0))
	require.NoError(t, err)
	c := w.call(next, acc.Epoch)
	require.NoError(t, w.s.ReportStarted(t.Context(), c, "pid:43@2", "sess_1"))
	require.NoError(t, w.finish(c, withPR(success("Fixed the doubled retry and added its test."), startedPR)))

	w.pr = green(secondHead, "")
	w.pr.AutoMerge = true
	w.follow()
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), github))
	assert.Equal(t, githost.StatusFailure, statuses[firstHead])
	require.Equal(t, githost.StatusPending, statuses[secondHead], "the follow-up push needs its own review")
	require.Equal(t, githost.RequestOpen, w.pr.Status)

	reviews = w.reviews()
	require.Len(t, reviews, 2)
	spec := reviews[1].Spec
	assert.Contains(t, spec, "Head: "+secondHead)
	assert.Contains(t, spec, "## Earlier review (Task "+first.ID+")\n\n"+verdict)
	assert.Contains(t, spec, "## The author's answer (Task "+author.ID+")\n\nFixed the doubled retry and added its test.")
	assert.Contains(t, spec, "## Reviewed head\nTask "+first.ID+" gave the verdict incorrect at head "+firstHead)
	assert.Equal(t, "medium", reviews[1].Effort)

	finishVerdict(reviews[1], "Verdict: correct\nHead: "+secondHead+"\nEvidence: test-verified")
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), github))
	require.Equal(t, githost.StatusSuccess, statuses[secondHead])
	assert.Equal(t, githost.RequestMerged, w.pr.Status, "green CI and a correct verdict at the current head allow merge")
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

// The heads after secondHead in the scenarios of review round 1 of PR #1809.
const (
	thirdHead  = "d00d0000c2b5be9cd87746dc05be515f99e96335"
	fourthHead = "e00e0000c2b5be9cd87746dc05be515f99e96335"
)

// coordinatorReview is a reviewer Task of the pull request at head, as the coordinator creates one by hand.
func (w *reviewWorld) coordinatorReview(head string) Task {
	w.t.Helper()

	return w.tasks(NewTask{Ref: "review", Profile: "reviewer", Kind: "narrow",
		Spec: "Review pull request: " + startedPR + "\nHead: " + head})[0]
}

// reviewEscalations counts the `review` escalations written.
func (w *reviewWorld) reviewEscalations() int {
	w.t.Helper()

	var n int
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(), `SELECT count(*) FROM events
		WHERE kind = 'escalation' AND json_extract(payload, '$.kind') = 'review'`).Scan(&n))

	return n
}

// Scenario (review round 1 of PR #1809, P1 1): the minute's pass reads the pull request at its first head; before
// it acts, the GitHub App's delivery for the new head created that head's review. The pass's read is stale: it
// neither cancels the new head's review nor makes one for the old head, and a later pass leaves things so.
func TestAStaleReadNeverOvertakesTheReviewOfANewerHead(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	r, ok := githost.ParseRequest(startedPR, githost.KnownKind)
	require.True(t, ok)

	// A first pass finds the pull request while its CI runs.
	w.pr = green(firstHead, "")
	w.pr.Pending = []string{"Required"}
	w.follow()
	require.Empty(t, w.reviews())

	read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		// GitHub answered the first head; meanwhile the author pushed, CI went green and the App saw it.
		w.advance(time.Second)
		_, err := w.s.StartReviewOf(ctx, r, func(context.Context) (githost.RequestState, error) {
			return green(secondHead, ""), nil
		})
		require.NoError(t, err)
		w.advance(time.Second)

		r.Repo = f.Repo

		return r, green(firstHead, ""), nil
	}
	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))

	reviews := w.reviews()
	require.Len(t, reviews, 1, "no review of the old head")
	assert.Equal(t, TaskReady, reviews[0].Status, "the new head's review is not canceled")
	assert.Contains(t, reviews[0].Spec, "Head: "+secondHead)

	w.pr = green(secondHead, "")
	w.follow()
	assert.Len(t, w.reviews(), 1)
}

// Scenario (review round 1 of PR #1809, P1 1): the head moved while the older head's review has not run. Whether the
// new head's CI still runs, or the coordinator already made its review, the older head's review is superseded.
func TestANewHeadPendingOrCoveredSupersedesTheOlderReview(t *testing.T) {
	t.Parallel()

	for _, covered := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "covered"}[covered], func(t *testing.T) {
			t.Parallel()

			w := newReviewWorld(t)
			w.author("narrow", "Fix it.")
			w.pr = green(firstHead, "")
			w.follow()
			require.Len(t, w.reviews(), 1)
			old := w.reviews()[0]

			w.advance(time.Minute)
			w.pr = green(secondHead, "")
			if covered {
				w.coordinatorReview(secondHead)
			} else {
				w.pr.Pending = []string{"Required"}
			}

			w.advance(time.Minute)
			w.follow()
			assert.Equal(t, TaskCanceled, w.task(old.ID).Status, "superseded")
			assert.Len(t, w.reviews(), 1+map[bool]int{false: 0, true: 1}[covered], "nothing added")
		})
	}
}

// Scenario (review round 1 of PR #1809, P1 2): a review recorded its verdict on the first head and was sent a
// follow-up to review it again, as the review reference's step 6 says when only the body changed. The author then
// pushed a new head. The reviewer Task that holds a verdict is never canceled; the new head gets its own review.
func TestAReviewWithAVerdictIsNeverSupersededByANewHead(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	first := w.coordinatorReview(firstHead)
	finishReview(w.world, first.ID, "Verdict: incorrect\nHead: "+firstHead+"\n[P1] evidence missing", nil)
	_, err := w.s.FollowUpTask(t.Context(), first.ID, AddressCoordinator, "The body now has the output.")
	require.NoError(t, err)
	require.Equal(t, TaskReady, w.task(first.ID).Status)

	w.advance(time.Minute)
	w.pr = green(secondHead, "")
	w.follow()

	assert.Equal(t, TaskReady, w.task(first.ID).Status, "a review with a verdict is not canceled")
	assert.Len(t, w.reviews(), 2, "the new head gets its review")
}

// Scenario (review round 1 of PR #1809, P1 3; issue #871): three rounds ended incorrect and the owner's Inbox holds
// the review limit item. A new green head gets no fourth review from the control plane, and the owner's item stays
// open: only the owner's "one more round", which the coordinator carries out by hand, starts a fourth round.
func TestTheThirdIncorrectRoundHoldsTheAutomaticReview(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")

	for _, head := range []string{firstHead, secondHead, thirdHead} {
		w.advance(time.Minute)
		review := w.coordinatorReview(head)
		finishReview(w.world, review.ID, "Verdict: incorrect\nHead: "+head+"\n[P1] the retry doubles.", nil)
	}

	items, err := w.s.read().OpenReviewStallTodosOfRun(t.Context(), w.run.ID)
	require.NoError(t, err)
	require.Len(t, items, 1, "the owner's review limit item")

	w.advance(time.Minute)
	w.pr = green(fourthHead, "")
	w.follow()
	h := &statusHost{state: w.pr}
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, githost.StatusPending, h.posted[0].State)
	assert.Equal(t, fourthHead, h.posted[0].Head)
	assert.Equal(t, 1, w.reviewEscalations(), "the coordinator is told about the held head")

	assert.Len(t, w.reviews(), 3, "no fourth round from the control plane")
	items, err = w.s.read().OpenReviewStallTodosOfRun(t.Context(), w.run.ID)
	require.NoError(t, err)
	assert.Len(t, items, 1, "the owner's item stays open")
}

// Scenario (review round 1 of PR #1809, P1 4): a Task of a second open Run continues the author's branch, so both
// Runs follow the same pull request. Its green head gets one reviewer, in the Run of the Task that pushed last, and
// the coordinator of the first Run cannot add another for that head.
func TestOneHeadGetsOneReviewerAcrossOpenRuns(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	author := w.author("narrow", "Fix it.")
	first := w.run

	var err error
	w.run, err = w.s.CreateRun(t.Context(), NewRun{Objective: "Fix more", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)
	w.advance(time.Minute)
	more := w.tasks(NewTask{Ref: "more", Profile: "implementer", Kind: "narrow", Continues: author.ID,
		Spec: "Fix the rest."})[0]
	_, c := w.start(more.ID)
	require.NoError(t, w.finish(c, withPR(success("Pushed the rest."), startedPR)))

	w.pr = green(firstHead, "")
	w.follow()

	var reviews []Task
	for _, run := range []string{first.ID, w.run.ID} {
		tasks, err := w.s.ListTasks(t.Context(), run)
		require.NoError(t, err)
		for _, task := range tasks {
			if reviewerProfile(task.Profile) {
				reviews = append(reviews, task)
			}
		}
	}
	require.Len(t, reviews, 1, "one reviewer for the head across the Runs")
	assert.Equal(t, w.run.ID, reviews[0].RunID, "in the Run of the Task that pushed last")
	assert.Contains(t, reviews[0].Spec, "## The spec the change was made from (Task "+author.ID+")")

	_, err = w.s.CreateTasks(t.Context(), first.ID, []NewTask{{Ref: "again", Profile: "reviewer", Kind: "narrow",
		Spec: "Review pull request: " + startedPR + "\nHead: " + firstHead}})
	require.ErrorIs(t, err, ErrConflict)
	assert.ErrorContains(t, err, "review Task "+reviews[0].ID+" already reviews")
}

// Scenario (review round 1 of PR #1809, P1 5; issue #1801 point 3): the control plane created the reviewer Task, but
// no reviewer entry of another vendor can run it. It waits, showing why, and the coordinator is told once for that
// head, however many passes find it waiting.
func TestAReviewNoReviewerCanRunIsToldOnce(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	_, err := w.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.NoError(t, w.s.MarkDelivered(t.Context(), w.chat, 1<<40))

	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)
	review := w.reviews()[0]

	w.schedule()
	w.advance(time.Minute)
	w.schedule()

	assert.NotEmpty(t, w.task(review.ID).WaitingReason)
	assert.Equal(t, 1, w.reviewEscalations(), "told once")

	var wake string
	for _, text := range undeliveredWakes(t, w.world, w.chat) {
		if strings.Contains(text, "review") && strings.Contains(text, review.ID) {
			wake = text
		}
	}
	assert.Contains(t, wake, "The review Task "+review.ID+" of pull request "+startedPR+" at head "+firstHead[:12]+
		" waits")
}

// Scenario (review round 2 of PR #1809, P1 1): the GitHub App read the second head while its CI ran and superseded
// the first head's review; the minute's read was made before that read and still answers the first head, green. The
// stale read must not create the first head's review again, even though the second head's review cannot start yet.
func TestAStaleReadCannotRecreateTheOldHeadsReview(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	r, ok := githost.ParseRequest(startedPR, githost.KnownKind)
	require.True(t, ok)

	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)
	superseded := w.reviews()[0]

	read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		w.advance(time.Second)
		pending := green(secondHead, "")
		pending.Pending = []string{"Required"}
		_, err := w.s.StartReviewOf(ctx, r, func(context.Context) (githost.RequestState, error) {
			return pending, nil
		})
		require.NoError(t, err)
		w.advance(time.Second)
		r.Repo = f.Repo

		return r, green(firstHead, ""), nil
	}
	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))

	assert.Len(t, w.reviews(), 1, "the stale read creates no review of the old head")
	assert.Equal(t, TaskCanceled, w.task(superseded.ID).Status, "the newer head superseded it")

	// The second head's own green read starts its review; the first head's stays canceled.
	w.advance(time.Minute)
	w.pr = green(secondHead, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 2)
	assert.Equal(t, TaskReady, reviews[1].Status)
	assert.Contains(t, reviews[1].Spec, "Head: "+secondHead)
}

// Scenario (review round 2 of PR #1809, P1 1, the `continues` path): a Task that continues the author's branch is
// still running, so the new head's review waits for that Task's own read. The older head's review is superseded
// anyway, never left able to run.
func TestARunningContinuationStillSupersedesTheOlderReview(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	author := w.author("narrow", "Fix it.")

	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)
	old := w.reviews()[0]

	w.advance(time.Minute)
	more := w.tasks(NewTask{Ref: "more", Profile: "implementer", Kind: "narrow", Continues: author.ID,
		Spec: "Fix the rest."})[0]
	w.start(more.ID)

	w.advance(time.Minute)
	w.pr = green(secondHead, "")
	w.follow()

	assert.Equal(t, TaskCanceled, w.task(old.ID).Status, "the newer head supersedes the older review")
	assert.Len(t, w.reviews(), 1, "the continuation's own read starts its review")
}

// Scenario (review round 2 of PR #1809, P1 2): the owner pressed Cancel Task on a green head's review. No pass
// starts it again for that head. A review the control plane itself superseded is not the owner's cancel: the head
// it named gets its review when it is the newest the host answers again.
func TestAnOwnerCanceledReviewIsNotStartedAgain(t *testing.T) {
	t.Parallel()

	t.Run("owner", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		w.author("narrow", "Fix it.")
		w.pr = green(firstHead, "")
		w.follow()
		require.Len(t, w.reviews(), 1)
		require.NoError(t, w.s.CancelTask(t.Context(), w.reviews()[0].ID))

		w.advance(time.Minute)
		w.follow()
		w.follow()
		assert.Len(t, w.reviews(), 1, "the owner canceled this head's review")
	})

	t.Run("superseded", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		w.author("narrow", "Fix it.")
		w.pr = green(firstHead, "")
		w.follow()
		require.Len(t, w.reviews(), 1)
		first := w.reviews()[0]

		w.advance(time.Minute)
		w.pr = green(secondHead, "")
		w.follow()
		require.Len(t, w.reviews(), 2)
		require.Equal(t, TaskCanceled, w.task(first.ID).Status)

		w.advance(time.Minute)
		w.pr = green(firstHead, "")
		w.follow()

		reviews := w.reviews()
		require.Len(t, reviews, 3, "the superseded head gets its review back")
		assert.Equal(t, TaskReady, reviews[2].Status)
		assert.Contains(t, reviews[2].Spec, "Head: "+firstHead)
	})
}

// Scenario (issue #1842, P1 1): two GitHub App reads observe the same head C while its CI runs; a minute's pass
// started between them reads an older head B green and returns last. The second App read must refresh when C was
// observed, so the older pass cannot pass the comparison and create a review Task for B.
func TestARepeatedReadOfTheSameHeadRefreshesItsObservedTime(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	r, ok := githost.ParseRequest(startedPR, githost.KnownKind)
	require.True(t, ok)

	pendingC := green(thirdHead, "")
	pendingC.Pending = []string{"Required"}

	// Initial pass finds the pull request at head C waiting for CI (t0).
	w.pr = pendingC
	w.follow()
	assert.Empty(t, w.reviews())

	// First App read at t1 observes head C still waiting for CI.
	w.advance(time.Second)
	_, err := w.s.StartReviewOf(t.Context(), r, func(context.Context) (githost.RequestState, error) {
		return pendingC, nil
	})
	require.NoError(t, err)
	assert.Empty(t, w.reviews())

	// Minute pass starts at t2; before it returns stale head B green, a second App read at t3 observes head C again.
	w.advance(time.Second)
	read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		w.advance(time.Second)
		_, err := w.s.StartReviewOf(ctx, r, func(context.Context) (githost.RequestState, error) {
			return pendingC, nil
		})
		require.NoError(t, err)
		w.advance(time.Second)
		r.Repo = f.Repo

		return r, green(secondHead, ""), nil
	}
	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))

	assert.Empty(t, w.reviews(), "the slower pass holding older head B creates no review")

	// Once head C goes green, its own read starts its review.
	w.advance(time.Minute)
	w.pr = green(thirdHead, "")
	w.follow()

	reviews := w.reviews()
	require.Len(t, reviews, 1)
	assert.Equal(t, TaskReady, reviews[0].Status)
	assert.Contains(t, reviews[0].Spec, "Head: "+thirdHead)
}

// Scenario (issue #1842, P1 2): the owner cancels a running review of head A; before the node confirms the stop, a
// pass reads head B. The head change must not record the already-canceling review in review_superseded, so when the
// stop confirms and head A returns, the owner's cancel stands and head A gets no new review.
func TestAHeadChangeWhileAnOwnerCanceledReviewStopsKeepsTheOwnersCancel(t *testing.T) {
	t.Parallel()

	w := &reviewWorld{world: roleWorld(t)}
	chat, err := w.s.CreateChat(t.Context(), "", "Ship the fix")
	require.NoError(t, err)
	w.chat = chat.ID
	w.run, err = w.s.CreateRun(t.Context(), NewRun{
		Objective: "Ship the fix", CreatedBy: "pi", ChatID: chat.ID, Repo: "kl3inIT/hypomnema",
	})
	require.NoError(t, err)

	author := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Kind: "narrow", Spec: "Fix it."})[0]
	authorDispatches := w.schedule().Created
	require.Len(t, authorDispatches, 1)
	require.NoError(t, w.finish(w.begin(authorDispatches[0]),
		withPR(success("Opened the pull request; a review comes first."), startedPR)))
	require.Equal(t, TaskSucceeded, w.task(author.ID).Status)

	w.pr = green(firstHead, "")
	w.follow()
	require.Len(t, w.reviews(), 1)
	first := w.reviews()[0]

	created := w.schedule().Created
	require.Len(t, created, 1)
	d := w.dispatchOf(created[0])
	c := w.begin(d.ID)

	require.NoError(t, w.s.CancelTask(t.Context(), first.ID))
	require.Equal(t, TaskRunning, w.task(first.ID).Status)
	require.Equal(t, DispatchStopping, w.dispatchOf(d.ID).Status)

	// Head moves to B while the node is still stopping head A's review.
	w.advance(time.Minute)
	w.pr = green(secondHead, "")
	w.follow()
	require.Len(t, w.reviews(), 2)
	assert.Contains(t, w.reviews()[1].Spec, "Head: "+secondHead)

	// The node confirms the stop; head A's review is now canceled.
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	require.Equal(t, TaskCanceled, w.task(first.ID).Status)

	// Head A returns (e.g. revert / force-push): the owner's cancel still holds.
	w.advance(time.Minute)
	w.pr = green(firstHead, "")
	w.follow()

	assert.Len(t, w.reviews(), 2, "head A's review is not recreated after the owner canceled it")
}

// roundTripFunc answers an HTTP request in tests without opening a socket.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Scenario (issue #1820, P2 1): a read-only architect Task uses `continues` on a branch that already has an
// implementer's pull request. The architect never pushes, so it must not be counted as the pull request's author
// (creating a broad review of the architect) nor block the implementer's own narrow review while running or after it
// succeeds.
func TestAnArchitectContinuingABranchIsNotCountedAsItsAuthor(t *testing.T) {
	t.Parallel()

	addArchitect := func(t *testing.T, w *reviewWorld) {
		t.Helper()

		_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "architect",
			"name: architect\ndescription: Design without editing.\npreset: report\nruntime: codex\n")
		require.NoError(t, err)
	}

	t.Run("after architect succeeds", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		addArchitect(t, w)
		w.branchHello(w.node.ID, true)
		author := w.author("narrow", "Fix the retry loop.")

		w.advance(time.Minute)
		architect := w.tasks(NewTask{
			Ref: "design", Profile: "architect", Kind: "broad", Continues: author.ID,
			Spec: "Review the design on this branch without changing files.",
		})[0]
		_, c := w.start(architect.ID)
		require.NoError(t, w.finish(c, success("Read-only design notes; nothing pushed.")))

		w.pr = green(firstHead, "")
		w.follow()

		reviews := w.reviews()
		require.Len(t, reviews, 1, "one reviewer Task for the implementer's pull request")
		assert.Equal(t, "narrow", reviews[0].Kind, "review follows the implementer's kind, not the architect's broad")
		assert.Contains(t, reviews[0].Spec, "## The spec the change was made from (Task "+author.ID+")")
		assert.NotContains(t, reviews[0].Spec, architect.ID)
	})

	t.Run("while architect runs", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		addArchitect(t, w)
		w.branchHello(w.node.ID, true)
		author := w.author("narrow", "Fix the retry loop.")

		w.advance(time.Minute)
		architect := w.tasks(NewTask{
			Ref: "design", Profile: "architect", Kind: "broad", Continues: author.ID,
			Spec: "Read-only follow-up analysis.",
		})[0]
		w.start(architect.ID)

		w.pr = green(firstHead, "")
		w.follow()

		reviews := w.reviews()
		require.Len(t, reviews, 1, "a running read-only architect does not block the implementer's review")
		assert.Equal(t, "narrow", reviews[0].Kind)
		assert.Contains(t, reviews[0].Spec, "## The spec the change was made from (Task "+author.ID+")")
	})
}

// Scenario (issue #1820, P2 2): GitHub's GraphQL rollup returns only a pending CodeRabbit check before any CI
// workflow or other check has started (Checks=1, Pending=["CodeRabbit"], Completed=""). The head is not green and
// must not start a review early.
func TestACodeRabbitOnlyPendingRollupDoesNotStartReview(t *testing.T) {
	t.Parallel()

	rollup := `{"data":{"repository":{"pullRequest":{"state":"OPEN","mergeable":"MERGEABLE",` +
		`"headRefOid":"` + firstHead + `","headRefName":"hyp/x","commits":{"nodes":[{"commit":{` +
		`"statusCheckRollup":{"contexts":{"nodes":[` +
		`{"__typename":"CheckRun","name":"CodeRabbit","status":"IN_PROGRESS","conclusion":null,` +
		`"startedAt":"2026-12-03T10:00:00Z","isRequired":false}` +
		`]}},"checkSuites":{"nodes":[]}}}]}}}}}`

	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(rollup)),
		}, nil
	})}
	r, ok := githost.ParseRequest(startedPR, githost.KnownKind)
	require.True(t, ok)

	st, err := githost.ReadRequest(t.Context(), client, githost.GitHub, r, "the-token")
	require.NoError(t, err)
	require.Equal(t, 1, st.Checks)
	require.Equal(t, []string{codeRabbitCheck}, st.Pending)
	require.Empty(t, st.Completed)

	assert.Equal(t, reviewNotDue, reviewDue(st, t0), "CodeRabbit alone pending is not green CI")
	assert.Equal(t, reviewNotDue, reviewDue(st, t0.Add(codeRabbitWait)),
		"even past codeRabbitWait without any completed CI")

	w := newReviewWorld(t)
	w.author("narrow", "Fix it.")
	w.pr = st
	w.follow()
	assert.Empty(t, w.reviews(), "no review started before real CI runs")
}

// Scenario (issue #1820, P2 3): a Run on a registered GitLab host with a token follows an open merge request.
// While its head_pipeline runs no review starts; once head_pipeline.status is "success", the control plane creates
// one reviewer Task for that head.
func TestAGreenGitLabMergeRequestGetsOneReviewerTask(t *testing.T) {
	t.Parallel()

	const (
		glHost = "gitlab.company.example"
		glRepo = "team/platform/api"
		glMR   = "https://gitlab.company.example/team/platform/api/-/merge_requests/7"
	)

	w := newReviewWorld(t)
	_, err := w.s.AddGitHost(t.Context(), glHost, githost.GitLab)
	require.NoError(t, err)

	w.run, err = w.s.CreateRun(t.Context(), NewRun{
		Objective: "Ship GitLab fix", CreatedBy: "pi", ChatID: w.chat,
		Repo: "https://" + glHost + "/" + glRepo,
	})
	require.NoError(t, err)

	author := w.tasks(NewTask{Ref: "fix", Profile: "implementer", Kind: "narrow", Spec: "Fix the GitLab MR."})[0]
	_, c := w.start(author.ID)
	require.NoError(t, w.finish(c, withPR(success("Opened the merge request."), glMR)))

	pipelineStatus := "running"
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		body := `{"state":"opened","has_conflicts":false,"sha":"` + firstHead + `","source_branch":"hyp/` +
			author.ID + `","head_pipeline":{"status":"` + pipelineStatus + `"}}`

		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})}

	read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		r := githost.Request{Repo: f.Repo, Number: 7}
		st, err := githost.ReadRequest(ctx, client, githost.GitLab, r, "gl-token")

		return r, st, err
	}

	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))
	assert.Empty(t, w.reviews(), "no review while head_pipeline is running")

	pipelineStatus = "success"
	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))

	reviews := w.reviews()
	require.Len(t, reviews, 1, "one reviewer Task once head_pipeline succeeds")
	assert.Equal(t, "narrow", reviews[0].Kind)
	assert.True(t, strings.HasPrefix(reviews[0].Spec, "Review pull request: "+glMR+"\nHead: "+firstHead+"\n"),
		reviews[0].Spec)
}

// Scenario (PR #1979 review, P1): a narrow Task pushes a head and opens the pull request, then a quick Task continues
// it to fix CI and pushes another head. The status gate makes that head pending, so the control plane must start the
// reviewer too, or the pull request waits for a review nobody makes.
func TestAQuickTaskContinuingANarrowTaskGetsItsPullRequestReviewed(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	narrow := w.tasks(NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the retry"})[0]
	c := pushes(t, w.world, narrow, firstHead)
	require.NoError(t, w.finish(c, withPR(success("Opened the pull request."), startedPR)))

	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "fix CI",
		Continues: narrow.ID})[0]
	c = pushes(t, w.world, quick, secondHead)
	require.NoError(t, w.finish(c, withPR(success("Fixed CI."), startedPR)))

	w.advance(time.Minute)
	w.pr = green(secondHead, "")
	w.follow()
	w.follow()

	require.Len(t, w.reviews(), 1, "the narrow Task's work needs a review the quick Task does not waive")
}

// A quick Task alone on its branch still gets no reviewer.
func TestAQuickTaskAloneGetsNoReviewer(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	w.branchHello(w.node.ID, true)
	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "tiny"})[0]
	c := pushes(t, w.world, quick, firstHead)
	require.NoError(t, w.finish(c, withPR(success("Opened."), startedPR)))

	w.advance(time.Minute)
	w.pr = green(firstHead, "")
	w.follow()
	assert.Empty(t, w.reviews())
}

// Scenario (issue #1891; PR #990, run_ok7emcr4): a Run already has four succeeded reviewer Tasks whose summaries had
// no Head: (or predated review_verdicts and review_stall_todos), ending incorrect. When the follower reads a green
// head, it creates no automatic reviewer Task — whether the Run is still waiting on the owner or its active stall
// event was cleared by another Task.
func TestPRPastCapWithoutVerdictRowsGetsNoAutomaticReview(t *testing.T) {
	t.Parallel()

	for _, clearStall := range []bool{false, true} {
		name := "waiting_for_owner"
		if clearStall {
			name = "stall_cleared_by_other_task"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newReviewWorld(t)
			w.author("narrow", "Fix it.")

			for range 4 {
				w.advance(time.Minute)
				review := w.tasks(NewTask{
					Ref: "review", Profile: "reviewer", Kind: "narrow",
					Spec: "Review pull request: " + startedPR + "\n",
				})[0]
				finishReview(w.world, review.ID, "Verdict: incorrect\n[P1] still broken.", nil)
			}

			// Simulate pre-#1331 history: no open review_stall_todos row exists, and headless reviews recorded no
			// review_verdicts rows.
			_, err := w.db.ExecContext(t.Context(), `DELETE FROM review_stall_todos`)
			require.NoError(t, err)

			verdicts, err := w.s.read().ListReviewVerdicts(t.Context(), startedPR)
			require.NoError(t, err)
			require.Empty(t, verdicts, "headless / pre-#953 reviews have no review_verdicts rows")

			if clearStall {
				// Another Task in the Run clears LatestRunTaskEvent's ReviewStall; the round count alone must still
				// hold the automatic review.
				note := w.tasks(NewTask{Ref: "note", Profile: "explorer", Kind: "quick", Spec: "Inspect logs."})[0]
				w.succeed(note.ID, "Checked.")
			}

			w.advance(time.Minute)
			w.pr = green(fourthHead, "")
			w.follow()

			assert.Len(t, w.reviews(), 4, "no fifth automatic review past the round limit")
			assert.Equal(t, 1, w.reviewEscalations(), "the coordinator is told the head is held")
		})
	}
}

// Scenario (issue #1891): reviewAfterTask counts every succeeded review round with a verdict, not only incorrect ones.
// After round 1 correct, round 2 incorrect, round 3 incorrect, the PR is at its cap: no automatic review or fix round
// starts even without an open Inbox item. Conversely, when round 3 ends correct, a later green head (such as a clean
// base merge) still gets its automatic review.
func TestMixedVerdictRoundsMatchTheReviewCap(t *testing.T) {
	t.Parallel()

	t.Run("at_cap_ending_incorrect", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		author := w.author("narrow", "Fix it.")

		for i, verdict := range []string{"correct", "incorrect", "incorrect"} {
			w.advance(time.Minute)
			head := []string{firstHead, secondHead, thirdHead}[i]
			review := w.coordinatorReview(head)
			finishReview(w.world, review.ID, "Verdict: "+verdict+"\nHead: "+head+"\nFindings.", nil)
		}

		// Drop the Inbox item and clear the active stall to exercise the verdict-count check directly.
		_, err := w.db.ExecContext(t.Context(), `DELETE FROM review_stall_todos`)
		require.NoError(t, err)
		note := w.tasks(NewTask{Ref: "note", Profile: "explorer", Kind: "quick", Spec: "Check."})[0]
		w.succeed(note.ID, "Done.")

		// No fix round for the third (incorrect) head.
		w.advance(time.Minute)
		w.pr = green(thirdHead, "")
		w.follow()
		assert.Empty(t, w.continuations(author.ID), "no automatic fix round at the 3-round cap")

		// No automatic review for a new green head either.
		w.advance(time.Minute)
		w.pr = green(fourthHead, "")
		w.follow()
		assert.Len(t, w.reviews(), 3, "no fourth automatic review at the 3-round cap")
	})

	t.Run("at_cap_ending_correct_allows_later_head", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		w.author("narrow", "Fix it.")

		for i, verdict := range []string{"incorrect", "incorrect", "correct"} {
			w.advance(time.Minute)
			head := []string{firstHead, secondHead, thirdHead}[i]
			review := w.coordinatorReview(head)
			finishReview(w.world, review.ID, "Verdict: "+verdict+"\nHead: "+head+"\nDone.", nil)
		}

		w.advance(time.Minute)
		w.pr = green(fourthHead, "")
		w.follow()
		assert.Len(t, w.reviews(), 4, "a clean head after a correct verdict still gets its review")
	})
}
