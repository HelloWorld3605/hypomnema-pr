package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// How an Antigravity provider's turns are served (issue #1867): by the official agy CLI on the owner's nodes, or by
// the control plane calling Google's Cloud Code API with the account's token. The two share the accounts, so a
// switch needs no new sign-in (9router-go keeps its agy-acp provider apart from antigravity and reads the
// antigravity connection's token, internal/handlers/chat/agy_acp_credentials.go). agy is the default (owner,
// 2026-12-04).
const (
	AntigravityAgy    = "agy"
	AntigravityDirect = "direct"
)

// AntigravityMode is one provider's mode.
type AntigravityMode struct {
	Provider string
	Mode     string
}

// AntigravityModeOf is a provider's mode; a provider never switched runs agy.
func (s *Service) AntigravityModeOf(ctx context.Context, provider string) (string, error) {
	mode, err := s.read().GetAntigravityMode(ctx, provider)
	if errors.Is(err, sql.ErrNoRows) {
		return AntigravityAgy, nil
	}

	if err != nil {
		return "", fmt.Errorf("reading the Antigravity mode of %s: %w", provider, err)
	}

	return mode, nil
}

// AntigravityModes are the modes the owner set, by provider; a provider absent runs agy.
func (s *Service) AntigravityModes(ctx context.Context) (map[string]string, error) {
	rows, err := s.read().ListAntigravityModes(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the Antigravity modes: %w", err)
	}

	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.Provider] = row.Mode
	}

	return out, nil
}

// SetAntigravityMode sets a provider's mode.
func (s *Service) SetAntigravityMode(ctx context.Context, provider, mode string) error {
	if mode != AntigravityAgy && mode != AntigravityDirect {
		return fmt.Errorf("%w: the Antigravity mode is %q, not %s or %s", ErrInvalid, mode, AntigravityAgy,
			AntigravityDirect)
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.UpsertAntigravityMode(ctx, store.UpsertAntigravityModeParams{
			Provider: provider, Mode: mode, Now: now,
		}); err != nil {
			return fmt.Errorf("writing the Antigravity mode of %s: %w", provider, err)
		}

		return nil
	})
}
