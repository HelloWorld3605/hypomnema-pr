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
//   - the pull request is the one found on the branch of a succeeded `narrow` or `broad` Task of an open Run, still
//     open, at a full SHA head, and no Task of any Run that has not ended pushes to that branch;
//   - its CI is green at that head, as a wait for it judges (githost.ciOf; `gh pr checks --watch`), CodeRabbit's
//     check left aside;
//   - no verdict covers that head, and no reviewer Task of the Run already reviews it, however it ended: one
//     reviewer Task per head. Orca reports one CI result per head, deduplicated by each check's run id
//     (src/main/github/pr-watch/pr-check-occurrence.ts:72-117, evaluatePRCheckOccurrence); here a head is
//     reviewed once, so the key is the head, kept as the reviewer Task's own `Head:` line.
//
// A reviewer Task of the Run for an older head that has not ended is canceled: the newer head supersedes it, as a
// head's `review` status is of that commit only (reviewstatus.go). Its spec is the one the `review` reference has the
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

// startReview creates the reviewer Task of f's pull request at st's head when it is due (see above), in one
// transaction that reads again what the pass read before the host answered.
func (s *Service) startReview(ctx context.Context, f FollowedRequest, st githost.RequestState) (reviewStart, error) {
	if due := reviewDue(st, s.clock.Now()); due != reviewDueNow || f.URL == "" {
		return due, nil
	}

	head := strings.ToLower(st.Head)
	outcome := reviewNotDue

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		var err error

		outcome, err = s.startReviewIn(ctx, q, now, f, head)

		return err
	})
	if err != nil {
		return outcome, fmt.Errorf("starting the review of %s at %s: %w", f.URL, short(head), err)
	}

	return outcome, nil
}

func (s *Service) startReviewIn(ctx context.Context, q *store.Queries, now int64, f FollowedRequest, head string,
) (reviewStart, error) {
	current, err := stillFollowed(ctx, q, f)
	if err != nil || !current {
		return reviewNotDue, err
	}

	author, err := q.GetTask(ctx, f.TaskID)
	if err != nil {
		return reviewNotDue, notFound(err, "task", f.TaskID)
	}

	if author.Kind != "narrow" && author.Kind != "broad" {
		return reviewNotDue, nil
	}

	branch := pushBranchOf(author)
	if err := branchFree(ctx, q, branch, author.ID); errors.Is(err, ErrConflict) {
		// Work on the branch goes on: its head will move.
		return reviewNotDue, nil
	} else if err != nil {
		return reviewNotDue, err
	}

	tasks, err := q.ListTasksByRun(ctx, author.RunID)
	if err != nil {
		return reviewNotDue, fmt.Errorf("reading the tasks of run %s: %w", author.RunID, err)
	}

	kindOf := registeredKind(ctx, q)

	var stale []string

	for _, t := range tasks {
		switch {
		case !reviewerProfile(t.Profile):
			// A later Task that pushed to the same branch is the author of its head: its own pass starts the review.
			if t.Position > author.Position && t.Status == string(TaskSucceeded) && pushBranchOf(t) == branch {
				return reviewNotDue, nil
			}
		case !strings.EqualFold(specReviewTarget(t.Spec, kindOf), f.URL):
		case reviewHead(t.Spec) == "":
			// A review the coordinator created without its head: it covers the pull request until it ends.
			if !TaskStatus(t.Status).terminal() {
				return reviewCovered, nil
			}
		case sameCommit(reviewHead(t.Spec), head):
			return reviewCovered, nil
		case !TaskStatus(t.Status).terminal():
			stale = append(stale, t.ID)
		}
	}

	verdicts, err := q.ListReviewVerdicts(ctx, f.URL)
	if err != nil {
		return reviewNotDue, fmt.Errorf("reading the review verdicts of %s: %w", f.URL, err)
	}

	for _, v := range verdicts {
		if sameCommit(v.HeadSha, head) {
			return reviewCovered, nil
		}
	}

	for _, id := range stale {
		if err := s.cancelTask(ctx, q, now, id); err != nil {
			return reviewNotDue, fmt.Errorf("canceling review task %s of an older head: %w", id, err)
		}
	}

	nt, err := reviewTask(ctx, q, author, f.URL, head, verdicts)
	if err != nil {
		return reviewNotDue, err
	}

	_, err = s.insertTasks(ctx, q, now, author.RunID, []NewTask{nt})

	switch {
	case err == nil:
		return reviewStarted, nil
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
		// Refused before any write: the coordinator is told once for this head, never left to find out.
		return reviewNotStarted, reviewRefused(ctx, q, now, f, head, err)
	default:
		return reviewNotDue, err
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

// reviewUnderway refuses a new review of a head that a reviewer Task of the same Run, not ended yet, already
// reviews: one reviewer Task per head (issue #1801), whether the control plane or the coordinator made the first.
func reviewUnderway(ctx context.Context, q *store.Queries, runID string, nt NewTask) error {
	if !reviewerProfile(nt.Profile) {
		return nil
	}

	kindOf := registeredKind(ctx, q)
	pr, head := specReviewTarget(nt.Spec, kindOf), reviewHead(nt.Spec)

	if pr == "" || head == "" {
		return nil
	}

	tasks, err := q.ListTasksByRun(ctx, runID)
	if err != nil {
		return fmt.Errorf("reading the tasks of run %s: %w", runID, err)
	}

	for _, t := range tasks {
		if reviewerProfile(t.Profile) && !TaskStatus(t.Status).terminal() && reviewHead(t.Spec) != "" &&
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

// reviewRefused tells the coordinator, once for f's Task and head, that its reviewer Task could not be created.
func reviewRefused(ctx context.Context, q *store.Queries, now int64, f FollowedRequest, head string, cause error,
) error {
	told, err := q.ReviewEscalationOf(ctx, store.ReviewEscalationOfParams{TaskID: nullString(f.TaskID), Head: head})
	if err != nil {
		return fmt.Errorf("reading whether task %s's review was refused: %w", f.TaskID, err)
	}

	if told > 0 {
		return nil
	}

	return emit(ctx, q, now, event{
		kind: EventEscalation, run: f.RunID, task: f.TaskID, dispatch: f.DispatchID,
		payload: map[string]any{
			"kind": string(EscalationReview), "state": string(reviewNotStarted), "pull_request": f.URL,
			"head": head, "reason": cause.Error(),
		},
	})
}

// reviewRefusedWakeText is what a review escalation asks of the coordinator.
func reviewRefusedWakeText(e store.Event, p map[string]any) string {
	str := func(k string) string { v, _ := p[k].(string); return v }

	return fmt.Sprintf("The control plane could not create the review of pull request %s at head %s, of task %s "+
		"(run %s): %s. Create it as the review reference says, or tell the owner what stops it, and keep the Run "+
		"open: hypomnema tasks show %s --json", str("pull_request"), short(str("head")), e.TaskID.String,
		e.RunID.String, str("reason"), e.TaskID.String)
}

// StartReviewOf starts the review of a pull request a check suite or a workflow run of the GitHub App said ended
// on, from st, the state read of it then (issue #1801): of each succeeded Task the follower finds it on, as the
// minute's pass would on its next read. It says how many reviewer Tasks it created.
func (s *Service) StartReviewOf(ctx context.Context, r githost.Request,
	read func(context.Context) (githost.RequestState, error),
) (int, error) {
	st, err := read(ctx)
	if err != nil {
		return 0, err
	}

	if reviewDue(st, s.clock.Now()) != reviewDueNow {
		return 0, nil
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

		f.Request, f.URL, f.Head = *f.Hint, requestURL(f.Kind, *f.Hint), strings.ToLower(st.Head)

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
