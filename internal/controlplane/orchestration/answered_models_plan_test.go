package orchestration

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// queryRecorder keeps the last query the store ran and its arguments.
type queryRecorder struct {
	*sql.DB
	query string
	args  []any
}

func (r *queryRecorder) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	r.query, r.args = query, args

	return r.DB.QueryContext(ctx, query, args...)
}

func (r *queryRecorder) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	r.query, r.args = query, args

	return r.DB.QueryRowContext(ctx, query, args...)
}

// Scenario: issue #1511. While a wait for a model is in force, every read of the accounts asks which models answered
// since. Reading the whole of gateway_usage for that held the only database connection, and Bots could not start. The
// query reads the Dispatches first and finds their usage by its index.
func TestAnsweredGatewayModelsDoNotScanTheUsage(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "plan", "test.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, Migrate(ctx, db))

	recorder := &queryRecorder{DB: db}
	_, err = store.New(recorder).ListAnsweredGatewayModels(ctx, 1)
	require.NoError(t, err)

	rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+recorder.query, recorder.args...)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	var plan []string

	for rows.Next() {
		var (
			id, parent, unused int
			detail             string
		)

		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}

	require.NoError(t, rows.Err())

	text := strings.Join(plan, "\n")
	assert.NotContains(t, text, "SCAN u")
	assert.Contains(t, text, "SEARCH u USING INDEX gateway_usage_key")
	assert.Contains(t, text, "SEARCH k USING INDEX gateway_keys_dispatch")
}
