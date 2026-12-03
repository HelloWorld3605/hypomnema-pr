package agentapi_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// givenToPi records that pi was given what the chat has waiting for it, as the coordinator does once pi read the
// prompt (MarkDeliveredSeqs): the owner's message makes the turn his only once pi was given it (LastTurnInput).
func givenToPi(ctx context.Context, t *testing.T, svc *orchestration.Service, chatID string) {
	t.Helper()

	waiting, err := svc.Undelivered(ctx, chatID)
	require.NoError(t, err)

	if len(waiting) > 0 {
		require.NoError(t, svc.MarkDelivered(ctx, chatID, waiting[len(waiting)-1].Seq))
	}
}
