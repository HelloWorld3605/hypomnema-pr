package clientapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

func (s *Server) taskDetail(ctx context.Context, t orchestration.Task) (openapi.TaskDetail, error) {
	fs, err := s.svc.ListFollowUps(ctx, t.ID)
	if err != nil {
		return openapi.TaskDetail{}, err
	}

	d, err := s.svc.LatestDispatch(ctx, t.ID)
	if errors.Is(err, orchestration.ErrNotFound) {
		return toTaskDetail(t, nil, fs, nil), nil
	}

	if err != nil {
		return openapi.TaskDetail{}, err
	}

	pr, ok, err := s.svc.PullRequestOfDispatch(ctx, d.ID)
	if err != nil {
		return openapi.TaskDetail{}, err
	}

	var prPtr *orchestration.PullRequestState
	if ok {
		prPtr = &pr
	}

	return toTaskDetail(t, &d, fs, prPtr), nil
}

// CreateTasks adds Tasks to a Run.
func (s *Server) CreateTasks(ctx context.Context, req openapi.CreateTasksRequestObject,
) (openapi.CreateTasksResponseObject, error) {
	in := make([]orchestration.NewTask, 0, len(req.Body.Tasks))
	for _, t := range req.Body.Tasks {
		if principal(ctx).Kind != bearertoken.Owner && (t.Runtime != nil || t.Model != nil || t.Effort != nil) {
			return nil, fmt.Errorf("%w: only the owner can override Task runtime, model or effort", orchestration.ErrForbidden)
		}
		in = append(in, fromNewTask(t))
	}

	// A Bot gives work only to the worker profiles it may (issue #169), as OpenClaw refuses a spawn target that
	// allowAgents does not name and says which are allowed (subagent-target-policy.ts L146-200).
	if tok := principal(ctx); tok.Kind == bearertoken.Bot {
		bot, err := s.svc.GetBot(ctx, tok.Bot)
		if err != nil {
			return nil, err
		}

		for _, t := range in {
			if err := bot.MayGive(t.Profile); err != nil {
				return nil, err
			}
		}
	}

	tasks, err := s.svc.CreateTasksOnce(ctx, once(principal(ctx), req.Params.IdempotencyKey), req.RunId, in)
	if err != nil {
		return nil, err
	}

	out := openapi.CreateTasks201JSONResponse{Data: make([]openapi.Task, 0, len(tasks))}
	for _, t := range tasks {
		out.Data = append(out.Data, toTask(t))
	}

	return out, nil
}

// GetTask returns a Task with its latest Dispatch.
func (s *Server) GetTask(ctx context.Context, req openapi.GetTaskRequestObject) (openapi.GetTaskResponseObject, error) {
	t, err := s.svc.GetTask(ctx, req.TaskId)
	if err != nil {
		return nil, err
	}

	detail, err := s.taskDetail(ctx, t)
	if err != nil {
		return nil, err
	}

	usage, err := s.svc.TaskUsage(ctx, t.ID)
	if err != nil {
		return nil, err
	}

	detail.Usage = ptr(toWorkUsage(usage))

	return openapi.GetTask200JSONResponse(detail), nil
}

// boardWindow is how far back a board looks for Tasks of Runs no longer open.
const boardWindow = 24 * time.Hour

// ListTasks returns the Tasks a board shows, with their latest Dispatch and
// their Runs.
func (s *Server) ListTasks(ctx context.Context, req openapi.ListTasksRequestObject,
) (openapi.ListTasksResponseObject, error) {
	since := time.Now().Add(-boardWindow)
	if req.Params.Since != nil {
		since = *req.Params.Since
	}

	// Read first, so an event between it and the snapshot is followed, not lost.
	after, err := s.svc.LastEventSeq(ctx)
	if err != nil {
		return nil, err
	}

	tasks, runs, err := s.svc.ListBoardTasks(ctx, since, val(req.Params.Limit))
	if err != nil {
		return nil, err
	}

	out := openapi.ListTasks200JSONResponse{
		Data: make([]openapi.TaskDetail, 0, len(tasks)), Runs: make([]openapi.Run, 0, len(runs)), After: after,
	}

	for _, t := range tasks {
		out.Data = append(out.Data, toTaskDetail(t.Task, t.LatestDispatch, t.FollowUps, t.PullRequest))
	}
	for _, run := range runs {
		out.Runs = append(out.Runs, toRun(run))
	}

	return out, nil
}

// CancelTask cancels a Task.
func (s *Server) CancelTask(ctx context.Context, req openapi.CancelTaskRequestObject,
) (openapi.CancelTaskResponseObject, error) {
	if err := s.svc.CancelTask(ctx, req.TaskId); err != nil {
		return nil, err
	}

	t, err := s.svc.GetTask(ctx, req.TaskId)
	if err != nil {
		return nil, err
	}

	return openapi.CancelTask200JSONResponse(toTask(t)), nil
}

// EndUnconfirmedStop ends, as canceled, a Task whose worker's stop could not be confirmed. Its policy lets only the
// owner call it (issue #1548).
func (s *Server) EndUnconfirmedStop(ctx context.Context, req openapi.EndUnconfirmedStopRequestObject,
) (openapi.EndUnconfirmedStopResponseObject, error) {
	if err := s.svc.EndUnconfirmedStop(ctx, req.TaskId); err != nil {
		return nil, err
	}

	t, err := s.svc.GetTask(ctx, req.TaskId)
	if err != nil {
		return nil, err
	}

	return openapi.EndUnconfirmedStop200JSONResponse(toTask(t)), nil
}

// ReopenTask gives a failed Task a new start. A Task its provider refused for its safety policy reopens only for the
// owner (issue #1413).
func (s *Server) ReopenTask(ctx context.Context, req openapi.ReopenTaskRequestObject,
) (openapi.ReopenTaskResponseObject, error) {
	if err := s.svc.ReopenTask(ctx, req.TaskId, principal(ctx).Kind == bearertoken.Owner); err != nil {
		return nil, err
	}

	t, err := s.svc.GetTask(ctx, req.TaskId)
	if err != nil {
		return nil, err
	}

	return openapi.ReopenTask200JSONResponse(toTask(t)), nil
}

// FollowUpTask asks more of the worker of a Task that succeeded or waits at a
// Gate (issue #714), as the owner or as the
// Run's coordinator by the caller's token (issue #666).
func (s *Server) FollowUpTask(ctx context.Context, req openapi.FollowUpTaskRequestObject,
) (openapi.FollowUpTaskResponseObject, error) {
	by := orchestration.AddressOwner
	if k := principal(ctx).Kind; k == bearertoken.Coordinator || k == bearertoken.Bot {
		by = orchestration.AddressCoordinator
	}

	if _, err := s.svc.FollowUpTask(ctx, req.TaskId, by, req.Body.Note); err != nil {
		return nil, err
	}

	t, err := s.svc.GetTask(ctx, req.TaskId)
	if err != nil {
		return nil, err
	}

	return openapi.FollowUpTask200JSONResponse(toTask(t)), nil
}

// SendTaskMessage durably sends a message to a Task's worker (issue #688),
// steering it live while running or queuing/promoting a follow-up.
func (s *Server) SendTaskMessage(ctx context.Context, req openapi.SendTaskMessageRequestObject,
) (openapi.SendTaskMessageResponseObject, error) {
	p := principal(ctx)

	senderKind := orchestration.SenderOwner
	if p.Kind == bearertoken.Coordinator || p.Kind == bearertoken.Bot {
		senderKind = orchestration.SenderCoordinator
	}

	msg, err := s.svc.SendTaskMessage(ctx, req.TaskId, orchestration.SendMessageInput{
		SenderKind:  senderKind,
		SenderID:    p.ID,
		Body:        req.Body.Body,
		Mode:        orchestration.MessageMode(val(req.Body.Mode)),
		ClientMsgID: val(req.Body.ClientMsgId),
	})
	if err != nil {
		return nil, err
	}

	return openapi.SendTaskMessage201JSONResponse(toTaskMessage(msg)), nil
}

// GetTaskDiff asks the Task's node for the changed file list and bounded unified patch of its worktree (issue #1981).
func (s *Server) GetTaskDiff(ctx context.Context, req openapi.GetTaskDiffRequestObject,
) (openapi.GetTaskDiffResponseObject, error) {
	var scope orchestration.WorktreeDiffScope
	if req.Params.Scope != nil {
		scope = orchestration.WorktreeDiffScope(*req.Params.Scope)
	}

	diff, err := s.svc.DiffTaskWorktree(ctx, req.TaskId, orchestration.WorktreeDiffOptions{
		Scope:        scope,
		Path:         val(req.Params.Path),
		MetadataOnly: val(req.Params.MetadataOnly),
		MaxBytes:     val(req.Params.MaxBytes),
	})
	if err != nil {
		return nil, err
	}

	return openapi.GetTaskDiff200JSONResponse(toTaskWorktreeDiff(diff)), nil
}

// ListTaskCheckpoints returns all turn-level hidden Git checkpoints recorded for a Task (issue #1980).
func (s *Server) ListTaskCheckpoints(ctx context.Context, req openapi.ListTaskCheckpointsRequestObject,
) (openapi.ListTaskCheckpointsResponseObject, error) {
	cps, err := s.svc.ListTaskCheckpoints(ctx, req.TaskId)
	if err != nil {
		return nil, err
	}

	out := make([]openapi.TaskCheckpoint, 0, len(cps))
	for _, cp := range cps {
		out = append(out, toTaskCheckpoint(cp))
	}

	return openapi.ListTaskCheckpoints200JSONResponse{Data: out}, nil
}

// DiffTaskCheckpoint asks the Task's node for the file summary and unified patch for a checkpoint (issue #1980).
func (s *Server) DiffTaskCheckpoint(ctx context.Context, req openapi.DiffTaskCheckpointRequestObject,
) (openapi.DiffTaskCheckpointResponseObject, error) {
	var fromID int64
	if req.Params.From != nil {
		fromID = *req.Params.From
	} else {
		cps, err := s.svc.ListTaskCheckpoints(ctx, req.TaskId)
		if err != nil {
			return nil, err
		}

		idx := -1
		for i, cp := range cps {
			if cp.ID == req.CheckpointId {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, fmt.Errorf("%w: checkpoint %d", orchestration.ErrNotFound, req.CheckpointId)
		}

		fromID = defaultDiffBaseCheckpoint(cps, idx)
	}

	diff, err := s.svc.DiffTaskCheckpoints(ctx, req.TaskId, fromID, req.CheckpointId, val(req.Params.MaxBytes))
	if err != nil {
		return nil, err
	}

	return openapi.DiffTaskCheckpoint200JSONResponse(toTaskCheckpointDiff(fromID, req.CheckpointId, diff)), nil
}

func defaultDiffBaseCheckpoint(cps []orchestration.Checkpoint, targetIdx int) int64 {
	target := cps[targetIdx]
	if target.Phase == orchestration.CheckpointPhasePost {
		for i := targetIdx - 1; i >= 0; i-- {
			if cps[i].DispatchID == target.DispatchID && cps[i].Phase == orchestration.CheckpointPhasePre {
				return cps[i].ID
			}
		}
	}
	if targetIdx > 0 {
		return cps[targetIdx-1].ID
	}

	return target.ID
}

// RewindTask safely restores a repo-backed Task's worktree to a captured checkpoint (issue #1980).
func (s *Server) RewindTask(ctx context.Context, req openapi.RewindTaskRequestObject,
) (openapi.RewindTaskResponseObject, error) {
	res, err := s.svc.RewindTask(ctx, req.TaskId, req.Body.CheckpointId)
	if err != nil {
		return nil, err
	}

	return openapi.RewindTask200JSONResponse(toRewindTaskResponse(res)), nil
}
