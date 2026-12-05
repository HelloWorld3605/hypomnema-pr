package orchestration

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// AgyWorkerAccounts are the Antigravity accounts an unsettled agy Dispatch runs under (issue #1956): each runs up to
// AntigravityWorkersPerAccount agy workers at once (placement, issue #2067), and the model gateway leaves it alone
// meanwhile, until the gateway counts its requests with the workers (#1959).
func (s *Service) AgyWorkerAccounts(ctx context.Context) ([]string, error) {
	held, err := s.read().ListAccountsInWorkers(ctx, store.ListAccountsInWorkersParams{
		Runtime: "agy", Statuses: activeDispatchStatuses(),
	})
	if err != nil {
		return nil, fmt.Errorf("listing the accounts agy workers run under: %w", err)
	}

	return held, nil
}
