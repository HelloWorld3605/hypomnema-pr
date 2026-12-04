package orchestration

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// BoardLimitMax caps the Tasks one ListBoardTasks returns.
const BoardLimitMax = 500

// BoardTask is a Task with its latest Dispatch, follow-ups, and last read pull request state.
type BoardTask struct {
	Task           Task
	LatestDispatch *Dispatch
	FollowUps      []FollowUp
	PullRequest    *PullRequestState
}

// ListBoardTasks returns the Tasks of open Runs and other Tasks changed at or
// after since, most recently changed first. Runs follow their first Task's order.
func (s *Service) ListBoardTasks(ctx context.Context, since time.Time, limit int) ([]BoardTask, []Run, error) {
	if limit <= 0 {
		limit = 200
	}

	q := s.read()
	rows, err := q.ListBoardTasks(ctx, store.ListBoardTasksParams{
		Since: since.UnixMilli(), Lim: int64(min(limit, BoardLimitMax)),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("listing board tasks: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil, nil
	}

	tasks := make([]BoardTask, len(rows))
	taskIDs := make([]string, 0, len(rows))
	taskIndex := make(map[string]int, len(rows))
	runIDs := make([]string, 0, len(rows))
	seenRuns := make(map[string]bool)
	for i, row := range rows {
		tasks[i].Task = taskFromRow(row)
		taskIDs = append(taskIDs, row.ID)
		taskIndex[row.ID] = i
		if !seenRuns[row.RunID] {
			seenRuns[row.RunID] = true
			runIDs = append(runIDs, row.RunID)
		}
	}

	followUps, err := q.ListFollowUpsOfTasks(ctx, taskIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("listing board task follow-ups: %w", err)
	}
	for _, row := range followUps {
		i, ok := taskIndex[row.TaskID]
		if !ok {
			continue // A note of a Task outside the page; the map would give element 0.
		}
		task := &tasks[i]
		task.FollowUps = append(task.FollowUps, followUpFromRow(row))
	}

	dispatches, err := q.ListLastDispatchesOfTasks(ctx, taskIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("reading latest board task dispatches: %w", err)
	}
	dispatchIDs := make([]string, 0, len(dispatches))
	dispatchIndex := make(map[string]int, len(dispatches))
	for _, row := range dispatches {
		dispatch, err := dispatchFromRow(row)
		if err != nil {
			return nil, nil, err
		}
		i, ok := taskIndex[row.TaskID]
		if !ok {
			continue
		}
		tasks[i].LatestDispatch = &dispatch
		dispatchIDs = append(dispatchIDs, row.ID)
		dispatchIndex[row.ID] = i
	}

	if len(dispatchIDs) > 0 {
		lookups, err := q.PullRequestLookupsOfDispatches(ctx, dispatchIDs)
		if err != nil {
			return nil, nil, fmt.Errorf("reading board task pull request states: %w", err)
		}
		for _, row := range lookups {
			i, ok := dispatchIndex[row.DispatchID]
			if !ok {
				continue
			}
			tasks[i].PullRequest = pullRequestStateFromLookup(row)
		}
	}

	runs, err := listBoardRuns(ctx, q, runIDs)
	if err != nil {
		return nil, nil, err
	}
	return tasks, runs, nil
}

func listBoardRuns(ctx context.Context, q *store.Queries, ids []string) ([]Run, error) {
	rows, err := q.ListRunsWithBotByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("listing board runs: %w", err)
	}

	byID := make(map[string]Run, len(rows))
	for _, row := range rows {
		run := runFromRow(row.Run)
		run.Bot = row.Bot
		byID[run.ID] = run
	}

	runs := make([]Run, 0, len(ids))
	var openIDs []string
	for _, id := range ids {
		run, ok := byID[id]
		if !ok {
			return nil, notFound(sql.ErrNoRows, "run", id)
		}
		runs = append(runs, run)
		if run.Status == RunOpen {
			openIDs = append(openIDs, id)
		}
	}
	if len(openIDs) == 0 {
		return runs, nil
	}

	events, err := q.ListLatestTaskEventsOfOpenRuns(ctx, openIDs)
	if err != nil {
		return nil, fmt.Errorf("reading run review stall: %w", err)
	}
	stalls := make(map[string]*ReviewStall, len(events))
	for _, event := range events {
		stall, err := reviewStallFromPayload(event.Payload)
		if err != nil {
			return nil, err
		}
		stalls[event.RunID] = stall
	}
	for i := range runs {
		runs[i].ReviewStall = stalls[runs[i].ID]
	}
	return runs, nil
}
