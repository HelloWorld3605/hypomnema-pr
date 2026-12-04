package modelgateway

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
)

// The same reset can arrive as a whole Unix second in an answer header or
// with finer precision from the limits endpoint. Allow two seconds of drift;
// the later reset of the two is the one kept, so a restart rests until it.
const limitResetTolerance = 2 * time.Second

// StoredLimitReading is one window of an account as the history last stored it.
type StoredLimitReading struct {
	AccountID   string
	WindowName  string
	UsedPercent float64
	ResetsAt    time.Time
	ReadAt      time.Time
}

// StoredLimitReadings gives the last stored reading of each window of each account, so a restarted control plane
// keeps what it knew of a used-up window (issue #1826).
func (s *Service) StoredLimitReadings(ctx context.Context) ([]StoredLimitReading, error) {
	rows, err := s.read().LatestSubscriptionLimitReadings(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the subscription limit history: %w", err)
	}

	out := make([]StoredLimitReading, 0, len(rows))
	for _, r := range rows {
		if r.UsedPercent < 0 {
			continue
		}

		var resetsAt time.Time
		if r.ResetsAt.Valid {
			resetsAt = time.UnixMilli(r.ResetsAt.Int64).UTC()
		}

		out = append(out, StoredLimitReading{
			AccountID: r.AccountID, WindowName: r.WindowName, UsedPercent: r.UsedPercent,
			ResetsAt: resetsAt, ReadAt: time.UnixMilli(r.ReadAt).UTC(),
		})
	}

	return out, nil
}

// RecordLimitReading appends a window only when it differs from its last stored reading. A later reset the same
// window is given within the tolerance replaces that reading's reset instead, so a whole-second header reset does
// not hide the finer reset the limits endpoint gives 750 ms later: account selection after a restart rests until
// the finest reset stored (issue #1826).
func (s *Service) RecordLimitReading(
	ctx context.Context, accountID, windowName string, usedPercent float64, resetsAt, readAt time.Time,
) error {
	if math.IsNaN(usedPercent) {
		return nil
	}

	queries := store.New(s.db)

	if usedPercent < 0 {
		if err := queries.ClearExhaustedSubscriptionLimitWindow(ctx, store.ClearExhaustedSubscriptionLimitWindowParams{
			AccountID: accountID, WindowName: windowName, ReadAt: readAt.UnixMilli(),
		}); err != nil {
			return fmt.Errorf("clearing an omitted subscription limit reading: %w", err)
		}

		return nil
	}

	reset := sql.NullInt64{Int64: resetsAt.UnixMilli(), Valid: !resetsAt.IsZero()}

	_, err := queries.UpdateSubscriptionLimitChange(ctx, store.UpdateSubscriptionLimitChangeParams{
		AccountID: accountID, WindowName: windowName, UsedPercent: usedPercent,
		ResetsAt: reset, ResetToleranceMs: limitResetTolerance.Milliseconds(),
	})
	if err != nil {
		return fmt.Errorf("updating a subscription limit reading: %w", err)
	}

	if err := queries.InsertSubscriptionLimitChange(ctx, store.InsertSubscriptionLimitChangeParams{
		AccountID: accountID, WindowName: windowName, UsedPercent: usedPercent,
		ResetsAt: reset, ReadAt: readAt.UnixMilli(), ResetToleranceMs: limitResetTolerance.Milliseconds(),
	}); err != nil {
		return fmt.Errorf("inserting a subscription limit reading: %w", err)
	}

	return nil
}
