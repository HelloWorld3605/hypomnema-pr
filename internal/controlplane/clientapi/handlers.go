package clientapi

import (
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

var _ openapi.StrictServerInterface = (*Server)(nil)

func once(tok orchestration.Token, key *string) orchestration.Once {
	if key == nil {
		return orchestration.Once{}
	}

	return orchestration.Once{Caller: tok.ID, Key: *key}
}
