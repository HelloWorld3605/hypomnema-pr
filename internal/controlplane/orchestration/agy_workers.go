package orchestration

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// AgyWorkerAccounts are the Antigravity accounts an unsettled agy Dispatch runs under (issue #1956): each runs one
// agy worker at a time (placement), and the model gateway leaves it alone meanwhile, so that Google sees one session
// of the account at a time.
func (s *Service) AgyWorkerAccounts(ctx context.Context) ([]string, error) {
	held, err := s.read().ListAccountsInWorkers(ctx, store.ListAccountsInWorkersParams{
		Runtime: "agy", Statuses: activeDispatchStatuses(),
	})
	if err != nil {
		return nil, fmt.Errorf("listing the accounts agy workers run under: %w", err)
	}

	return held, nil
}
