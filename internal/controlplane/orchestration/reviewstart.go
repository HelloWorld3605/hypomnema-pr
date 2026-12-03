package orchestration

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The control plane starts the review of a green pull request (issue #1801). A `narrow` or `broad` Task's pull
// request needs a reviewer from another vendor before it merges (the coordinator's `review` reference); the
// coordinator used to create that reviewer Task, and a green pull request sat unreviewed for as long as it forgot or
// waited (PR #1760, about 15 hours). Now the control plane creates it, as CodeRabbit reviews every pull request on
// open and on each push without being asked (docs.coderabbit.ai, code-review-overview) and Omnigent Polly's review
// step is fixed in its workflow (examples/polly/config.yaml:182-199).
//
// It does so when all of these hold, read from the host by the follower's minute pass (pullrequests.go) and by the
// GitHub App's check_suite and workflow_run deliveries (githubapp, App.handle):
//   - the pull request is the one found on the branch of a succeeded `narrow` or `broad` Task of an open Run, the
//     one of the open Runs' Tasks that pushed to that branch last, still open, at a full SHA head, and no Task of an
//     open Run that has not ended pushes to that branch;
//   - what was read is still the head: no reviewer Task of another head was made, and no push of another head was
//     reported, after the read (a stale read changes nothing);
//   - its CI is green at that head, as a wait for it judges (githost.ciOf; `gh pr checks --watch`), CodeRabbit's
//     check left aside;
//   - no verdict covers that head, and no reviewer Task of an open Run reviews it, unless it was canceled: one
//     reviewer Task per head, across the open Runs (a Task may continue a branch from another Run). Orca reports one CI result per head, deduplicated by each check's run id
//     (src/main/github/pr-watch/pr-check-occurrence.ts:72-117, evaluatePRCheckOccurrence); here a head is
//     reviewed once, so the key is the head, kept as the reviewer Task's own `Head:` line;
//   - fewer than maxReviewRounds reviews ended incorrect, or the last did not, and the owner's Inbox holds no review
//     limit item for the pull request (issue #871): after three incorrect rounds only the owner's "one more round",
//     carried out by the coordinator, starts another.
//
// Whenever an open head is read, green or not, a reviewer Task of an open Run for an older head that has not ended
// and has recorded no verdict is canceled: the newer head supersedes it, as a head's `review` status is of that
// commit only (reviewstatus.go). One with a verdict was reopened by a follow-up (the review reference's step 6) and
// is left to it. Its spec is the one the `review` reference has the
// coordinator write: `Review pull request:` and `Head:`, the spec the change was made from, and from the second round
// the earlier review and the author's answer, word for word, at medium effort; reviewedHead adds `## Reviewed head`.
//
// CodeRabbit never holds the review (owner, 2026-12-03): only its review in progress on that head is waited for, at
// most codeRabbitWait after the rest of the head's CI ended. Skipped, rate limited, failed, canceled or missing,
// the review starts without it.

// codeRabbitCheck is the name of CodeRabbit's check run on a head.
const codeRabbitCheck = "CodeRabbit"

// codeRabbitWait bounds the wait for a CodeRabbit review in progress, counted from when the rest of the head's CI
// ended: CodeRabbit's docs say its reviews "may take 7 to 30+ minutes depending on the scope of changes"
// (docs.coderabbit.ai/cli/cursor-integration, "Managing review duration", read 2026-12-03).
const codeRabbitWait = 30 * time.Minute

// reviewStart is what a look at a followed pull request did about its review.
type reviewStart string

const (
	reviewNotDue     reviewStart = "not_due"     // not a narrow or broad Task's, not open, or not green yet
	reviewDueNow     reviewStart = "due"         // green, and CodeRabbit does not hold it
	reviewWaiting    reviewStart = "waiting"     // a CodeRabbit review in progress, within codeRabbitWait
	reviewCovered    reviewStart = "covered"     // a verdict or a reviewer Task covers the head
	reviewHeld       reviewStart = "held"        // the review limit is reached: the owner decides (issue #871)
	reviewStarted    reviewStart = "started"     // a reviewer Task was created
	reviewNotStarted reviewStart = "not_started" // it could not be created; the coordinator is told once
)

// reviewDue says whether st is a head whose review may start now: open, at a full SHA, its CI green but for
// CodeRabbit, and CodeRabbit not reviewing it, or reviewing it for longer than codeRabbitWait.
func reviewDue(st githost.RequestState, now time.Time) reviewStart {
	others := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == codeRabbitCheck })
	}

	switch {
	case st.Status != githost.RequestOpen || !fullSHA.MatchString(strings.ToLower(st.Head)):
		return reviewNotDue
	case st.Checks == 0 || len(st.Failed) > 0 || len(others(st.Failing)) > 0 || len(others(st.Pending)) > 0:
		return reviewNotDue
	case !slices.Contains(st.Pending, codeRabbitCheck):
		return reviewDueNow
	}

	ended, err := time.Parse(time.RFC3339, st.Completed)
	if err == nil && now.Sub(ended) < codeRabbitWait {
		return reviewWaiting
	}

	// The bound passed, or no other check said when it ended: CodeRabbit does not hold the review.
	return reviewDueNow
}

// startReview acts on what was read of f's pull request (see above): it supersedes the reviews of older heads and,
// when the head is due, creates its reviewer Task. It decides on what the store holds, then, when there is something
// to write, decides again in the transaction that writes it, so a pass with nothing to do writes nothing.
func (s *Service) startReview(ctx context.Context, f FollowedRequest, st githost.RequestState) (reviewStart, error) {
	head := strings.ToLower(st.Head)
	if f.URL == "" || st.Status != githost.RequestOpen || !fullSHA.MatchString(head) {
		return reviewNotDue, nil
	}

	due := reviewDue(st, s.clock.Now())

	plan, err := s.reviewPlan(ctx, s.read(), f, head, due)
	if err != nil || (len(plan.supersede) == 0 && !plan.create) {
		return plan.outcome, err
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if plan, err = s.reviewPlan(ctx, q, f, head, due); err != nil {
			return err
		}

		return s.applyReviewPlan(ctx, q, now, f, head, &plan)
	})
	if err != nil {
		return plan.outcome, fmt.Errorf("starting the review of %s at %s: %w", f.URL, short(head), err)
	}

	return plan.outcome, nil
}

// reviewPlanned is what startReview is to do about one read of a pull request.
type reviewPlanned struct {
	outcome   reviewStart
	author    store.Task
	verdicts  []store.ReviewVerdict
	supersede []string // the reviewer Tasks of older heads to cancel
	create    bool     // whether to create the reviewer Task of the head
}

func (s *Service) reviewPlan(ctx context.Context, q *store.Queries, f FollowedRequest, head string, due reviewStart,
) (reviewPlanned, error) {
	plan := reviewPlanned{outcome: reviewNotDue}

	current, err := stillFollowed(ctx, q, f)
	if err != nil || !current {
		return plan, err
	}

	if plan.author, err = q.GetTask(ctx, f.TaskID); err != nil {
		return plan, notFound(err, "task", f.TaskID)
	}

	if plan.author.Kind != "narrow" && plan.author.Kind != "broad" {
		return plan, nil
	}

	if stale, err := pushedAfter(ctx, q, plan.author, f.readAt, head); err != nil || stale {
		return plan, err
	}

	reviewers, err := q.ReviewerTasksOfOpenRuns(ctx)
	if err != nil {
		return plan, fmt.Errorf("reading the reviewer tasks of the open runs: %w", err)
	}

	if plan.verdicts, err = q.ListReviewVerdicts(ctx, f.URL); err != nil {
		return plan, fmt.Errorf("reading the review verdicts of %s: %w", f.URL, err)
	}

	judged := map[string]bool{}
	for _, v := range plan.verdicts {
		judged[v.TaskID] = true
	}

	kindOf := registeredKind(ctx, q)
	covered := false

	for _, t := range reviewers {
		if !strings.EqualFold(specReviewTarget(t.Spec, kindOf), f.URL) || t.Status == string(TaskCanceled) {
			continue
		}

		at, ended := reviewHead(t.Spec), TaskStatus(t.Status).terminal()

		switch {
		case at != "" && sameCommit(at, head):
			covered = true
		case f.readAt > 0 && t.CreatedAt > f.readAt:
			// Made for another head after the read: the read is stale.
			return reviewPlanned{outcome: reviewNotDue}, nil
		case at == "":
			// A review the coordinator made without its head covers the pull request until it ends.
			covered = covered || !ended
		case !ended && !judged[t.ID]:
			plan.supersede = append(plan.supersede, t.ID)
		}
	}

	for _, v := range plan.verdicts {
		covered = covered || sameCommit(v.HeadSha, head)
	}

	switch {
	case covered:
		plan.outcome = reviewCovered
	case due != reviewDueNow:
		plan.outcome = due
	default:
		held, err := reviewLimitReached(ctx, q, f.URL, plan.verdicts)
		if err != nil || held {
			plan.outcome = reviewHeld

			return plan, err
		}

		plan.create, plan.outcome = true, reviewStarted
	}

	return plan, nil
}

// pushedAfter says whether author's branch is not to be reviewed from a read made at readAt of its head: another
// Task of an open Run still pushes to it, or pushed to it after author did (its own read starts the review), or a
// node reported pushing another head after the read (the read is stale).
func pushedAfter(ctx context.Context, q *store.Queries, author store.Task, readAt int64, head string) (bool, error) {
	branch := pushBranchOf(author)

	pushers, err := q.TasksPushingToOfOpenRuns(ctx, branch)
	if err != nil {
		return false, fmt.Errorf("reading the tasks that push to %s: %w", branch, err)
	}

	for _, t := range pushers {
		switch {
		case t.ID == author.ID || reviewerProfile(t.Profile):
		case !TaskStatus(t.Status).terminal():
			return true, nil
		case t.Status == string(TaskSucceeded) && t.FinishedAt.Int64 > author.FinishedAt.Int64:
			return true, nil
		}
	}

	if readAt == 0 {
		return false, nil
	}

	pushed, err := q.PushedOtherHeadSince(ctx, store.PushedOtherHeadSinceParams{
		Branch: branch, Sha: head, Since: readAt,
	})
	if err != nil {
		return false, fmt.Errorf("reading the pushes of %s: %w", branch, err)
	}

	return pushed > 0, nil
}

// reviewLimitReached says whether the automatic review of a pull request is held for the owner (issue #871): the
// owner's Inbox holds an open review limit item for it, or maxReviewRounds reviews ended incorrect and the last did
// too (reviewAfterTask opens the item then).
func reviewLimitReached(ctx context.Context, q *store.Queries, pr string, verdicts []store.ReviewVerdict,
) (bool, error) {
	items, err := q.OpenReviewStallTodosOfRequest(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("reading the review limit items of %s: %w", pr, err)
	}

	if len(items) > 0 {
		return true, nil
	}

	last := lastVerdict(verdicts)
	if last == nil || last.Verdict != "incorrect" {
		return false, nil
	}

	incorrect := map[string]bool{}

	for _, v := range verdicts {
		if v.Verdict == "incorrect" {
			incorrect[v.TaskID] = true
		}
	}

	return len(incorrect) >= maxReviewRounds, nil
}

// applyReviewPlan cancels the reviews plan supersedes and creates the one it plans; a creation refused is told to
// the coordinator once for that head.
func (s *Service) applyReviewPlan(ctx context.Context, q *store.Queries, now int64, f FollowedRequest, head string,
	plan *reviewPlanned,
) error {
	for _, id := range plan.supersede {
		if err := s.cancelTask(ctx, q, now, id); err != nil {
			return fmt.Errorf("canceling review task %s of an older head: %w", id, err)
		}
	}

	if !plan.create {
		return nil
	}

	nt, err := reviewTask(ctx, q, plan.author, f.URL, head, plan.verdicts)
	if err != nil {
		return err
	}

	_, err = s.insertTasks(ctx, q, now, plan.author.RunID, []NewTask{nt})

	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
		// Refused before any write: the coordinator is told once for this head, never left to find out.
		plan.outcome = reviewNotStarted

		return reviewRefused(ctx, q, now, f.RunID, f.TaskID, f.DispatchID, f.URL, head, reviewNotStarted, err.Error())
	default:
		return err
	}
}

// reviewTask is the reviewer Task of author's pull request pr at head, with the spec the `review` reference has the
// coordinator write (steps 3 and 7). Its last verdict on another head, if any, makes it a later round.
func reviewTask(ctx context.Context, q *store.Queries, author store.Task, pr, head string,
	verdicts []store.ReviewVerdict,
) (NewTask, error) {
	origin := author
	for seen := map[string]bool{origin.ID: true}; origin.Continues.Valid && !seen[origin.Continues.String]; {
		prev, err := q.GetTask(ctx, origin.Continues.String)
		if err != nil {
			break // a continued Task no longer kept: its own spec is the best there is
		}

		seen[prev.ID], origin = true, prev
	}

	var b strings.Builder

	fmt.Fprintf(&b, "Review pull request: %s\nHead: %s\n\n", pr, head)
	b.WriteString("The control plane started this review: the pull request's checks are green at this head.\n\n")
	fmt.Fprintf(&b, "## The spec the change was made from (Task %s)\n\n%s\n", origin.ID, strings.TrimSpace(origin.Spec))

	nt := NewTask{Ref: "review", Profile: "reviewer", Kind: author.Kind, ReviewOf: author.ID}

	if earlier := lastVerdict(verdicts); earlier != nil {
		review, err := q.GetTask(ctx, earlier.TaskID)
		if err != nil {
			return NewTask{}, notFound(err, "task", earlier.TaskID)
		}

		fmt.Fprintf(&b, "\n## Earlier review (Task %s)\n\n%s\n", review.ID, strings.TrimSpace(review.Result.String))

		if author.FinishedAt.Valid && author.FinishedAt.Int64 > earlier.CreatedAt {
			fmt.Fprintf(&b, "\n## The author's answer (Task %s)\n\n%s\n", author.ID,
				strings.TrimSpace(author.Result.String))
		}

		// From round 2 the reviewer checks the earlier findings and the diff since, at medium effort (step 7).
		nt.Effort = "medium"
	}

	nt.Spec = b.String()

	return nt, nil
}

// reviewUnderway refuses a new review of a head that a reviewer Task of an open Run, not ended yet, already
// reviews: one reviewer Task per head (issue #1801), whether the control plane or the coordinator made the first.
func reviewUnderway(ctx context.Context, q *store.Queries, nt NewTask) error {
	if !reviewerProfile(nt.Profile) {
		return nil
	}

	kindOf := registeredKind(ctx, q)
	pr, head := specReviewTarget(nt.Spec, kindOf), reviewHead(nt.Spec)

	if pr == "" || head == "" {
		return nil
	}

	tasks, err := q.ReviewerTasksOfOpenRuns(ctx)
	if err != nil {
		return fmt.Errorf("reading the reviewer tasks of the open runs: %w", err)
	}

	for _, t := range tasks {
		if !TaskStatus(t.Status).terminal() && reviewHead(t.Spec) != "" &&
			sameCommit(reviewHead(t.Spec), head) && strings.EqualFold(specReviewTarget(t.Spec, kindOf), pr) {
			return fmt.Errorf("%w: review Task %s already reviews %s at head %s; wait for its verdict",
				ErrConflict, t.ID, pr, head)
		}
	}

	return nil
}

// lastVerdict is the newest verdict that is not blocked, as reviewedHead takes it, or nil.
func lastVerdict(verdicts []store.ReviewVerdict) *store.ReviewVerdict {
	for i := range verdicts {
		if verdicts[i].Verdict != "blocked" {
			return &verdicts[i]
		}
	}

	return nil
}

// reviewRefused tells the coordinator, once for a Task and head, that the reviewer Task of pr at head could not be
// created (state not_started, on the author Task) or cannot run now (state waiting, on the reviewer Task; issue
// #1801 point 3).
func reviewRefused(ctx context.Context, q *store.Queries, now int64, runID, taskID, dispatchID, pr, head string,
	state reviewStart, reason string,
) error {
	told, err := q.ReviewEscalationOf(ctx, store.ReviewEscalationOfParams{TaskID: nullString(taskID), Head: head})
	if err != nil {
		return fmt.Errorf("reading whether task %s's review was told: %w", taskID, err)
	}

	if told > 0 {
		return nil
	}

	return emit(ctx, q, now, event{
		kind: EventEscalation, run: runID, task: taskID, dispatch: dispatchID,
		payload: map[string]any{
			"kind": string(EscalationReview), "state": string(state), "pull_request": pr, "head": head,
			"reason": reason,
		},
	})
}

// reviewWaits tells the coordinator once for its head that a reviewer Task of a pull request waits for a reason
// that does not end by itself: no reviewer entry of another vendor, no node (issue #1801 point 3). The Task still
// waits like any Task, its waiting reason saying why (#1424).
func reviewWaits(ctx context.Context, q *store.Queries, now int64, task store.Task, shown string) error {
	head := reviewHead(task.Spec)
	pr := specReviewTarget(task.Spec, registeredKind(ctx, q))

	if !reviewerProfile(task.Profile) || head == "" || pr == "" {
		return nil
	}

	return reviewRefused(ctx, q, now, task.RunID, task.ID, "", pr, head, reviewWaiting, shown)
}

// reviewRefusedWakeText is what a review escalation asks of the coordinator.
func reviewRefusedWakeText(e store.Event, p map[string]any) string {
	str := func(k string) string { v, _ := p[k].(string); return v }

	if reviewStart(str("state")) == reviewWaiting {
		return fmt.Sprintf("The review Task %s of pull request %s at head %s waits: %s. It runs once a reviewer of "+
			"another vendor can; tell the owner what stops it, and keep the Run open: hypomnema tasks show %s --json",
			e.TaskID.String, str("pull_request"), short(str("head")), str("reason"), e.TaskID.String)
	}

	return fmt.Sprintf("The control plane could not create the review of pull request %s at head %s, of task %s "+
		"(run %s): %s. Create it as the review reference says, or tell the owner what stops it, and keep the Run "+
		"open: hypomnema tasks show %s --json", str("pull_request"), short(str("head")), e.TaskID.String,
		e.RunID.String, str("reason"), e.TaskID.String)
}

// StartReviewOf acts on the review of a pull request a check suite or a workflow run of the GitHub App said ended
// on (issue #1801), from what read finds of it: for each succeeded Task the follower finds it on, as the minute's
// pass would on its next read. It says how many reviewer Tasks it created.
func (s *Service) StartReviewOf(ctx context.Context, r githost.Request,
	read func(context.Context) (githost.RequestState, error),
) (int, error) {
	readAt := s.clock.Now().UnixMilli()

	st, err := read(ctx)
	if err != nil {
		return 0, err
	}

	follow, err := s.PullRequestsToFollow(ctx, true)
	if err != nil {
		return 0, err
	}

	started := 0

	for _, f := range follow {
		if !f.Found || f.Hint == nil || f.Hint.Number != r.Number || !strings.EqualFold(f.Repo.Host, r.Repo.Host) ||
			!strings.EqualFold(f.Repo.Path, r.Repo.Path) {
			continue
		}

		f.Request, f.URL, f.Head, f.readAt = *f.Hint, requestURL(f.Kind, *f.Hint), strings.ToLower(st.Head), readAt

		outcome, err := s.startReview(ctx, f, st)
		if err != nil {
			return started, err
		}

		if outcome == reviewStarted {
			started++
		}
	}

	return started, nil
}

// FollowsPullRequest says whether a succeeded Task's followed pull request is r, so a delivery about it is worth a
// read of the host.
func (s *Service) FollowsPullRequest(ctx context.Context, r githost.Request) (bool, error) {
	follow, err := s.PullRequestsToFollow(ctx, true)
	if err != nil {
		return false, err
	}

	for _, f := range follow {
		if f.Found && f.Hint != nil && f.Hint.Number == r.Number && strings.EqualFold(f.Repo.Host, r.Repo.Host) &&
			strings.EqualFold(f.Repo.Path, r.Repo.Path) {
			return true, nil
		}
	}

	return false, nil
}
