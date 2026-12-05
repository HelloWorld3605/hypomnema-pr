package clientapi

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// ListQuestions returns questions in the order they were asked.
func (s *Server) ListQuestions(ctx context.Context, req openapi.ListQuestionsRequestObject,
) (openapi.ListQuestionsResponseObject, error) {
	qs, err := s.svc.ListQuestions(ctx, orchestration.QuestionFilter{
		RunID: val(req.Params.RunId), TaskID: val(req.Params.TaskId),
		AddressedTo: orchestration.Addressee(val(req.Params.AddressedTo)),
		Status:      orchestration.QuestionStatus(val(req.Params.Status)),
		ChatID:      val(req.Params.ChatId),
	})
	if err != nil {
		return nil, err
	}

	out := openapi.ListQuestions200JSONResponse{Data: make([]openapi.Question, 0, len(qs))}
	for _, q := range qs {
		out.Data = append(out.Data, toQuestion(q))
	}

	return out, nil
}

// GetQuestion returns one question.
func (s *Server) GetQuestion(ctx context.Context, req openapi.GetQuestionRequestObject,
) (openapi.GetQuestionResponseObject, error) {
	q, err := s.svc.GetQuestion(ctx, req.QuestionId)
	if err != nil {
		return nil, err
	}

	return openapi.GetQuestion200JSONResponse(toQuestion(q)), nil
}

// AnswerQuestion answers as the owner or as the Run's coordinator, by the
// caller's token.
func (s *Server) AnswerQuestion(ctx context.Context, req openapi.AnswerQuestionRequestObject,
) (openapi.AnswerQuestionResponseObject, error) {
	by := orchestration.AddressOwner
	if k := principal(ctx).Kind; k == bearertoken.Coordinator || k == bearertoken.Bot {
		by = orchestration.AddressCoordinator
	}

	q, err := s.svc.AnswerQuestion(ctx, req.QuestionId, by, answerOf(*req.Body))
	if err != nil {
		return nil, err
	}

	return openapi.AnswerQuestion200JSONResponse(toQuestion(q)), nil
}

// ForwardQuestion passes a coordinator's question to the owner.
func (s *Server) ForwardQuestion(ctx context.Context, req openapi.ForwardQuestionRequestObject,
) (openapi.ForwardQuestionResponseObject, error) {
	if err := s.svc.ForwardQuestion(ctx, req.QuestionId); err != nil {
		return nil, err
	}

	q, err := s.svc.GetQuestion(ctx, req.QuestionId)
	if err != nil {
		return nil, err
	}

	return openapi.ForwardQuestion200JSONResponse(toQuestion(q)), nil
}
