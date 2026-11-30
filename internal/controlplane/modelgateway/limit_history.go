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
// with finer precision from the limits endpoint. Allow two seconds of drift.
const limitResetTolerance = 2 * time.Second

// RecordLimitReading appends a window only when it differs from its last stored reading.
func (s *Service) RecordLimitReading(
	ctx context.Context, accountID, windowName string, usedPercent float64, resetsAt, readAt time.Time,
) error {
	if math.IsNaN(usedPercent) {
		return nil
	}

	reset := sql.NullInt64{Int64: resetsAt.UnixMilli(), Valid: !resetsAt.IsZero()}
	if err := store.New(s.db).InsertSubscriptionLimitChange(ctx, store.InsertSubscriptionLimitChangeParams{
		AccountID: accountID, WindowName: windowName, UsedPercent: usedPercent,
		ResetsAt: reset, ReadAt: readAt.UnixMilli(), ResetToleranceMs: limitResetTolerance.Milliseconds(),
	}); err != nil {
		return fmt.Errorf("inserting a subscription limit reading: %w", err)
	}

	return nil
}
