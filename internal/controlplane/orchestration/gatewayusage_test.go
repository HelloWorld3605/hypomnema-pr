package orchestration

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: a database from before the one-hour cache writes (migration
// 00078, issue #448). A request recorded before keeps its counts and its cost,
// with no one-hour part; the way back drops the column and keeps the row.
//
// The way back is testCacheWrittenForAnHourGoesBack, a step of TestMigrationChain, so that this test never goes down from the
// latest version (issue #1433).
func TestMigrationAddsTheCacheWrittenForAnHour(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, 77)
	seedUsageBeforeTheHourCache(t, db)

	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	var written, hour, cost int64
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT cache_write_tokens, cache_write_1h_tokens, cost_micros FROM gateway_usage WHERE id = 'gwu_1'`).
		Scan(&written, &hour, &cost))
	assert.Equal(t, []int64{50, 0, 420}, []int64{written, hour, cost}, "nothing is recomputed")
}

// testCacheWrittenForAnHourGoesBack is TestMigrationAddsTheCacheWrittenForAnHour's way back, a step of
// TestMigrationChain at 77: the way back drops the column and keeps the row.
func testCacheWrittenForAnHourGoesBack(t *testing.T, db *sql.DB, p *goose.Provider) {
	ctx := t.Context()
	seedUsageBeforeTheHourCache(t, db)
	upOne(t, p, 78)

	_, err := p.DownTo(ctx, 77)
	require.NoError(t, err)

	var n int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_usage`).Scan(&n))
	assert.Equal(t, 1, n)
}

// seedUsageBeforeTheHourCache writes, at version 77, a key and a request it made with cache writes.
func seedUsageBeforeTheHourCache(t *testing.T, db *sql.DB) {
	t.Helper()

	for _, stmt := range []string{
		`INSERT INTO gateway_keys (id, name, key_hash, models, created_at) VALUES ('gwk_1', 'pi', 'h', '["*"]', 1)`,
		`INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
			prompt_tokens, completion_tokens, cache_write_tokens, cost_micros, duration_ms, created_at)
			VALUES ('gwu_1', 'gwk_1', 'sol', 'claude-subscription', 'claude-sonnet-5-5', 1, 1, 'ok', 200,
			        100, 10, 50, 420, 5, 1)`,
	} {
		_, err := db.ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}
}

// Scenario: a database from before the daily ledger (migration 00121, issue #856). The ledger starts from the
// request rows still kept, one row a UTC day, caller, model, provider and account; the way back drops it.
//
// The way back is testDailyLedgerGoesBack, a step of TestMigrationChain, so that this test never goes down from the
// latest version (issue #1433).
func TestMigrationFillsTheDailyLedgerFromTheRequests(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, p := databaseAt(t, 120)
	day := seedRequestsBeforeTheLedger(t, db)

	_, err := p.UpTo(ctx, 125)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM gateway_usage WHERE id = 'gwu_3'`)
	require.NoError(t, err)
	require.NoError(t, Migrate(ctx, db))
	require.NoError(t, CheckSchema(ctx, db))

	var rows, requests, ok, failed, prompt, cost, unpriced, okMs int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) OVER (), requests, ok, failed, prompt_tokens,
		cost_micros, unpriced, ok_duration_ms FROM gateway_usage_daily WHERE day = ? AND caller = 'owner'`, day).
		Scan(&rows, &requests, &ok, &failed, &prompt, &cost, &unpriced, &okMs))
	assert.Equal(t, []int64{1, 2, 1, 1, 150, 420, 1, 500},
		[]int64{rows, requests, ok, failed, prompt, cost, unpriced, okMs})

	var estimated, estimatedPrompt, measuredPrompt, measuredCached int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT estimated_requests, estimated_prompt_tokens,
		measured_prompt_tokens, measured_cached_tokens FROM gateway_usage_daily WHERE day = ?`, day).
		Scan(&estimated, &estimatedPrompt, &measuredPrompt, &measuredCached))
	assert.Equal(t, []int64{1, 50, 100, 80}, []int64{estimated, estimatedPrompt, measuredPrompt, measuredCached})

	require.NoError(t, db.QueryRowContext(ctx, `SELECT prompt_tokens, cost_micros, estimated_requests,
		estimated_prompt_tokens, measured_prompt_tokens, measured_cached_tokens FROM gateway_usage_daily WHERE day < ?`, day).
		Scan(&prompt, &cost, &estimated, &estimatedPrompt, &measuredPrompt, &measuredCached))
	assert.Equal(t, []int64{1, 1, 0, 0, 0, 0},
		[]int64{prompt, cost, estimated, estimatedPrompt, measuredPrompt, measuredCached},
		"purged requests keep their totals without guessing their measured/estimated split")

	var days int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM gateway_usage_daily`).Scan(&days))
	assert.Equal(t, 2, days, "each UTC day has a row of its own")
}

// testDailyLedgerGoesBack is TestMigrationFillsTheDailyLedgerFromTheRequests' way back, a step of TestMigrationChain
// at 120: with the request purged after the ledger was filled, the ledger and the migrations that change it after
// (00132 and 00135, the last that does) go back.
func testDailyLedgerGoesBack(t *testing.T, db *sql.DB, p *goose.Provider) {
	ctx := t.Context()
	seedRequestsBeforeTheLedger(t, db)

	_, err := p.UpTo(ctx, 125)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM gateway_usage WHERE id = 'gwu_3'`)
	require.NoError(t, err)
	_, err = p.UpTo(ctx, migrationVersion(t, "_gateway_model_cooling.sql"))
	require.NoError(t, err)

	_, err = p.DownTo(ctx, 120)
	require.NoError(t, err)
}

// seedRequestsBeforeTheLedger writes, at version 120, a key and its requests on two UTC days, and returns the later
// day.
func seedRequestsBeforeTheLedger(t *testing.T, db *sql.DB) int64 {
	t.Helper()

	day := int64(20_000) * 86_400_000

	for _, stmt := range []string{
		`INSERT INTO gateway_keys (id, name, key_hash, models, created_at) VALUES ('gwk_1', 'pi', 'h', '["*"]', 1)`,
		fmt.Sprintf(`INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome,
			status, prompt_tokens, completion_tokens, cached_tokens, estimated, cost_micros, duration_ms, created_at)
			VALUES ('gwu_1', 'gwk_1', 'sol', 'p', 'm', 1, 1, 'ok', 200, 100, 10, 80, 0, 420, 500, %d),
			       ('gwu_2', 'gwk_1', 'sol', 'p', 'm', 1, 1, 'truncated', 200, 50, 5, 0, 1, NULL, 900, %d),
			       ('gwu_3', 'gwk_1', 'sol', 'p', 'm', 1, 1, 'ok', 200, 1, 1, 1, 0, 1, 1, %d)`, day+1, day+2, day-1),
	} {
		_, err := db.ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}

	return day
}
