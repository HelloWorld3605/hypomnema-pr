package modelgateway_test

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario: issue #1897. LatestSubscriptionLimitReadings used a correlated scalar subquery per row (O(N log N)).
// Rewriting it with ROW_NUMBER() OVER (PARTITION BY account_id, window_name ORDER BY read_at DESC, rowid DESC) keeps
// the exact latest reading per account and window (including rowid tie-breaking) in a single pass.
func TestLatestSubscriptionLimitReadingsUsesSinglePassWindow(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// Seed multiple readings per (account_id, window_name), including same read_at ties and NULL resets_at.
	_, err = db.ExecContext(ctx, `INSERT INTO subscription_limit_readings
		(account_id, window_name, used_percent, resets_at, read_at) VALUES
		('acc_b', '5h', 10.0, 2000, 100),
		('acc_b', '5h', 25.0, 2000, 200),
		('acc_a', '5h', 5.0,  NULL, 150),
		('acc_a', '5h', 40.0, 3000, 150),
		('acc_a', '7d', 70.0, 9000, 300),
		('acc_a', '7d', 60.0, 8000, 250)`)
	require.NoError(t, err)

	r := &lastQuery{DB: db}
	got, err := store.New(r).LatestSubscriptionLimitReadings(ctx)
	require.NoError(t, err)

	want := []store.LatestSubscriptionLimitReadingsRow{
		{
			AccountID: "acc_a", WindowName: "5h", UsedPercent: 40.0,
			ResetsAt: sql.NullInt64{Int64: 3000, Valid: true}, ReadAt: 150,
		},
		{
			AccountID: "acc_a", WindowName: "7d", UsedPercent: 70.0,
			ResetsAt: sql.NullInt64{Int64: 9000, Valid: true}, ReadAt: 300,
		},
		{
			AccountID: "acc_b", WindowName: "5h", UsedPercent: 25.0,
			ResetsAt: sql.NullInt64{Int64: 2000, Valid: true}, ReadAt: 200,
		},
	}
	assert.Equal(t, want, got)

	plan := queryPlan(t, db, r)
	assert.NotContains(t, plan, "CORRELATED SCALAR SUBQUERY", plan)
}
