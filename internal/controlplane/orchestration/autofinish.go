package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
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
// below is Orca's grace period, and the hold on a merge's CI on the base is bounded by the same hour. src/main/bots/bot-items-cleanup-holds-read.ts holds only read queries for cleanup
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
// says which. A Run that does not qualify is left as it is. Pending wake-ups are written first so a startup sweep
// cannot finish a Run whose events have not woken its coordinator yet (issue #1843). Every condition is read again
// inside the transaction that finishes the Run, so a Task, a wake-up or a merge committed meanwhile keeps it open.
func (s *Service) FinishSettledRuns(ctx context.Context) ([]string, error) {
	if _, err := s.WakeChats(ctx); err != nil {
		return nil, fmt.Errorf("waking chats before finishing runs: %w", err)
	}

	ids, err := s.read().ListOpenRunIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the open runs: %w", err)
	}

	var (
		done []string
		errs []error
	)

	for _, id := range ids {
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

func (s *Service) finishIfSettled(ctx context.Context, id string) (bool, error) {
	finished := false

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		ok, err := s.runSettled(ctx, q, now, id)
		if err != nil || !ok {
			return err
		}

		finished = true

		// The pull requests it could not read no longer hold it; its finish names them (issue #2101).
		unreadable, err := unreadableRequests(ctx, q, id)
		if err != nil {
			return err
		}

		var payload map[string]any
		if len(unreadable) > 0 {
			payload = map[string]any{"unreadable_pull_requests": unreadable}
		}

		return s.transitionRunWith(ctx, q, now, id, RunOpen, RunFinished, payload)
	})
	if err != nil {
		return false, fmt.Errorf("finishing run %s by itself: %w", id, err)
	}

	return finished, nil
}

func (s *Service) runSettled(ctx context.Context, q *store.Queries, now int64, id string) (bool, error) {
	run, err := q.GetRun(ctx, id)
	if err != nil {
		return false, notFound(err, "run", id)
	}

	if RunStatus(run.Status) != RunOpen {
		return false, nil
	}

	quiet, err := runQuiet(ctx, q, now, id)
	if err != nil || !quiet {
		return false, err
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

	holds, err := reviewHoldsRun(ctx, q, id)
	if err != nil || holds {
		return false, err
	}

	waits, err := q.CountFreshMergedCIWaitsOfRun(ctx, store.CountFreshMergedCIWaitsOfRunParams{
		RunID: nullString(id), Since: now - mergedCIHold.Milliseconds(),
	})
	if err != nil {
		return false, fmt.Errorf("reading the merges run %s waits on: %w", id, err)
	}

	if waits > 0 {
		return false, nil
	}

	return requestsEnded(ctx, q, now, run, tasks)
}

// reviewHoldsRun reports whether the review on the Run's last Task event is a stall that keeps the Run open (issue
// #2101): one waiting for the owner, or an incorrect verdict while its pull request has not merged or closed. A
// completed review is put on that event whatever its verdict (completeTask), and a correct or unknown one, or an
// incorrect one whose pull request merged or closed anyway, asks nothing more of the Run; the board still shows it
// (activeReviewStall).
func reviewHoldsRun(ctx context.Context, q *store.Queries, id string) (bool, error) {
	stall, err := activeReviewStall(ctx, q, id)
	if err != nil || stall == nil {
		return false, err
	}

	switch {
	case stall.WaitingForOwner:
		return true, nil
	case stall.Verdict != "incorrect":
		return false, nil
	case stall.PullRequest == "":
		return true, nil
	}

	state, err := q.PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
		RunID: nullString(id), Url: stall.PullRequest,
	})
	if err != nil {
		return false, fmt.Errorf("reading what run %s's reviewed pull request did: %w", id, err)
	}

	return state != string(PullRequestMerged) && state != string(PullRequestClosed), nil
}

// runQuiet reports whether the Run has had no event, and no wake-up written or given to its coordinator, for
// autoFinishAfter, and no wake-up is still waiting for its coordinator (busy, or queued).
func runQuiet(ctx context.Context, q *store.Queries, now int64, id string) (bool, error) {
	last, err := q.LastEventAtOfRun(ctx, nullString(id))
	if err != nil {
		return false, fmt.Errorf("reading the last event of run %s: %w", id, err)
	}

	wake, err := q.LastWakeActivityOfRun(ctx, id)
	if err != nil {
		return false, fmt.Errorf("reading the last wake-up of run %s: %w", id, err)
	}

	if now-max(last, wake) < autoFinishAfter.Milliseconds() {
		return false, nil
	}

	pending, err := q.CountUndeliveredWakesOfRun(ctx, id)
	if err != nil {
		return false, fmt.Errorf("counting the wake-ups of run %s not given yet: %w", id, err)
	}

	return pending == 0, nil
}

// requestsEnded reports whether every pull request of the Run is merged or closed, or could not be read for
// lookupUnreadableAfter tries (issue #2101), and none may still turn up: the
// ones found for any Dispatch of its Tasks (pull_request_lookups) or named by the evidence of one, whichever way
// its Task ended, so a Task canceled after a follow-up keeps its pull request in sight; and the branch of a
// succeeded Task not looked up yet (the control plane was down, or the pass has not come).
func requestsEnded(ctx context.Context, q *store.Queries, now int64, run store.Run, tasks []store.Task) (bool, error) {
	if run.Repo.String == "" || run.RepoHost.String == "" {
		return true, nil
	}

	urls, err := runRequestURLs(ctx, q, run)
	if err != nil {
		return false, err
	}

	unreadable, err := unreadableRequests(ctx, q, run.ID)
	if err != nil {
		return false, err
	}

	skip := map[string]bool{}
	for _, u := range unreadable {
		skip[strings.ToLower(u)] = true
	}

	for _, url := range urls {
		if skip[strings.ToLower(url)] {
			continue
		}

		state, err := q.PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
			RunID: nullString(run.ID), Url: url,
		})
		if err != nil {
			return false, fmt.Errorf("reading what run %s's pull request %s did: %w", run.ID, url, err)
		}

		if state != string(PullRequestMerged) && state != string(PullRequestClosed) {
			return false, nil
		}
	}

	for _, t := range tasks {
		if TaskStatus(t.Status) != TaskSucceeded || reviewerProfile(t.Profile) {
			continue
		}

		looked, err := lookupPending(ctx, q, now, run, t)
		if err != nil || looked {
			return false, err
		}
	}

	return true, nil
}

// runRequestURLs lists the pull requests of a Run: found by branch, and named by the evidence of a report.
func runRequestURLs(ctx context.Context, q *store.Queries, run store.Run) ([]string, error) {
	found, err := q.PullRequestURLsOfRun(ctx, run.ID)
	if err != nil {
		return nil, fmt.Errorf("listing the pull requests found for run %s: %w", run.ID, err)
	}

	seen := map[string]bool{}
	urls := make([]string, 0, len(found))

	for _, u := range found {
		seen[strings.ToLower(u)] = true
		urls = append(urls, u)
	}

	results, err := q.ListDispatchResultsOfRun(ctx, run.ID)
	if err != nil {
		return nil, fmt.Errorf("listing the reports of run %s: %w", run.ID, err)
	}

	kindOf := registeredKind(ctx, q)
	repo := githost.Repo{Host: run.RepoHost.String, Path: run.Repo.String}

	for _, r := range results {
		result, ok := dispatchResult(store.Dispatch{Result: r.Result})
		if !ok {
			continue
		}

		hint := evidenceHint(result, repo, kindOf)
		if hint == nil {
			continue
		}

		host, err := gitHostOf(ctx, q, run.RepoHost.String)
		if err != nil {
			continue
		}

		u := requestURL(host.Kind, *hint)
		if u != "" && !seen[strings.ToLower(u)] {
			seen[strings.ToLower(u)] = true
			urls = append(urls, u)
		}
	}

	return urls, nil
}

// lookupPending reports whether the branch of a succeeded Task may still have a pull request the control plane has
// not looked up: its last Dispatch has no lookup row yet and no settled report, or its lookup found none within the
// window that is still running.
func lookupPending(ctx context.Context, q *store.Queries, now int64, run store.Run, t store.Task) (bool, error) {
	d, err := q.LastDispatchOfTask(ctx, t.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the last dispatch of task %s: %w", t.ID, err)
	}

	lookup, err := q.PullRequestLookupOf(ctx, d.ID)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		settled, err := q.PullRequestEscalationOf(ctx, store.PullRequestEscalationOfParams{
			TaskID: nullString(t.ID), DispatchID: nullString(d.ID),
		})
		if err != nil {
			return false, fmt.Errorf("reading what task %s's pull request did: %w", t.ID, err)
		}

		if settled > 0 {
			return false, nil
		}

		// Followed only on a host that is registered: else it is never looked up.
		_, err = gitHostOf(ctx, q, run.RepoHost.String)

		return err == nil, nil
	case err != nil:
		return false, fmt.Errorf("reading the pull request found for task %s: %w", t.ID, err)
	case lookup.Url == "":
		return now-lookup.Since <= lookUpWindow.Milliseconds(), nil
	}

	return false, nil
}

// ReopenPullRequest makes followed again, in the open Runs, the pull request a pull_request event of the GitHub
// App said reopened (issue #1802): its last settling says closed, so the Run must not count it as ended. A
// pull_request escalation of state reopened is written on the Dispatch that settled it; the minute's pass reads the
// current state from the host from then on. It says how many it reopened.
func (s *Service) ReopenPullRequest(ctx context.Context, r githost.Request) (int, error) {
	kind, known := registeredKind(ctx, s.read())(r.Repo.Host)
	if !known {
		return 0, nil
	}

	url := requestURL(kind, r)
	reopened := 0

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		// A read that began before is stale, even of a lookup with no closed escalation to reopen (issue #2101).
		if err := q.NotePullRequestStateChanged(ctx, url); err != nil {
			return fmt.Errorf("noting that pull request %s reopened: %w", url, err)
		}

		rows, err := q.ListSettledPullRequestDispatches(ctx, url)
		if err != nil {
			return fmt.Errorf("listing the dispatches of pull request %s: %w", url, err)
		}

		for _, row := range rows {
			settled, err := q.PullRequestEscalationOf(ctx, store.PullRequestEscalationOfParams{
				TaskID: nullString(row.TaskID), DispatchID: nullString(row.DispatchID),
			})
			if err != nil {
				return fmt.Errorf("reading what task %s's pull request did: %w", row.TaskID, err)
			}

			state, err := q.PullRequestLatestState(ctx, store.PullRequestLatestStateParams{
				RunID: nullString(row.RunID), Url: url,
			})
			if err != nil {
				return fmt.Errorf("reading what run %s's pull request did: %w", row.RunID, err)
			}

			if settled == 0 || state != string(PullRequestClosed) {
				continue
			}

			if err := emit(ctx, q, now, event{
				kind: EventEscalation, run: row.RunID, task: row.TaskID, dispatch: row.DispatchID,
				payload: map[string]any{
					"kind": string(EscalationPullRequest), "state": string(PullRequestReopened), "pull_request": url,
					"reason": "reopened",
				},
			}); err != nil {
				return err
			}

			if err := recordPullRequestStateTx(ctx, q, now, row.RunID, row.TaskID, row.DispatchID, url,
				"open", "", ""); err != nil {
				return err
			}

			reopened++
		}

		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("reopening pull request %s: %w", url, err)
	}

	return reopened, nil
}
