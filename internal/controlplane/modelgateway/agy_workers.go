package modelgateway

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

// An Antigravity account that runs a native agy worker (issue #1956) is left alone by the gateway while it does (owner,
// 2026-12-04): its requests go to another account. Apart from that the gateway counts no requests in flight on an
// account (owner, 2026-12-05, issue #1959).

// AgyWorkers says which Antigravity accounts run a native agy worker now; the orchestration's unsettled Dispatches
// say it.
type AgyWorkers interface {
	AgyWorkerAccounts(ctx context.Context) ([]string, error)
}

// admit says whether a request of the gateway's may go to an account on a model now: not while the model rests, nor
// while an agy worker runs the account (owner, 2026-12-04).
func (s *Server) admit(ctx context.Context, account, model string) (time.Time, antigravityEntry) {
	if s.agyWorkerRuns(ctx, account) {
		return time.Time{}, antigravityWorker
	}

	if until := s.antigravity.cooling(account, model, s.svc.clock.Now()); !until.IsZero() {
		return until, antigravityCooling
	}

	return time.Time{}, antigravityEntered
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
