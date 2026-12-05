package modelgateway_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// ListUsageByTask scans gateway_usage through its created_at index and joins gateway_keys by primary key,
// never scanning the full gateway_usage table (issue #2168).
func TestListUsageByTaskUsesCreatedIndex(t *testing.T) {
	t.Parallel()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	rec := &lastQuery{DB: db}
	_, err = store.New(rec).ListUsageByTask(t.Context(), store.ListUsageByTaskParams{
		Since:     1_000_000,
		RowLimit:  51,
		RowOffset: 0,
	})
	require.NoError(t, err)

	plan := queryPlan(t, db, rec)
	t.Log(plan)
	assert.Contains(t, plan, "SEARCH u USING INDEX gateway_usage_created")
	assert.NotContains(t, plan, "SCAN u")
}
