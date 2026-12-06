package orchestration

import (
	"context"
	"database/sql"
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
//   - what was read is still the head: no read of another head of that pull request was made after this one, no
//     reviewer Task of another head was made after it, and no push of another head was reported after it (a stale
//     read changes nothing);
//   - its CI is green at that head, as a wait for it judges (githost.ciOf; `gh pr checks --watch`), CodeRabbit's
//     check and the review status left aside;
//   - no verdict covers that head, and no reviewer Task of an open Run reviews it: one reviewer Task per head,
//     across the open Runs (a Task may continue a branch from another Run). Orca reports one CI result per head,
//     deduplicated by each check's run id (src/main/github/pr-watch/pr-check-occurrence.ts:72-117,
//     evaluatePRCheckOccurrence); here a head is reviewed once, so the key is the head, kept as the reviewer Task's
//     own `Head:` line. A review the control plane canceled because a newer head existed does not count, and one the
//     owner or the coordinator canceled does: that head is never started again automatically;
//   - fewer than maxReviewRounds review rounds have completed, or the newest verdict was not incorrect, the Run is
//     not waiting on the owner for it, and the owner's Inbox holds no review limit item for the pull request (issues
//     #871, #1891): after three rounds ending incorrect only the owner's "one more round", carried out by the
//     coordinator, starts another.
//
// Whenever an open head is read, green or not, and the read is the newest, a reviewer Task of an open Run for an
// older head that has not ended and has recorded no verdict is canceled, and its id kept with the newer head in
// review_superseded: the newer head supersedes it, as a head's review status is of that commit only
// (reviewstatus.go). That happens whether or not the new head's review can start yet (its CI may still run, or a
// continuation may still push). One with a verdict was reopened by a follow-up (the review reference's step 6) and
// is left to it. Each read of a head is kept in review_heads with when it was made, so a read overtaken by a later
// one changes nothing: two reads that overlap (the GitHub App's delivery and the minute's pass) cannot recreate a
// superseded review or cancel a newer head's. Its spec is the one the `review` reference has the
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
	if err != nil {
		// No other check has ended yet (for example, the rollup only has CodeRabbit running): not green.
		return reviewNotDue
	}

	if now.Sub(ended) < codeRabbitWait {
		return reviewWaiting
	}

	// The bound passed: CodeRabbit does not hold the review.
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
	if err != nil || (len(plan.supersede) == 0 && !plan.create && !plan.observe && plan.outcome != reviewHeld) {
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
	observe   bool               // whether to record the head this read saw
	supersede []reviewSuperseded // the reviewer Tasks of older heads to cancel
	create    bool               // whether to create the reviewer Task of the head
}

// reviewSuperseded is a reviewer Task of an older head to cancel, and the head its spec names.
type reviewSuperseded struct {
	id   string
	head string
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

	if readOnlyProfile(plan.author.Profile) {
		return plan, nil
	}

	if plan.author.Kind != "narrow" && plan.author.Kind != "broad" {
		// A quick Task is reviewed only when it continued work another Task pushed to its branch: the status gate
		// then holds the head pending (reviewTaskOfGitHubHead), so a reviewer must come (PR #1979 review).
		if plan.author.Kind != "quick" {
			return plan, nil
		}

		reviewable, err := q.BranchHasReviewableWork(ctx, pushBranchOf(plan.author))
		if err != nil || !reviewable {
			return plan, err
		}
	}

	// A read of another head made after this one is the pull request's now: this read is stale, and neither starts
	// nor cancels a review. A read at or after the recorded one is the newest, and replaces it; a newer read of the
	// same head refreshes when it was observed so an older read of another head cannot overtake it (issue #1842).
	seen, err := q.ObservedHeadOfRequest(ctx, f.URL)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		plan.observe = f.readAt > 0
	case err != nil:
		return plan, fmt.Errorf("reading the last head observed of %s: %w", f.URL, err)
	case !strings.EqualFold(seen.Head, head) && f.readAt < seen.ObservedAt:
		return plan, nil
	default:
		plan.observe = f.readAt > 0 && (!strings.EqualFold(seen.Head, head) || f.readAt > seen.ObservedAt)
	}

	// A node reported pushing another head after the read: the read is stale too.
	if pushed, err := pushedSinceRead(ctx, q, plan.author, f.readAt, head); err != nil || pushed {
		return reviewPlanned{outcome: reviewNotDue}, err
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

	superseded, err := q.SupersededReviewTasks(ctx)
	if err != nil {
		return plan, fmt.Errorf("reading the superseded reviews: %w", err)
	}

	wasSuperseded := map[string]bool{}
	for _, id := range superseded {
		wasSuperseded[id] = true
	}

	for _, t := range reviewers {
		if !strings.EqualFold(specReviewTarget(t.Spec, kindOf), f.URL) {
			continue
		}

		at := reviewHead(t.Spec)
		canceled, ended := t.Status == string(TaskCanceled), TaskStatus(t.Status).terminal()

		// A review of this head canceled by the owner or the coordinator is their decision: the control plane never
		// starts it again. The control plane cancels one only because a newer head exists, and records it in
		// review_superseded, so its review is not this head's (issue #1801, review round 2).
		if canceled && at != "" && sameCommit(at, head) {
			covered = covered || !wasSuperseded[t.ID]
			continue
		}

		if canceled {
			continue
		}

		switch {
		case at != "" && sameCommit(at, head):
			covered = true
		case f.readAt > 0 && t.CreatedAt > f.readAt:
			// Made for another head after the read: the read is stale.
			return reviewPlanned{outcome: reviewNotDue}, nil
		case at == "":
			// A review the coordinator made without its head covers the pull request until it ends.
			covered = covered || !ended
		case !ended && !judged[t.ID] && !wasSuperseded[t.ID] && !t.CancelRequestedAt.Valid:
			// A review already stopping for an owner or coordinator cancel keeps that cancel source (issue #1842).
			plan.supersede = append(plan.supersede, reviewSuperseded{id: t.ID, head: at})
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
		// Another Task pushes to the branch, or pushed to it after the author: its own read starts the review.
		pushing, err := anotherTaskPushes(ctx, q, plan.author)
		if err != nil || pushing {
			return plan, err
		}

		held, err := reviewLimitReached(ctx, q, plan.author.RunID, f.URL, plan.verdicts, reviewers)
		if err != nil {
			return plan, err
		}

		if held {
			plan.outcome = reviewHeld

			return plan, nil
		}

		plan.create, plan.outcome = true, reviewStarted
	}

	return plan, nil
}

// pushedSinceRead says whether a node reported pushing author's branch to a commit other than head after readAt:
// what was read is not its head then, and neither starts nor cancels a review (issue #1801, review round 2).
func pushedSinceRead(ctx context.Context, q *store.Queries, author store.Task, readAt int64, head string,
) (bool, error) {
	if readAt == 0 {
		return false, nil
	}

	branch := pushBranchOf(author)

	pushed, err := q.PushedOtherHeadSince(ctx, store.PushedOtherHeadSinceParams{
		Branch: branch, Sha: head, Since: readAt,
	})
	if err != nil {
		return false, fmt.Errorf("reading the pushes of %s: %w", branch, err)
	}

	return pushed > 0, nil
}

// readOnlyProfile reports whether profile is a read-only role (reviewer, architect, explorer) that never pushes
// commits or opens a pull request: an architect or explorer given `continues` on a branch with a pull request is not
// its author and does not push to it (issue #1820).
func readOnlyProfile(profile string) bool {
	return reviewerProfile(profile) ||
		profile == "architect" || strings.HasPrefix(profile, "architect-") ||
		profile == "explorer" || strings.HasPrefix(profile, "explorer-")
}

// anotherTaskPushes says whether another Task of an open Run pushes to author's branch: it has not ended, or it
// succeeded after author did (its own read then starts the review of the head it pushed).
func anotherTaskPushes(ctx context.Context, q *store.Queries, author store.Task) (bool, error) {
	branch := pushBranchOf(author)

	pushers, err := q.TasksPushingToOfOpenRuns(ctx, branch)
	if err != nil {
		return false, fmt.Errorf("reading the tasks that push to %s: %w", branch, err)
	}

	for _, t := range pushers {
		switch {
		case t.ID == author.ID || readOnlyProfile(t.Profile):
		case !TaskStatus(t.Status).terminal():
			return true, nil
		case t.Status == string(TaskSucceeded) && t.FinishedAt.Int64 > author.FinishedAt.Int64:
			return true, nil
		}
	}

	return false, nil
}

// reviewLimitReached says whether the automatic review or fix round of a pull request is held for the owner (issues
// #871, #1891): the owner's Inbox holds an open review limit item for it, the Run is waiting for the owner on it, or
// at least maxReviewRounds review rounds have completed on it and the newest verdict is incorrect. Completed rounds
// combine recorded verdicts (review_verdicts, across any Run) with succeeded reviewer Tasks of open Runs whose summary
// had no Head: or predate review_verdicts, matching reviewAfterTask's count.
func reviewLimitReached(ctx context.Context, q *store.Queries, runID, pr string, verdicts []store.ReviewVerdict,
	reviewers []store.Task,
) (bool, error) {
	items, err := q.OpenReviewStallTodosOfRequest(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("reading the review limit items of %s: %w", pr, err)
	}

	if len(items) > 0 {
		return true, nil
	}

	stall, err := activeReviewStall(ctx, q, runID)
	if err != nil {
		return false, err
	}

	if stall != nil && stall.WaitingForOwner && strings.EqualFold(stall.PullRequest, pr) {
		return true, nil
	}

	type reviewRound struct {
		verdict string
		at      int64
	}

	rounds := make(map[string]reviewRound, len(verdicts))

	// ListReviewVerdicts is newest first (created_at DESC, task_id DESC), so the first non-blocked entry for a Task
	// is its newest verdict.
	for _, v := range verdicts {
		if v.Verdict == "blocked" {
			continue
		}

		if _, seen := rounds[v.TaskID]; !seen {
			rounds[v.TaskID] = reviewRound{verdict: v.Verdict, at: v.CreatedAt}
		}
	}

	for _, t := range reviewers {
		if t.Status != string(TaskSucceeded) {
			continue
		}

		if _, seen := rounds[t.ID]; seen {
			continue
		}

		rep, err := reviewReport(ctx, q, t, t.Result.String)
		if err != nil {
			return false, err
		}

		if !strings.EqualFold(rep.PullRequest, pr) {
			continue
		}

		verdict := rep.Verdict
		if verdict == "unknown" {
			if word := reviewWord(t.Result.String, "Verdict"); word == "correct" || word == "incorrect" {
				verdict = word
			}
		}

		if verdict == "unknown" {
			continue
		}

		at := t.FinishedAt.Int64
		if !t.FinishedAt.Valid {
			at = t.UpdatedAt
		}

		rounds[t.ID] = reviewRound{verdict: verdict, at: at}
	}

	if len(rounds) < maxReviewRounds {
		return false, nil
	}

	var (
		newestID string
		newest   reviewRound
	)

	for id, r := range rounds {
		if newestID == "" || r.at > newest.at || (r.at == newest.at && id > newestID) {
			newestID, newest = id, r
		}
	}

	return newest.verdict == "incorrect", nil
}

// applyReviewPlan records the head the read saw, cancels the reviews plan supersedes and creates the one it plans; a
// creation refused is told to the coordinator once for that head.
func (s *Service) applyReviewPlan(ctx context.Context, q *store.Queries, now int64, f FollowedRequest, head string,
	plan *reviewPlanned,
) error {
	if plan.observe {
		if err := q.ObserveReviewHead(ctx, store.ObserveReviewHeadParams{
			PullRequest: f.URL, Head: head, ObservedAt: f.readAt,
		}); err != nil {
			return fmt.Errorf("recording the head of %s read at %d: %w", f.URL, f.readAt, err)
		}
	}

	for _, r := range plan.supersede {
		if err := s.cancelTask(ctx, q, now, r.id); err != nil {
			return fmt.Errorf("superseding review task %s of an older head: %w", r.id, err)
		}

		err := q.RecordSupersededReview(ctx, store.RecordSupersededReviewParams{
			TaskID: r.id, SupersededBy: head, At: now,
		})
		if err != nil {
			return fmt.Errorf("recording the superseded review of %s at %s: %w", f.URL, short(r.head), err)
		}
	}

	if plan.outcome == reviewHeld {
		return reviewRefused(ctx, q, now, f.RunID, f.TaskID, f.DispatchID, f.URL, head, reviewHeld,
			"review round limit reached")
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
	origin := originOf(ctx, q, author)

	var b strings.Builder

	fmt.Fprintf(&b, "Review pull request: %s\nHead: %s\n\n", pr, head)
	b.WriteString("The control plane started this review: the pull request's checks are green at this head.\n\n")
	fmt.Fprintf(&b, "## The spec the change was made from (Task %s)\n\n%s\n", origin.ID, strings.TrimSpace(origin.Spec))

	kind := author.Kind
	if kind == "quick" {
		kind = origin.Kind // a quick author continued the work this review judges
		if kind == "quick" {
			kind = "narrow"
		}
	}

	nt := NewTask{Ref: "review", Profile: "reviewer", Kind: kind, ReviewOf: author.ID}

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

	switch reviewStart(str("state")) {
	case reviewHeld:
		return fmt.Sprintf("Pull request %s at head %s reached the review round limit. Keep the Run open and "+
			"wait for the owner's decision: hypomnema tasks show %s --json",
			str("pull_request"), short(str("head")), e.TaskID.String)
	case reviewWaiting:
		return fmt.Sprintf("The review Task %s of pull request %s at head %s waits: %s. It runs once a reviewer of "+
			"another vendor can; tell the owner what stops it, and keep the Run open: hypomnema tasks show %s --json",
			e.TaskID.String, str("pull_request"), short(str("head")), str("reason"), e.TaskID.String)
	default:
		return fmt.Sprintf("The control plane could not create the review of pull request %s at head %s, of task %s "+
			"(run %s): %s. Create it as the review reference says, or tell the owner what stops it, and keep the Run "+
			"open: hypomnema tasks show %s --json", str("pull_request"), short(str("head")), e.TaskID.String,
			e.RunID.String, str("reason"), e.TaskID.String)
	}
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
