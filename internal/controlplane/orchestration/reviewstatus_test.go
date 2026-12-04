package orchestration

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// statusHost is a host the `review` status is read from and posted to: one pull request state for every read,
// unless byNumber names one for the request's number. find finds a branch's pull request; without it a branch has
// none.
type statusHost struct {
	state    githost.RequestState
	byNumber map[int]githost.RequestState
	readErr  error
	reads    int
	find     ReadPullRequest
	finds    []string
	posted   []ReviewStatus
}

func (h *statusHost) host() ReviewStatusHost {
	return ReviewStatusHost{
		Find: func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
			h.finds = append(h.finds, f.Branch)
			if h.find == nil {
				return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
			}

			return h.find(ctx, f)
		},
		Read: func(_ context.Context, _ githost.Kind, r githost.Request) (githost.RequestState, error) {
			h.reads++
			if st, ok := h.byNumber[r.Number]; ok {
				return st, h.readErr
			}

			return h.state, h.readErr
		},
		Post: func(_ context.Context, s ReviewStatus) error {
			h.posted = append(h.posted, s)

			return nil
		},
	}
}

var reviewRequest840 = githost.Request{Repo: githost.Repo{Host: "github.com", Path: "owner/repo"}, Number: 840}

const (
	statusHead    = "0c6ca51b4e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b"
	statusNewHead = "d45b955b0a1b2c3d4e5f60718293a4b5c6d7e8f9"
)

// Scenario (issue #1279): a reviewer's verdict correct for a head posts the commit status `review` = success on
// exactly that head, naming the reviewer Task, once. A push makes a new head, which has none until it is reviewed; its own correct verdict posts it there.
func TestACorrectVerdictPostsReviewSuccessOnExactlyItsHead(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
	finishReview(world, review.ID, "Verdict: correct\nHead: "+statusHead+"\nEvidence: test-verified", nil)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, ReviewStatus{
		PullRequest: reviewPR, Kind: githost.GitHub, Request: reviewRequest840, Head: statusHead,
		State: githost.StatusSuccess, Description: "correct: reviewed by Task " + review.ID, TaskID: review.ID,
	}, h.posted[0])

	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a status is posted once")

	h.state.Head = statusNewHead
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a new head has none until it is reviewed")

	later := world.tasks(NewTask{Ref: "later", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusNewHead})[0]
	finishReview(world, later.ID, "Verdict: correct\nHead: "+statusNewHead+"\nEvidence: test-verified", nil)
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 2)
	assert.Equal(t, statusNewHead, h.posted[1].Head)
	assert.Equal(t, githost.StatusSuccess, h.posted[1].State)
	assert.Equal(t, later.ID, h.posted[1].TaskID)
}

// Scenario (issue #1279, review round 1): a status goes only on the very head a verdict names. A head that shares
// the verdict's first digits is another commit and gets nothing; a verdict naming an abbreviated head names no
// commit exactly, and gets nothing either.
func TestAVerdictGoesOnlyOnTheExactHeadItNames(t *testing.T) {
	t.Parallel()

	const sharing = "0c6ca51bffffffffffffffffffffffffffffffff"

	for _, scenario := range []struct{ name, verdictHead, prHead string }{
		{"a head sharing its prefix", statusHead, sharing},
		{"an abbreviated verdict", "0c6ca51b", statusHead},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			world := newWorld(t)
			review := world.tasks(NewTask{Ref: "review", Profile: "reviewer",
				Spec: reviewSpec + "\nHead: " + scenario.verdictHead})[0]
			finishReview(world, review.ID, "Verdict: correct\nHead: "+scenario.verdictHead, nil)

			h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: scenario.prHead}}
			require.NoError(t, world.s.PostReviewStatuses(t.Context(), h.host()))
			assert.Empty(t, h.posted)
		})
	}
}

// Scenario (issue #1279): the pull request moved past the reviewed head before the status was posted. Nothing is
// posted, on either head, and the verdict is not read again.
func TestAVerdictOnAHeadThePullRequestMovedPastPostsNothing(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
	finishReview(world, review.ID, "Verdict: correct\nHead: "+statusHead, nil)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted)

	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Equal(t, 1, h.reads, "a dropped status is not read again")

	h.state = githost.RequestState{Status: githost.RequestMerged, Head: statusHead}
	other := world.tasks(NewTask{Ref: "other", Profile: "reviewer",
		Spec: "Review pull request: https://github.com/owner/repo/pull/841\nHead: " + statusHead})[0]
	finishReview(world, other.ID, "Verdict: correct\nHead: "+statusHead, nil)
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "a pull request no longer open gets none")
}

// An incorrect verdict fails GitHub's review status, while a blocked review leaves it pending.
// Each posts on the head it judged and carries the review's first finding.
func TestAnIncorrectOrBlockedVerdictPostsItsFirstFinding(t *testing.T) {
	t.Parallel()

	for _, scenario := range []struct {
		name, summary, description string
		state                      githost.StatusState
	}{
		{"incorrect", "Verdict: incorrect\nHead: " + statusHead + "\nEvidence: test-verified\nMerge state: CLEAN\n\n" +
			"Hold the pull request.\n\n## Execution\n\n- `go test ./...` passed.\n\n## Findings\n\n" +
			"- **P1 — The change loses data.** A retry drops the row.\n- P2 — a typo.",
			"incorrect: P1 — The change loses data. A retry drops the row.", githost.StatusFailure},
		{"inline", "Verdict: incorrect\nHead: " + statusHead + "\nFindings: [P1] the change loses data",
			"incorrect: [P1] the change loses data", githost.StatusFailure},
		{"blocked", "Verdict: blocked\nHead: " + statusHead + "\nEvidence: blocked\n\nThe test database would not start.",
			"blocked: The test database would not start.", githost.StatusPending},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()

			world := newWorld(t)
			review := world.tasks(NewTask{Ref: "review", Profile: "reviewer",
				Spec: reviewSpec + "\nHead: " + statusHead})[0]
			finishReview(world, review.ID, scenario.summary, nil)

			h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
			require.NoError(t, world.s.PostReviewStatuses(t.Context(), h.host()))
			require.Len(t, h.posted, 1)
			assert.Equal(t, scenario.state, h.posted[0].State)
			assert.Equal(t, statusHead, h.posted[0].Head)
			assert.Equal(t, scenario.description, h.posted[0].Description)
		})
	}
}

// Scenario (issue #1279, review round 1): a quick Task's pull request needs no worker review. It is kept when the
// Task succeeds, so the coordinator may finish the Run at once: the next pass finds the pull request by the Task's
// branch and posts `review` = success, saying why, on its head, and on a new head once pushed. A narrow Task's
// pull request in the same Run gets none until it is reviewed. Once merged it is not looked up again.
func TestAQuickTasksPullRequestGetsReviewSuccessWithItsReason(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Ship two changes", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	tasks := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "rename the setting"},
		NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the retry"})
	quick := tasks[0]

	for _, task := range tasks {
		_, c := w.start(task.ID)
		if task.ID == quick.ID {
			recordPush(t, w, c, task, statusHead)
			recordPush(t, w, c, task, statusNewHead)
		}

		done := success("Opened the pull request.")
		done.Result.Evidence = nil
		require.NoError(t, w.finish(c, done))
	}

	require.NoError(t, w.s.FinishRun(ctx, w.run.ID), "the coordinator finishes the Run before any pass")

	repo := githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}
	head := statusHead
	merged := false
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	h.find = func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		st := githost.RequestState{Status: githost.RequestOpen, Head: head, Branch: f.Branch}
		if merged {
			st.Status = githost.RequestMerged
		}

		return githost.Request{Repo: repo, Number: 1}, st, nil
	}

	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Equal(t, []string{"hyp/" + quick.ID}, h.finds, "only the quick Task's branch is looked up")
	require.Len(t, h.posted, 1, "the narrow Task's pull request waits for its review")
	assert.Equal(t, ReviewStatus{
		PullRequest: "https://github.com/kl3inIT/hypomnema/pull/1", Kind: githost.GitHub,
		Request: githost.Request{Repo: repo, Number: 1}, Head: statusHead, State: githost.StatusSuccess,
		Description: "no review needed: quick Task " + quick.ID, TaskID: quick.ID,
	}, h.posted[0])

	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a head read again is not posted again")

	head, h.state.Head = statusNewHead, statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 2, "a new head of a quick Task's pull request gets its own")
	assert.Equal(t, statusNewHead, h.posted[1].Head)

	merged = true
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	finds := len(h.finds)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.finds, finds, "a merged pull request is not looked up again")
}

// Scenario (issue #1279): a repository the control plane holds no token for is not followed: nothing is posted,
// and the status is not tried again.
func TestAnUnfollowedRepositoryGetsNoReviewStatus(t *testing.T) {
	t.Parallel()

	world := newWorld(t)
	ctx := t.Context()
	review := world.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
	finishReview(world, review.ID, "Verdict: correct\nHead: "+statusHead, nil)

	h := &statusHost{readErr: ErrCannotFollow}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted)

	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	assert.Equal(t, 1, h.reads, "an unfollowed repository is not asked again")
}

// reviewStatusVersions are the versions of the migration before issue #1279's and of its own, found by its name: it
// is named by its time until it is numbered right before its merge.
func reviewStatusVersions(t *testing.T) (before, own int64) {
	t.Helper()

	entries, err := fs.ReadDir(migrations, "migrations")
	require.NoError(t, err)

	for _, e := range entries {
		version, err := strconv.ParseInt(strings.SplitN(e.Name(), "_", 2)[0], 10, 64)
		require.NoError(t, err)

		if strings.HasSuffix(e.Name(), "_review_statuses.sql") {
			return before, version
		}

		before = version
	}

	require.FailNow(t, "no review_statuses migration")

	return 0, 0
}

// Scenario (issue #1279): the pull requests open when the control plane takes this change get the status of their
// latest verdict: the migration queues it, and the first pass posts it on a pull request still open at that head.
// An earlier verdict on another head of the same pull request is not posted.
func TestTheMigrationQueuesEachPullRequestsLatestVerdict(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	world := newWorld(t)

	before, own := reviewStatusVersions(t)
	p, err := provider(world.db)
	require.NoError(t, err)

	// Task creation uses today's schema. Only the verdict rows need to predate the migration under test.
	first := world.tasks(NewTask{Ref: "first", Profile: "reviewer", Spec: reviewSpec})[0]
	later := world.tasks(NewTask{Ref: "later", Profile: "reviewer", Spec: reviewSpec})[0]

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)

	for _, v := range []struct{ task, head, verdict string }{
		{first.ID, statusHead, "incorrect"}, {later.ID, statusNewHead, "correct"},
	} {
		world.advance(time.Minute)
		_, err = world.db.ExecContext(ctx, `INSERT INTO review_verdicts (task_id, pull_request, head_sha, verdict,
			created_at) VALUES (?, ?, ?, ?, ?)`, v.task, reviewPR, v.head, v.verdict, world.clock.now.UnixMilli())
		require.NoError(t, err)
	}

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)
	_, err = p.Up(ctx)
	require.NoError(t, err)

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
	require.NoError(t, world.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, githost.StatusSuccess, h.posted[0].State)
	assert.Equal(t, statusNewHead, h.posted[0].Head)
	assert.Equal(t, later.ID, h.posted[0].TaskID)
	assert.Equal(t, 1, h.reads, "only the latest verdict is queued")
}

// recordPush has the running Dispatch of c report that it published sha to task's branch, as the node reports a
// push through publish_branch.
func recordPush(t *testing.T, w *world, c NodeCall, task Task, sha string) {
	t.Helper()

	current := w.task(task.ID)
	require.NoError(t, w.s.RecordPublishedHead(t.Context(), w.again(c),
		PublishedHead{Branch: TaskPushBranch(current.ID, current.PushBranch), SHA: sha}))
}

// quickWorld is a world with a quick Task that succeeded without naming its pull request, in a Run of
// kl3inIT/hypomnema the coordinator finished, having reported pushing heads (statusHead when none is named).
func quickWorld(t *testing.T, heads ...string) (*world, Task) {
	t.Helper()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Rename it", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "rename the setting"})[0]
	_, c := w.start(quick.ID)

	if len(heads) == 0 {
		heads = []string{statusHead}
	}

	for _, sha := range heads {
		recordPush(t, w, c, quick, sha)
	}

	done := success("Opened the pull request.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))
	require.NoError(t, w.s.FinishRun(ctx, w.run.ID))

	return w, quick
}

// pullRequestOne is a host whose branch has pull request 1, open at *head, or none while *head is "".
func pullRequestOne(head *string) ReadPullRequest {
	repo := githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}

	return func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		if *head == "" {
			return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
		}

		return githost.Request{Repo: repo, Number: 1},
			githost.RequestState{Status: githost.RequestOpen, Head: *head, Branch: f.Branch}, nil
	}
}

// pushes starts a Dispatch of the Task and has it publish sha to its branch, as the node reports a push; the clock
// moves first, so this Dispatch starts after any before it.
func pushes(t *testing.T, w *world, task Task, sha string) NodeCall {
	t.Helper()

	w.advance(time.Minute)
	_, c := w.start(task.ID)
	recordPush(t, w, c, task, sha)

	return c
}

// Scenario (issue #1279, review round 2): a narrow Task continues the quick Task's pull request from a new Run.
// From then on the heads it pushes need their review: no "no review needed" is posted on them, neither from the
// next lookup nor from one queued before the narrow Task pushed.
func TestAQuickPullRequestContinuedByANarrowTaskNeedsItsReview(t *testing.T) {
	t.Parallel()

	w, quick := quickWorld(t, statusHead, statusNewHead)
	ctx := t.Context()

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen}, find: pullRequestOne(&head)}
	h.state.Head = head
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1, "the quick Task's own head needs no review")

	failing := h.host()
	failing.Post = func(context.Context, ReviewStatus) error { return errors.New("GitHub answered HTTP 502") }
	head, h.state.Head = statusNewHead, statusNewHead
	require.Error(t, w.s.PostReviewStatuses(ctx, failing), "the new head's status is queued, not posted")

	next, err := w.s.CreateRun(ctx, NewRun{Objective: "Fix the rename", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)
	fix, err := w.s.CreateTasks(ctx, next.ID, []NewTask{{Ref: "fix", Profile: "implementer", Kind: "narrow",
		Spec: "fix the rename's callers", Continues: quick.ID}})
	require.NoError(t, err)
	pushes(t, w, fix[0], statusNewHead)

	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1, "a head the narrow Task pushed gets no \"no review needed\"")

	head, h.state.Head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.posted, 1)
}

// Scenario (issue #1279, review round 2): a quick Task's pull request whose Task succeeded before the control
// plane took this change is kept by the migration, with the pull request it found, and gets its status.
func TestTheMigrationKeepsAQuickTaskThatSucceededBefore(t *testing.T) {
	t.Parallel()

	w, quick := quickWorld(t)
	ctx := t.Context()

	d, err := w.s.read().LastDispatchOfTask(ctx, quick.ID)
	require.NoError(t, err)

	before, own := reviewStatusVersions(t)
	p, err := provider(w.db)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, before)
	require.NoError(t, err)
	_, err = w.db.ExecContext(ctx, `INSERT INTO pull_request_lookups (dispatch_id, url, since) VALUES (?, ?, ?)`,
		d.ID, "https://github.com/kl3inIT/hypomnema/pull/1", w.clock.now.UnixMilli())
	require.NoError(t, err)

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)
	_, err = p.Up(ctx)
	require.NoError(t, err)

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	h.find = func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		require.NotNil(t, f.Hint, "the pull request it found is the hint")
		assert.Equal(t, 1, f.Hint.Number)

		return pullRequestOne(&head)(ctx, f)
	}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, "no review needed: quick Task "+quick.ID, h.posted[0].Description)
}

// Scenario (issue #1279, review round 2): a worker opens the quick Task's pull request well after the Task
// succeeded. Its branch is looked up every pass for the first minutes, then less often, for a day: the late pull
// request still gets its status, and a branch that never gets one is let go after the day.
func TestALatePullRequestOfAQuickTaskStillGetsItsStatus(t *testing.T) {
	t.Parallel()

	w, _ := quickWorld(t)
	ctx := t.Context()

	head := ""
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}

	for range 5 {
		require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
		w.advance(time.Minute)
	}

	assert.Len(t, h.finds, 5, "looked up every pass at first")

	w.advance(30 * time.Minute)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	w.advance(time.Minute)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Len(t, h.finds, 6, "then less often")

	head = statusHead
	w.advance(20 * time.Minute)
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1, "a pull request opened late gets its status")

	other, _ := quickWorld(t)
	none := ""
	g := &statusHost{find: pullRequestOne(&none)}
	other.advance(reviewStatusWindow + time.Minute)
	require.NoError(t, other.s.PostReviewStatuses(ctx, g.host()))
	require.NoError(t, other.s.PostReviewStatuses(ctx, g.host()))
	assert.Empty(t, g.finds, "a branch without one for a day is let go")
}

// Scenario (issue #1279, review round 3): a narrow Task fails, a quick Task continues its pull request and
// succeeds, and the narrow Task is reopened and pushes a new head. Since issue #1977 the quick Task waives nothing
// of the narrow Task's pushed work, so neither head gets "no review needed".
func TestAReopenedNarrowTasksHeadOnAQuickPullRequestNeedsItsReview(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Fix it", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	narrow := w.tasks(NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the retry"})[0]
	c := pushes(t, w, narrow, "1111111111111111111111111111111111111111")
	require.NoError(t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: "tests failed"}}))
	for w.task(narrow.ID).Status != TaskFailed {
		w.advance(BackoffMax)
		w.failOnce(narrow.ID, FailureWorkerError)
	}

	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "finish the rename",
		Continues: narrow.ID})[0]
	c = pushes(t, w, quick, statusHead)
	done := success("Pushed the rename.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Empty(t, h.posted, "the narrow Task had pushed: the quick Task's head is not waived")

	require.NoError(t, w.s.ReopenTask(ctx, narrow.ID, false))
	pushes(t, w, narrow, statusNewHead)

	head, h.state.Head = statusNewHead, statusNewHead
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "the head the reopened narrow Task pushed gets no \"no review needed\"")
}

// Scenario (issue #1279, review round 3): a narrow Task continues the quick Task's pull request and is canceled
// before it runs. It never pushed: the head is still the quick Task's, and gets its "no review needed".
func TestANarrowTaskCanceledBeforeItRanLeavesTheQuickPullRequestItsStatus(t *testing.T) {
	t.Parallel()

	w, quick := quickWorld(t)
	ctx := t.Context()

	next, err := w.s.CreateRun(ctx, NewRun{Objective: "Fix the rename", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)
	fix, err := w.s.CreateTasks(ctx, next.ID, []NewTask{{Ref: "fix", Profile: "implementer", Kind: "narrow",
		Spec: "fix the rename's callers", Continues: quick.ID}})
	require.NoError(t, err)
	require.NoError(t, w.s.CancelTask(ctx, fix[0].ID))

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, "no review needed: quick Task "+quick.ID, h.posted[0].Description)
}

// Scenario (issue #1279, review round 4): on GitLab no Dispatch reports its pushes (publish_branch is GitHub's),
// so no head has a record of the quick Task pushing it. A quick Task succeeded; a quick Task that continues it
// failed; a narrow Task continues that and pushes a new head; the failed quick Task is reopened, starts and is
// canceled before it pushes. The head is the narrow Task's, unreviewed: no "no review needed" is posted on it, nor
// on any head without the quick Task's own push record.
func TestAHeadWithoutTheQuickTasksPushRecordGetsNoNoReviewStatus(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Rename it", CreatedBy: "pi",
		Repo: "https://gitlab.com/group/project.git"})
	require.NoError(t, err)

	first := w.tasks(NewTask{Ref: "first", Profile: "implementer", Kind: "quick", Spec: "rename the setting"})[0]
	w.advance(time.Minute)
	w.succeed(first.ID, "Opened the merge request.")

	again := w.tasks(NewTask{Ref: "again", Profile: "implementer", Kind: "quick", Spec: "rename the rest",
		Continues: first.ID})[0]
	for w.task(again.ID).Status != TaskFailed {
		w.advance(BackoffMax)
		w.failOnce(again.ID, FailureWorkerError)
	}

	narrow := w.tasks(NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the callers",
		Continues: again.ID})[0]
	w.advance(time.Minute)
	w.succeed(narrow.ID, "Pushed the fix.")

	require.NoError(t, w.s.ReopenTask(ctx, again.ID, false))
	w.advance(time.Minute)
	w.start(again.ID)
	require.NoError(t, w.s.CancelTask(ctx, again.ID))

	repo := githost.Repo{Host: "gitlab.com", Path: "group/project"}
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead}}
	h.find = func(_ context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		return githost.Request{Repo: repo, Number: 7},
			githost.RequestState{Status: githost.RequestOpen, Head: statusNewHead, Branch: f.Branch}, nil
	}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "a head no quick Task reported pushing gets no automatic status")
}

// Scenario (issue #1977): a narrow Task pushes a head to its branch, then a quick Task continues the pull request
// (to fix CI) and pushes another. The quick Task waives nothing it continues: its head gets no "no review needed",
// neither from the follower nor from the GitHub delivery, which makes it pending until a reviewer passes.
func TestAQuickTaskContinuingANarrowTaskDoesNotWaiveItsReview(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.branchHello(w.node.ID, true)
	ctx := t.Context()

	var err error

	w.run, err = w.s.CreateRun(ctx, NewRun{Objective: "Fix it", CreatedBy: "pi", Repo: "kl3inIT/hypomnema"})
	require.NoError(t, err)

	narrow := w.tasks(NewTask{Ref: "narrow", Profile: "implementer", Kind: "narrow", Spec: "fix the retry"})[0]
	c := pushes(t, w, narrow, "1111111111111111111111111111111111111111")
	require.NoError(t, w.finish(c, success("Opened the pull request.")))

	quick := w.tasks(NewTask{Ref: "quick", Profile: "implementer", Kind: "quick", Spec: "fix CI",
		Continues: narrow.ID})[0]
	c = pushes(t, w, quick, statusHead)
	done := success("Fixed CI.")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))
	require.NoError(t, w.s.FinishRun(ctx, w.run.ID))

	head := statusHead
	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead},
		find: pullRequestOne(&head)}
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	assert.Empty(t, h.posted, "the quick Task's head is not waived: the narrow Task's work is unreviewed")

	branch := TaskPushBranch(narrow.ID, w.task(narrow.ID).PushBranch)
	pr := githost.Request{Repo: githost.Repo{Host: "github.com", Path: "kl3inIT/hypomnema"}, Number: 1}
	require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, pr, branch, statusHead))
	require.NoError(t, w.s.PostReviewStatuses(ctx, h.host()))
	require.Len(t, h.posted, 1)
	assert.Equal(t, githost.StatusPending, h.posted[0].State)
	assert.Equal(t, "waiting for review", h.posted[0].Description)
}
