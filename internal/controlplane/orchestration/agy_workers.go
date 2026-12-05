package orchestration

import (
	"context"
	"fmt"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// AgyWorkerAccounts are the Antigravity accounts an unsettled agy Dispatch runs under, each once (issue #1956): each
// runs at most agyWorkersPerAccount agy workers at once (placement), and the model gateway leaves it alone meanwhile.
func (s *Service) AgyWorkerAccounts(ctx context.Context) ([]string, error) {
	held, err := s.read().ListAccountsInWorkers(ctx, store.ListAccountsInWorkersParams{
		Runtime: "agy", Statuses: activeDispatchStatuses(),
	})
	if err != nil {
		return nil, fmt.Errorf("listing the accounts agy workers run under: %w", err)
	}

	return slices.Compact(held), nil
}
