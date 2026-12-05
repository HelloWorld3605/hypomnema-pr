package clientapi

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// GetMe returns the calling token.
func (s *Server) GetMe(ctx context.Context, _ openapi.GetMeRequestObject) (openapi.GetMeResponseObject, error) {
	tok := principal(ctx)

	return openapi.GetMe200JSONResponse{Id: tok.ID, Name: tok.Name, Kind: openapi.TokenKind(tok.Kind)}, nil
}
