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
// The gateway queues each account's requests (#1959); an account a worker runs is refused, not queued behind it.

// AgyWorkers says which Antigravity accounts run a native agy worker now; the orchestration's unsettled Dispatches
// say it.
type AgyWorkers interface {
	AgyWorkerAccounts(ctx context.Context) ([]string, error)
}

// admit is antigravityState.enter for a request of the gateway's: an account an agy worker runs is refused, before
// the request queues and again after its wait, as the worker holds the account's one place (owner, 2026-12-04).
func (s *Server) admit(ctx context.Context, account, model string) (time.Time, antigravityEntry) {
	if s.agyWorkerRuns(ctx, account) {
		return time.Time{}, antigravityWorker
	}

	until, entry := s.antigravity.enter(ctx, account, model, s.svc.clock.Now)
	if entry == antigravityEntered && s.agyWorkerRuns(ctx, account) {
		s.antigravity.leave(account)

		return time.Time{}, antigravityWorker
	}

	return until, entry
}

func (s *Server) agyWorkerRuns(ctx context.Context, account string) bool {
	if s.agyWorkers == nil {
		return false
	}

	held, err := s.agyWorkers.AgyWorkerAccounts(ctx)
	if err != nil {
		// Not knowing is not a reason to refuse: the request goes on as before the workers.
		s.logger.WarnContext(ctx, "reading the accounts agy workers run under",
			slog.String("event", "modelgateway.agy_workers_unread"), slog.String("error", err.Error()))

		return false
	}

	return slices.Contains(held, account)
}
