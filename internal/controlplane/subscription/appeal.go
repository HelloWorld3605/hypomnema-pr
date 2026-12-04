package subscription

import (
	"context"
	"log/slog"
)

// An Antigravity account Google suspended for its terms (issue #1841). The
// link Google gives to appeal it is kept on the account, away from any log:
// OmniRoute extracts it from the error body and stores it on the connection
// (open-sse/services/antigravityVerification.ts), and CLIProxyAPI keeps it on
// the credential it quarantines (internal/runtime/executor/
// antigravity_executor_credits.go). A call that works again clears it.

// Appeal keeps the link Google gave to appeal an account it suspended.
func (s *Service) Appeal(ctx context.Context, token Token, url string) error {
	return s.accounts.SetAccountAppeal(ctx, token.AccountID, url)
}

// AppealCleared forgets the link of an account that works again.
func (s *Service) AppealCleared(ctx context.Context, token Token) error {
	cleared, err := s.accounts.ClearAccountAppeal(ctx, token.AccountID, token.AppealURL)
	if err == nil && cleared {
		s.logger.InfoContext(ctx, "an Antigravity account suspended for its terms works again",
			slog.String("event", "subscription.appeal_cleared"), slog.String("account_id", token.AccountID))
	}

	return err
}
