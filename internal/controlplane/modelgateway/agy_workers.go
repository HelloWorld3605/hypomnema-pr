package modelgateway

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

// An Antigravity account that runs a native agy worker (issue #1956) is busy for the gateway while it does: Google
// sees one session of the account at a time, as 9router-go holds one request in flight an account
// (antigravity_connlimit.go, from its probe of 2026-11-17) and Orca keeps a single agy login a machine
// (antigravity-accounts.mdx). The worker takes the account's one place; the gateway's turns go to another account.
// Until the gateway queues each account's requests (#1959), the account is refused as one at its limit of requests
// in flight is.

// AgyWorkers says which Antigravity accounts run a native agy worker now; the orchestration's unsettled Dispatches
// say it.
type AgyWorkers interface {
	AgyWorkerAccounts(ctx context.Context) ([]string, error)
}

// antigravityEnter is antigravityState.enter for a request of the gateway's: an account an agy worker runs is busy.
func (s *Server) antigravityEnter(ctx context.Context, account, model string, now time.Time) (time.Time, bool) {
	if s.agyWorkers != nil {
		held, err := s.agyWorkers.AgyWorkerAccounts(ctx)

		switch {
		case err != nil:
			// Not knowing is not a reason to refuse: the request goes on as before the workers.
			s.logger.WarnContext(ctx, "reading the accounts agy workers run under",
				slog.String("event", "modelgateway.agy_workers_unread"), slog.String("error", err.Error()))
		case slices.Contains(held, account):
			return time.Time{}, false
		}
	}

	return s.antigravity.enter(account, model, now)
}
