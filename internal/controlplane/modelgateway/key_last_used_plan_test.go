package modelgateway_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// lastQuery keeps the last query the store ran and its arguments, to read its plan.
type lastQuery struct {
	*sql.DB
	query string
	args  []any
}

func (r *lastQuery) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	r.query, r.args = query, args

	return r.DB.QueryContext(ctx, query, args...)
}

func (r *lastQuery) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	r.query, r.args = query, args

	return r.DB.QueryRowContext(ctx, query, args...)
}

func queryPlan(t *testing.T, db *sql.DB, r *lastQuery) string {
	t.Helper()

	rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+r.query, r.args...)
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

	return strings.Join(plan, "\n")
}

// lastUseInTable reads each key's last use from the requests' rows themselves, by no index.
func lastUseInTable(t *testing.T, db *sql.DB) map[string]int64 {
	t.Helper()

	rows, err := db.QueryContext(t.Context(),
		"SELECT key_id, MAX(created_at) FROM gateway_usage NOT INDEXED GROUP BY key_id")
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	out := map[string]int64{}

	for rows.Next() {
		var (
			key  string
			last int64
		)

		require.NoError(t, rows.Scan(&key, &last))
		out[key] = last
	}

	require.NoError(t, rows.Err())

	return out
}

// Scenario: issue #1592, part of #1512. Every list of the gateway keys, a meeting's transcription and a video's
// audio among them, reads when each key was last used. With the index on key_id alone that read looked every request
// up in its table, 516 MiB at zm's 131k requests; the index now holds created_at too, so the read takes the index
// alone and one key's last use is a seek. The answers are those of a read of the table itself.
func TestKeysLastUsedReadTheIndexAlone(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// Five keys, the last never used; requests out of time order, two of key 1 at the same moment.
	_, err = db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5)
		INSERT INTO gateway_keys (id, name, key_hash, models, created_at)
		SELECT 'key' || i, 'key' || i, 'hash' || i, '["*"]', 1 FROM n`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200)
		INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		    duration_ms, created_at)
		SELECT 'use' || i, 'key' || (1 + (i * 7) % 4), 'model', 'provider', 'upstream', 1, 1, 'ok', 200, 10,
		    1000 + (i * 7919) % 997 FROM n`)
	require.NoError(t, err)

	want := lastUseInTable(t, db)
	require.Len(t, want, 4)

	r := &lastQuery{DB: db}
	q := store.New(r)

	used, err := q.GatewayKeysLastUsed(ctx)
	require.NoError(t, err)

	got := map[string]int64{}
	for _, u := range used {
		got[u.KeyID] = u.LastUsed
	}

	assert.Equal(t, want, got)

	plan := queryPlan(t, db, r)
	assert.Contains(t, plan, "USING COVERING INDEX gateway_usage_key", "the requests' rows are not read")
	assert.NotContains(t, plan, "TEMP B-TREE")

	for key, last := range want {
		one, err := q.GatewayKeyLastUsed(ctx, key)
		require.NoError(t, err)
		assert.Equal(t, last, one, "the last use of %s", key)
	}

	plan = queryPlan(t, db, r)
	assert.Contains(t, plan, "SEARCH gateway_usage USING COVERING INDEX gateway_usage_key (key_id=?)")
	assert.NotContains(t, plan, "TEMP B-TREE", "one key's last use is a seek, not a sort of its requests")
}
