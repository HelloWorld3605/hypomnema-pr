package clientapi

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// ListRuns returns a page of Runs, newest first.
func (s *Server) ListRuns(ctx context.Context, req openapi.ListRunsRequestObject,
) (openapi.ListRunsResponseObject, error) {
	cursor, err := decodeCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}

	page, err := s.svc.ListRuns(ctx, orchestration.RunFilter{
		Status: orchestration.RunStatus(val(req.Params.Status)), ChatID: val(req.Params.ChatId),
	},
		cursor, val(req.Params.Limit))
	if err != nil {
		return nil, err
	}

	out := openapi.ListRuns200JSONResponse{
		Data: make([]openapi.Run, 0, len(page.Runs)), NextCursor: encodeCursor(page.Next),
	}
	for _, r := range page.Runs {
		out.Data = append(out.Data, toRun(r))
	}

	return out, nil
}

// CreateRun creates a Run and assigns interactive work to a supervised chat.
func (s *Server) CreateRun(ctx context.Context, req openapi.CreateRunRequestObject,
) (openapi.CreateRunResponseObject, error) {
	tok := principal(ctx)

	chat, err := chatOf(tok, val(req.Body.ChatId))
	if err != nil {
		return nil, err
	}

	nr := orchestration.NewRun{
		Objective: req.Body.Objective, CreatedBy: tok.Name, Repo: val(req.Body.Repo), Base: val(req.Body.Base),
		ChatID: chat, ChatNamed: val(req.Body.ChatId) != "", Uses: val(req.Body.Uses),
	}
	if tok.Kind == bearertoken.Coordinator || tok.Kind == bearertoken.Bot {
		nr.CoordinatorTokenID = tok.ID
	}

	var run orchestration.Run
	key := once(tok, req.Params.IdempotencyKey)
	if tok.Kind == bearertoken.Bot {
		if tok.Routine == "" && chat == "" {
			return nil, fmt.Errorf("%w: a Bot needs a chat to coordinate a Run", orchestration.ErrForbidden)
		}
		nr.Bot = tok.Bot
		run, err = s.svc.CreateRunOnce(ctx, key, nr)
	} else {
		if err := s.canAssignRun(); err != nil {
			return nil, err
		}
		run, err = s.svc.CreateChatRunOnce(ctx, key, nr, s.runCoordinator)
	}
	if err != nil {
		return nil, err
	}

	return openapi.CreateRun201JSONResponse(toRun(run)), nil
}

// AdoptRun assigns a Run that has no chat to a coordinator that can continue it.
func (s *Server) AdoptRun(ctx context.Context, req openapi.AdoptRunRequestObject,
) (openapi.AdoptRunResponseObject, error) {
	if err := s.canAssignRun(); err != nil {
		return nil, err
	}

	run, err := s.svc.AdoptRun(ctx, req.RunId, val(req.Body.ChatId), s.runCoordinator)
	if err != nil {
		return nil, err
	}

	return openapi.AdoptRun200JSONResponse(toRun(run)), nil
}

func (s *Server) canAssignRun() error {
	if s.coordinator == nil || !s.coordinator.Enabled() || s.runCoordinator == "" {
		return fmt.Errorf("%w: enable the chat supervisor and configure its coordinator token before assigning Runs",
			orchestration.ErrConflict)
	}

	return nil
}

// GetRun returns a Run with its Tasks and their latest Dispatches.
func (s *Server) GetRun(ctx context.Context, req openapi.GetRunRequestObject) (openapi.GetRunResponseObject, error) {
	run, err := s.svc.GetRun(ctx, req.RunId)
	if err != nil {
		return nil, err
	}

	tasks, err := s.svc.ListTasks(ctx, run.ID)
	if err != nil {
		return nil, err
	}

	r := toRun(run)
	out := openapi.GetRun200JSONResponse{
		Id: r.Id, Objective: r.Objective, Status: r.Status, CreatedBy: r.CreatedBy,
		Repo: r.Repo, RepoHost: r.RepoHost, Base: r.Base,
		CoordinatorTokenId: r.CoordinatorTokenId, ChatId: r.ChatId, Bot: r.Bot, RoutedBy: r.RoutedBy, CreatedAt: r.CreatedAt,
		UpdatedAt: r.UpdatedAt, FinishedAt: r.FinishedAt, ReviewStall: r.ReviewStall,
		Tasks: make([]openapi.TaskDetail, 0, len(tasks)),
	}

	total, byTask, err := s.svc.RunUsage(ctx, run.ID)
	if err != nil {
		return nil, err
	}

	out.Usage = ptr(toWorkUsage(total))
	heads, err := s.svc.ListPublishedHeads(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	if len(heads) != 0 {
		published := make([]openapi.PublishedHead, 0, len(heads))
		for _, head := range heads {
			published = append(published, openapi.PublishedHead{Branch: head.Branch, Sha: head.SHA})
		}
		out.PublishedHeads = &published
	}

	for _, t := range tasks {
		detail, err := s.taskDetail(ctx, t)
		if err != nil {
			return nil, err
		}

		detail.Usage = ptr(toWorkUsage(byTask[t.ID]))
		out.Tasks = append(out.Tasks, detail)
	}

	return out, nil
}

// FinishRun closes a Run whose Tasks have all ended.
func (s *Server) FinishRun(ctx context.Context, req openapi.FinishRunRequestObject,
) (openapi.FinishRunResponseObject, error) {
	if err := s.svc.FinishRun(ctx, req.RunId); err != nil {
		return nil, err
	}

	run, err := s.svc.GetRun(ctx, req.RunId)
	if err != nil {
		return nil, err
	}

	return openapi.FinishRun200JSONResponse(toRun(run)), nil
}

// CancelRun cancels a Run and its unfinished Tasks.
func (s *Server) CancelRun(ctx context.Context, req openapi.CancelRunRequestObject,
) (openapi.CancelRunResponseObject, error) {
	if err := s.svc.CancelRun(ctx, req.RunId); err != nil {
		return nil, err
	}

	run, err := s.svc.GetRun(ctx, req.RunId)
	if err != nil {
		return nil, err
	}

	return openapi.CancelRun200JSONResponse(toRun(run)), nil
}
