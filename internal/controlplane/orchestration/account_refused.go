package orchestration

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// An account the vendor refused for good (issue #1763). The gateway reads it of Claude accounts only: a revoked token
// that a refresh does not bring back, or a 403 permission_error saying the account's organization is disabled. The
// one account is taken out of use, with the vendor's code and short message and when, until the owner turns it on
// again (EnableAccount), as sub2api keeps the error of an account refused for good and stops scheduling it
// (backend/internal/service/ratelimit_service.go:433-583, handleAuthError then SetError). Unlike a deactivated
// workspace (workspace_off.go), no other account goes with it: Anthropic refuses an account, not its siblings. The
// owner is told once for each refusal by the Inbox item of #1414 (TellAccount).

// OffAccountRefused is why an account is off when its vendor refused it for good (Account.OffCode).
const OffAccountRefused = "account_refused"

// AccountOff is an account after TakeAccountOff.
type AccountOff struct {
	// Taken says this call took it out of use; false when a cause already had.
	Taken bool
	// Notice is the Inbox item that tells the owner, and Told says this call added it.
	Notice string
	Told   bool
}

// RefusedToken is the token set of an account its vendor refused: the vault secret it is kept in and its version.
type RefusedToken struct {
	Secret  string
	Version int
}

// TakeAccountOff takes one account of runtime out of use because its vendor refused it for good, keeping reason (the
// provider's code and message) short and without secrets, but only while refused is still the account's current token
// set: a refusal of a version the owner has since signed in over records nothing. An account already off for a cause
// stays as it is, its time and words included. The owner is told once for each time it goes off.
func (s *Service) TakeAccountOff(
	ctx context.Context, runtime, accountID string, refused RefusedToken, reason string,
) (AccountOff, error) {
	acct, err := s.read().GetAccount(ctx, accountID)
	if err != nil {
		return AccountOff{}, notFound(err, "account", accountID)
	}

	if acct.Runtime != runtime {
		return AccountOff{}, fmt.Errorf("%w: account %s is not a %s account", ErrInvalid, accountID, runtime)
	}

	reason = OffReason(reason)

	var out AccountOff

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.TakeAccountOff(ctx, store.TakeAccountOffParams{
			Now: now, OffCode: nullString(OffAccountRefused), OffReason: nullString(reason), ID: accountID,
			Runtime: runtime, SecretName: refused.Secret, Version: int64(refused.Version),
		})
		if err != nil {
			return fmt.Errorf("taking account %s out of use: %w", accountID, err)
		}

		out.Taken = n > 0

		return nil
	})
	if err != nil {
		return AccountOff{}, err
	}

	acct, err = s.read().GetAccount(ctx, accountID)
	if err != nil {
		return out, notFound(err, "account", accountID)
	}

	if acct.OffCode.String != OffAccountRefused || !acct.OffAt.Valid {
		// The owner turned it on meanwhile, signed it in again before the refusal was recorded, or another cause took
		// it off.
		return out, nil
	}

	off, added := millis(acct.OffAt.Int64), millis(acct.CreatedAt)

	todo, told, err := s.Inbox().TellAccount(ctx, inboxstore.AccountNotice{
		// One notice for each time the account goes off: once the owner turned it on, a new refusal is a new notice.
		Key:    runtime + ":" + accountID + ":" + strconv.FormatInt(acct.OffAt.Int64, 10),
		Source: runtime + ":" + accountID,
		Title:  fmt.Sprintf("Account refused: %s account %s is off", runtime, acct.Label),
		Notes:  accountOffNotes(acct.Label, acct.OffReason.String, added, off),
		Quote:  acct.OffReason.String,
	})
	if err != nil {
		return out, fmt.Errorf("telling the owner of a refused account: %w", err)
	}

	out.Notice, out.Told = todo.ID, told

	return out, nil
}

func accountOffNotes(label, reason string, added, off time.Time) string {
	return fmt.Sprintf("The provider refused %s for good (%s UTC): %s\n\nIt was added %s UTC and lived %s. It is out "+
		"of use, alone: the other accounts keep serving. It stays off until you turn it on again on the Models page.",
		label, off.UTC().Format("2006-01-02 15:04"), reason, added.UTC().Format("2006-01-02 15:04"),
		Lifetime(off.Sub(added)))
}

// Lifetime says how long an account served, from when it was added to when it went off (issue #1763), in days and
// hours, or hours and minutes under a day: "2d 4h", "5h 12m", "45m". The Models page counts it the same way.
func Lifetime(d time.Duration) string {
	d = max(d, 0).Truncate(time.Minute)

	days, hours, minutes := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour), int(d%time.Hour/time.Minute)

	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
