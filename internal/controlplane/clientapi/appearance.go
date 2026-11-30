package clientapi

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// GetChatBackground reads the signed-in user's chat background (issue #1379).
func (s *Server) GetChatBackground(
	ctx context.Context, _ openapi.GetChatBackgroundRequestObject,
) (openapi.GetChatBackgroundResponseObject, error) {
	if callerOf(ctx).sessionID == "" {
		return nil, fmt.Errorf("%w: a web session is required", errForbidden)
	}

	id, err := s.svc.Users().ChatBackground(ctx, principal(ctx).ID)
	if err != nil {
		return nil, err
	}

	return openapi.GetChatBackground200JSONResponse{Id: id}, nil
}

// PutChatBackground keeps the signed-in user's choice. The API contract validates the ID before this runs.
func (s *Server) PutChatBackground(
	ctx context.Context, req openapi.PutChatBackgroundRequestObject,
) (openapi.PutChatBackgroundResponseObject, error) {
	if callerOf(ctx).sessionID == "" {
		return nil, fmt.Errorf("%w: a web session is required", errForbidden)
	}

	id, err := s.svc.Users().SetChatBackground(ctx, principal(ctx).ID, string(req.Body.Id))
	if err != nil {
		return nil, err
	}

	return openapi.PutChatBackground200JSONResponse{Id: id}, nil
}
