package orchestration

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// An Antigravity account Google suspended for its terms (issue #1841): a 403
// TOS_VIOLATION may carry the link where the owner appeals it. The link is
// kept on the account and shown with it, never written to a log, as OmniRoute
// keeps the extracted verification URL on the connection
// (open-sse/services/antigravityVerification.ts) and CLIProxyAPI keeps the
// appeal metadata on the credential it quarantines
// (internal/runtime/executor/antigravity_executor_credits.go).

// SetAccountAppeal records the link Google gave to appeal an account it
// suspended for its terms; an empty link clears it.
func (s *Service) SetAccountAppeal(ctx context.Context, id, url string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		if url == "" {
			_, err := q.ClearAccountAppeal(ctx, store.ClearAccountAppealParams{Now: now, ID: id})
			if err != nil {
				return fmt.Errorf("clearing the appeal link of account %s: %w", id, err)
			}

			return nil
		}

		// No row changed while a verification mark owns the link: that fact is already on the account.
		_, err := q.SetAccountAppeal(ctx, store.SetAccountAppealParams{Now: now, AppealUrl: nullString(url), ID: id})

		return err
	})
}

// ClearAccountAppeal forgets the link of an account that works again, as a new
// sign-in does; it reports whether one was kept.
func (s *Service) ClearAccountAppeal(ctx context.Context, id string) (bool, error) {
	var cleared bool

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.ClearAccountAppeal(ctx, store.ClearAccountAppealParams{Now: now, ID: id})
		if err != nil {
			return fmt.Errorf("clearing the appeal link of account %s: %w", id, err)
		}

		cleared = n > 0

		return nil
	})

	return cleared, err
}
