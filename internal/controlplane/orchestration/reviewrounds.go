package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The control plane takes the step after a review by itself (issue #2091). The coordinator used to send the fix
// round of an incorrect verdict and ask the author to turn auto-merge on after a correct one, and both waited for it
// for hours (MemoryOS #996, 101 h; hypomnema #2006, 12 h). As oh-my-opencode repeats a review round after any
// rejection, run by the system (docs/guide/agent-model-matching.md:124, docs/guide/overview.md:87), and Claude Code's
// /steward carries a pull request through CI, conflicts and review comments until it merges, the follower's minute
// pass (pullrequests.go) does it now, on what it read of the pull request (owner rule 2026-12-03: a step the
// coordinator missed twice moves into the control plane, on events, as #1801-#1803 did):
//
//   - the step follows the newest verdict, not blocked, of the head read; a later verdict of an older head (a
//     review run again, step 6) does not hide it, and a later push has its own review (reviewstart.go);
//   - incorrect, below the review round limit: a Task continuing the author's (`continues`: its branch and pull
//     request, with its profile, kind, runtime, model and effort), whose spec is the verdict's findings word for word,
//     the head they are of and the standing rules. At the limit nothing is made: the owner's Inbox item (#871) stands;
//   - correct, the head green as the review start judges it (reviewDue), auto-merge off, no conflict, not a draft:
//     a follow-up to the author's Task asking it to turn auto-merge on, as the review reference's step 5 asked the
//     coordinator to. A conflict or a red check after that is the armed auto-merge follow-ups' (pullrequests.go).
//
// The coordinator is woken by an escalation of kind review_round, to know, not to act. Each step is taken once per
// head, kept in review_rounds, so a second read or a restart never repeats it, nor makes again a fix round the owner
// canceled. Nothing is done while the Run is not open, the author's Task has not succeeded, another Task of an open
// Run pushes to the branch (not ended, or succeeded after the author: its own read acts), or a review of the pull
// request has not ended; a pull request no Task of an open Run made is never followed. A read overtaken by a newer
// read or push of another head changes nothing (the stale read rule of reviewstart.go). Keeping the step per head is
// inference: a coordinator acting at the same time must not double it.

// The steps the control plane takes after a verdict (review_rounds.action).
const (
	reviewRoundFix       = "fix_round"
	reviewRoundAutoMerge = "auto_merge"
)

// reviewRoundPlanned is the step to take after the verdict of a read head, if any.
type reviewRoundPlanned struct {
	action  string
	author  store.Task
	verdict store.ReviewVerdict
}

// takeReviewRound takes the step after the verdict of what was read of f's pull request, when one is due. It
// decides on what the store holds, then again in the transaction that writes it.
func (s *Service) takeReviewRound(ctx context.Context, f FollowedRequest, st githost.RequestState) error {
	head := strings.ToLower(st.Head)
	if f.URL == "" || st.Status != githost.RequestOpen || !fullSHA.MatchString(head) {
		return nil
	}

	plan, err := s.reviewRoundPlan(ctx, s.read(), f, head, st)
	if err != nil || plan.action == "" {
		return err
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if plan, err = s.reviewRoundPlan(ctx, q, f, head, st); err != nil || plan.action == "" {
			return err
		}

		return s.applyReviewRound(ctx, q, now, f, head, plan)
	})
	if err != nil {
		return fmt.Errorf("acting on the review of %s at %s: %w", f.URL, short(head), err)
	}

	return nil
}

func (s *Service) reviewRoundPlan(ctx context.Context, q *store.Queries, f FollowedRequest, head string,
	st githost.RequestState,
) (reviewRoundPlanned, error) {
	var plan reviewRoundPlanned

	current, err := stillFollowed(ctx, q, f)
	if err != nil || !current {
		return plan, err
	}

	author, err := q.GetTask(ctx, f.TaskID)
	if err != nil {
		return plan, notFound(err, "task", f.TaskID)
	}

	if readOnlyProfile(author.Profile) {
		return plan, nil
	}

	if stale, err := staleRead(ctx, q, f, author, head); err != nil || stale {
		return plan, err
	}

	verdicts, err := q.ListReviewVerdicts(ctx, f.URL)
	if err != nil {
		return plan, fmt.Errorf("reading the review verdicts of %s: %w", f.URL, err)
	}

	// The verdict of the head read: a later verdict of an older head, such as a review of it run again (the review
	// reference's step 6), does not take the step of this one away.
	last := verdictOfHead(verdicts, head)
	if last == nil {
		return plan, nil
	}

	var action string

	switch {
	case last.Verdict == "incorrect":
		action = reviewRoundFix
	case last.Verdict == "correct" && !st.AutoMerge && !st.Conflict && !st.Draft &&
		reviewDue(st, s.clock.Now()) == reviewDueNow:
		action = reviewRoundAutoMerge
	default:
		return plan, nil
	}

	taken, err := q.ReviewRoundTaken(ctx, store.ReviewRoundTakenParams{PullRequest: f.URL, Head: head, Action: action})
	if err != nil || taken > 0 {
		return plan, err
	}

	if pushing, err := anotherTaskPushes(ctx, q, author); err != nil || pushing {
		return plan, err
	}

	if reviewing, err := reviewOfRequestUnderway(ctx, q, f.URL); err != nil || reviewing {
		return plan, err
	}

	if action == reviewRoundFix {
		if held, err := reviewLimitReached(ctx, q, f.URL, verdicts); err != nil || held {
			return plan, err
		}
	}

	return reviewRoundPlanned{action: action, author: author, verdict: *last}, nil
}

// verdictOfHead is the newest verdict of verdicts, newest first, that is not blocked and covers head, or nil.
func verdictOfHead(verdicts []store.ReviewVerdict, head string) *store.ReviewVerdict {
	for i := range verdicts {
		if verdicts[i].Verdict != "blocked" && sameCommit(verdicts[i].HeadSha, head) {
			return &verdicts[i]
		}
	}

	return nil
}

// staleRead says whether a newer read of the host, or a push a node reported after the read, saw another head of
// f's pull request: what was read is not its head then (reviewstart.go's rule).
func staleRead(ctx context.Context, q *store.Queries, f FollowedRequest, author store.Task, head string,
) (bool, error) {
	seen, err := q.ObservedHeadOfRequest(ctx, f.URL)

	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, fmt.Errorf("reading the last head observed of %s: %w", f.URL, err)
	case !strings.EqualFold(seen.Head, head) && f.readAt < seen.ObservedAt:
		return true, nil
	}

	return pushedSinceRead(ctx, q, author, f.readAt, head)
}

// reviewOfRequestUnderway says whether a reviewer Task of an open Run reviews pr and has not ended, such as a review
// Task sent a follow-up to review the same head again (the review reference's step 6): its verdict is to come.
func reviewOfRequestUnderway(ctx context.Context, q *store.Queries, pr string) (bool, error) {
	reviewers, err := q.ReviewerTasksOfOpenRuns(ctx)
	if err != nil {
		return false, fmt.Errorf("reading the reviewer tasks of the open runs: %w", err)
	}

	kindOf := registeredKind(ctx, q)

	for _, t := range reviewers {
		if !TaskStatus(t.Status).terminal() && strings.EqualFold(specReviewTarget(t.Spec, kindOf), pr) {
			return true, nil
		}
	}

	return false, nil
}

// applyReviewRound records the step, takes it and wakes the coordinator with what was done. A fix round or a
// follow-up refused before any write is told to the coordinator, which then acts as the review reference says.
func (s *Service) applyReviewRound(ctx context.Context, q *store.Queries, now int64, f FollowedRequest, head string,
	plan reviewRoundPlanned,
) error {
	if err := q.RecordReviewRound(ctx, store.RecordReviewRoundParams{
		PullRequest: f.URL, Head: head, Action: plan.action, TaskID: plan.author.ID, At: now,
	}); err != nil {
		return fmt.Errorf("recording the %s of %s at %s: %w", plan.action, f.URL, short(head), err)
	}

	review, err := q.GetTask(ctx, plan.verdict.TaskID)
	if err != nil {
		return notFound(err, "task", plan.verdict.TaskID)
	}

	payload := map[string]any{
		"kind": string(EscalationReviewRound), "state": plan.action, "pull_request": f.URL, "head": head,
		"review_task": review.ID,
	}

	switch plan.action {
	case reviewRoundFix:
		nt := fixRoundTask(ctx, q, plan.author, review, f.URL, head)

		ids, err := s.insertTasks(ctx, q, now, plan.author.RunID, []NewTask{nt})

		switch {
		case err == nil:
			payload["fix_task"] = ids[0]
		case errors.Is(err, ErrInvalid), errors.Is(err, ErrConflict), errors.Is(err, ErrNotFound):
			// Refused before any write: the coordinator sends the findings itself.
			payload["refused"] = err.Error()
		default:
			return err
		}
	case reviewRoundAutoMerge:
		fid := s.newID("fup")

		switch err := s.followUpIn(ctx, q, now, plan.author.ID, AddressCoordinator, fid,
			autoMergeNote(review.ID, f.URL, head)); {
		case err == nil:
			payload["follow_up"] = fid
		case errors.Is(err, ErrConflict):
			// Refused (the worker's conversation closed): the coordinator decides. A refusal writes nothing.
			payload["follow_up_refused"] = err.Error()
		default:
			return err
		}
	}

	return emit(ctx, q, now, event{
		kind: EventEscalation, run: plan.author.RunID, task: plan.author.ID, dispatch: f.DispatchID, payload: payload,
	})
}

// originOf is the first Task of the chain author continues, whose spec the change was made from; author itself when
// it continues none, or when the Task it continues is no longer kept.
func originOf(ctx context.Context, q *store.Queries, author store.Task) store.Task {
	origin := author
	for seen := map[string]bool{origin.ID: true}; origin.Continues.Valid && !seen[origin.Continues.String]; {
		prev, err := q.GetTask(ctx, origin.Continues.String)
		if err != nil {
			break
		}

		seen[prev.ID], origin = true, prev
	}

	return origin
}

// fixRoundTask is the Task that fixes review's findings on author's pull request pr at head: it continues author, with
// its profile, kind and routing, as the review reference's step 6 has the coordinator create one when a follow-up is
// refused.
func fixRoundTask(ctx context.Context, q *store.Queries, author, review store.Task, pr, head string) NewTask {
	origin := originOf(ctx, q, author)

	var b strings.Builder

	fmt.Fprintf(&b, "Fix the findings of review Task %s on your pull request.\n\nPull request: %s\nHead: %s\n\n",
		review.ID, pr, head)
	fmt.Fprintf(&b, "The control plane started this fix round: review Task %s found the pull request incorrect at this "+
		"head. You continue Task %s's branch, so your commits go to that pull request.\n\n", review.ID, author.ID)
	b.WriteString("## Rules\n\n" +
		"- Fix every P1 finding.\n" +
		"- For a bug, commit a test that fails without the fix first, then the fix.\n" +
		"- If the pull request conflicts with its base, merge the base into the branch and resolve the conflict " +
		"keeping the intent of both sides.\n" +
		"- Regenerate generated files from their source; never edit them by hand.\n" +
		"- An `evidence missing` finding is fixed by running what is missing and putting what it showed into the pull " +
		"request's Verification section.\n" +
		"- Push to the same branch with `publish_branch`; do not open another pull request.\n" +
		"- Do not merge, and do not turn on auto-merge: the control plane starts the review of the new head once its " +
		"checks are green.\n\n")
	fmt.Fprintf(&b, "## Findings (review Task %s)\n\n%s\n", review.ID, strings.TrimSpace(review.Result.String))
	fmt.Fprintf(&b, "\n## The spec the change was made from (Task %s)\n\n%s\n", origin.ID, strings.TrimSpace(origin.Spec))

	return NewTask{
		Ref: "fix-round", Profile: author.Profile, Kind: author.Kind, Runtime: author.Runtime.String,
		Model: author.Model.String, Effort: author.Effort.String, Continues: author.ID, Spec: b.String(),
	}
}

// autoMergeNote is the follow-up that asks the author to turn auto-merge on once its review passed, as the review
// reference's step 5 has the coordinator ask it: only "if the spec permits it" (review round 1 of PR #2098).
func autoMergeNote(reviewID, pr, head string) string {
	return fmt.Sprintf("Review passed. Review Task %s found your pull request %s correct at head %s, and its checks "+
		"are green. Turn on auto-merge, pinned to that head, as your merge steps say, only if your spec permits it: a "+
		"spec whose only bar was that a review comes before the merge permits it now. If your spec says not to turn on "+
		"auto-merge, that the owner merges, or to ask before merging, leave auto-merge off and call `finish` saying so. "+
		"Otherwise call `finish` saying \"auto-merge on at <sha>\", or what the repository lacks for it.",
		reviewID, pr, short(head))
}

// reviewRoundWakeText is what a review_round escalation tells the coordinator.
func reviewRoundWakeText(e store.Event, p map[string]any) string {
	str := func(k string) string { v, _ := p[k].(string); return v }

	at := fmt.Sprintf("pull request %s at head %s", str("pull_request"), short(str("head")))

	if str("state") == reviewRoundFix {
		if refused := str("refused"); refused != "" {
			return fmt.Sprintf("Review Task %s found %s incorrect, and the control plane could not create its fix "+
				"round (%s). Send the findings as the review reference's step 6 says, and keep the Run open: "+
				"hypomnema tasks show %s --json", str("review_task"), at, refused, str("review_task"))
		}

		return fmt.Sprintf("Review Task %s found %s incorrect: the control plane created fix Task %s, continuing task "+
			"%s, with its findings. Nothing to do: its end and the review of its new head wake you. Keep the Run open: "+
			"hypomnema tasks show %s --json", str("review_task"), at, str("fix_task"), e.TaskID.String, str("fix_task"))
	}

	if refused := str("follow_up_refused"); refused != "" {
		return fmt.Sprintf("Review Task %s found %s correct with its checks green, and auto-merge is off. A follow-up "+
			"asking task %s to turn it on was refused (%s): create a Task with \"continues\": %q that turns auto-merge "+
			"on, as the review reference's step 5 says: hypomnema tasks show %s --json", str("review_task"), at,
			e.TaskID.String, refused, e.TaskID.String, e.TaskID.String)
	}

	return fmt.Sprintf("Review Task %s found %s correct with its checks green, and auto-merge is off: the control "+
		"plane sent its worker follow-up %s, asking task %s to turn auto-merge on. Nothing to do: its end wakes you. "+
		"Keep the Run open: hypomnema tasks show %s --json", str("review_task"), at, str("follow_up"), e.TaskID.String,
		e.TaskID.String)
}
