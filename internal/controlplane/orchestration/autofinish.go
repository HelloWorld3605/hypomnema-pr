package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// A Run finishes by itself (issue #1802, from #904). The coordinator's guide used to ask it to call `runs finish`
// and it often did not, so Runs whose Tasks had ended and whose pull requests merged weeks ago stayed open. As
// Linear moves an issue to Done when its pull request merges (linear.app/docs/github), the control plane finishes
// a Run once everything it waits for has ended: every Task, every pull request found for its Tasks
// (pull_request_lookups), no question to the owner, no review stall, and no CI on a base branch it still waits
// for (issue #1780). Orca, read at 175cc6785d1: its cleanup of finished bot worktrees waits a grace period after
// the last activity before it removes anything (WORKSPACE_CLEANUP_RULE_GRACE_MS = 1 h,
// src/shared/workspace-cleanup/workspace-cleanup-evaluation.ts:9, used by 5b5535aa565) and rechecks before each
// removal; a worker's release instead reads a keep-open revision at admission and releases nothing if it changed
// (1b417757292, f08c2da1aef: worker-terminal-release-attempt.ts, worker-release-proven-exit.ts); and a coordinator
// bind re-drives pending reports in chunks (6c6a59a5a43). The sweep at startup is that re-drive; the quiet time
// below is Orca's grace period. src/main/bots/bot-items-cleanup-holds-read.ts holds only read queries for cleanup
// holds (open items, PRs, dispatches): a hold keeps its worktree, as an open PR keeps a Run here.
// The finish is the one of `runs finish`, so its event and report are the same.
//
// The race with a coordinator: a Task's end or a pull request's merge wakes the coordinator, which may then add a
// follow-up or a review Task, and a Run finished in between would refuse it. The Run is finished only after
// autoFinishAfter without an event of its own: the wake, the coordinator's new Task and its answer are all events
// of the Run, so a coordinator that acts keeps it open, and one that does not lets it finish. That is why the
// conditions are read by the minute's pass and at startup rather than at the moment a Task or a pull request
// ends, when the coordinator has only just been woken.

// autoFinishAfter is how long a Run that meets the conditions has been quiet when it is finished.
const autoFinishAfter = 5 * time.Minute

// mergedCIHold is how long a merge whose CI on the base has not told holds a Run.
const mergedCIHold = time.Hour

// FinishSettledRuns finishes every open Run that meets the conditions and has been quiet for autoFinishAfter, and
// says which. A Run that does not qualify is left as it is.
func (s *Service) FinishSettledRuns(ctx context.Context) ([]string, error) {
	ids, err := s.read().ListOpenRunIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the open runs: %w", err)
	}

	waits, err := s.OpenMergedCIWaits(ctx)
	if err != nil {
		return nil, err
	}

	waiting := map[string]bool{}
	for _, w := range waits {
		waiting[w.RunID] = true
	}

	var (
		done []string
		errs []error
	)

	for _, id := range ids {
		if waiting[id] {
			continue
		}

		finished, err := s.finishIfSettled(ctx, id)
		if err != nil {
			errs = append(errs, err)

			continue
		}

		if finished {
			done = append(done, id)
		}
	}

	return done, errors.Join(errs...)
}

// finishIfSettled reads the conditions again inside the transaction that finishes the Run, so a Task created
// between the read and the finish keeps it open.
func (s *Service) finishIfSettled(ctx context.Context, id string) (bool, error) {
	finished := false

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		ok, err := runSettled(ctx, q, now, id)
		if err != nil || !ok {
			return err
		}

		finished = true

		return s.transitionRun(ctx, q, now, id, RunOpen, RunFinished)
	})
	if err != nil {
		return false, fmt.Errorf("finishing run %s by itself: %w", id, err)
	}

	return finished, nil
}

func runSettled(ctx context.Context, q *store.Queries, now int64, id string) (bool, error) {
	run, err := q.GetRun(ctx, id)
	if err != nil {
		return false, notFound(err, "run", id)
	}

	if RunStatus(run.Status) != RunOpen {
		return false, nil
	}

	last, err := q.LastEventAtOfRun(ctx, nullString(id))
	if err != nil {
		return false, fmt.Errorf("reading the last event of run %s: %w", id, err)
	}

	if now-last < autoFinishAfter.Milliseconds() {
		return false, nil
	}

	tasks, err := q.ListTasksByRun(ctx, id)
	if err != nil {
		return false, fmt.Errorf("listing the tasks of run %s: %w", id, err)
	}

	if len(tasks) == 0 {
		return false, nil
	}

	for _, t := range tasks {
		if !TaskStatus(t.Status).terminal() {
			return false, nil
		}
	}

	questions, err := q.CountOpenOwnerQuestionsOfRun(ctx, id)
	if err != nil || questions > 0 {
		return false, err
	}

	stall, err := activeReviewStall(ctx, q, id)
	if err != nil || stall != nil {
		return false, err
	}

	for _, t := range tasks {
		ended, err := requestEnded(ctx, q, now, run, t)
		if err != nil || !ended {
			return false, err
		}
	}

	return true, nil
}

// requestEnded reports whether the pull request found on a Task's branch, by its last Dispatch, is merged or
// closed, or there is none to wait for: the Task did not succeed, is a review, has no repository, or its branch
// had none within the lookup window.
func requestEnded(ctx context.Context, q *store.Queries, now int64, run store.Run, t store.Task) (bool, error) {
	if TaskStatus(t.Status) != TaskSucceeded || reviewerProfile(t.Profile) || run.Repo.String == "" ||
		run.RepoHost.String == "" {
		return true, nil
	}

	d, err := q.LastDispatchOfTask(ctx, t.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the last dispatch of task %s: %w", t.ID, err)
	}

	lookup, err := q.PullRequestLookupOf(ctx, d.ID)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Not looked up yet: the pass has not read it. Past the window it never will be.
		return now-t.UpdatedAt > lookUpWindow.Milliseconds(), nil
	case err != nil:
		return false, fmt.Errorf("reading the pull request found for task %s: %w", t.ID, err)
	case lookup.Url == "":
		return now-lookup.Since > lookUpWindow.Milliseconds(), nil
	}

	states, err := q.PullRequestStatesOf(ctx, store.PullRequestStatesOfParams{
		TaskID: nullString(t.ID), DispatchID: nullString(d.ID),
	})
	if err != nil {
		return false, fmt.Errorf("reading what task %s's pull request did: %w", t.ID, err)
	}

	for _, st := range states {
		if PullRequestOutcome(st) == PullRequestMerged || PullRequestOutcome(st) == PullRequestClosed {
			return true, nil
		}
	}

	return false, nil
}
