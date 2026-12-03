package orchestration

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// alertingRows is the number of made-up findings the migration's test goes up and down with (issue #1757 asks for
// the time on 10,000).
const alertingRows = 10_000

// Scenario: the alerting store's migration makes its tables on a database with rows of its own, takes made-up
// findings, stored costs and a source's settings, keeps at most one open finding per fingerprint, and goes back
// without leaving a table; then it comes up again. It logs how long each step takes on 10,000 findings.
func TestAlertingStoreMigrationGoesUpAndDown(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_alerting_store.sql")
	db, migrations := databaseAt(t, version-1)

	start := time.Now()
	_, err := migrations.UpTo(ctx, version)
	require.NoError(t, err)
	t.Logf("up on an empty store: %s", time.Since(start))

	start = time.Now()
	seedAlertingRows(t, db)
	t.Logf("%d made-up findings written: %s", alertingRows, time.Since(start))

	count := func(query string, args ...any) int {
		t.Helper()

		var n int
		require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&n), query)

		return n
	}

	assert.Equal(t, alertingRows, count(`SELECT count(*) FROM alerting_findings`))
	assert.Equal(t, alertingRows/2, count(`SELECT count(*) FROM alerting_findings WHERE state <> 'resolved'`))

	start = time.Now()
	open := count(`SELECT count(*) FROM alerting_findings
		WHERE source = 'aws-cost' AND subject = 'svc-42' AND rule = 'rise' AND state <> 'resolved'`)
	t.Logf("open finding of one fingerprint read among %d: %s", alertingRows, time.Since(start))
	assert.Equal(t, 1, open)

	_, err = db.ExecContext(ctx, `INSERT INTO alerting_findings (id, source, subject, rule, title, severity, state,
		starts_at, last_seen_at, state_changed_at) VALUES ('fnd_twin', 'aws-cost', 'svc-42', 'rise', 'Twin', 'info',
		'firing', 1, 1, 1)`)
	require.Error(t, err, "a second open row for one fingerprint is refused")

	_, err = db.ExecContext(ctx, `INSERT INTO alerting_findings (id, source, subject, rule, title, severity, state,
		starts_at, last_seen_at, state_changed_at) VALUES ('fnd_bad', 'aws-cost', 'svc-x', 'rise', 'Bad', 'info',
		'resolved', 1, 1, 1)`)
	require.Error(t, err, "a resolved finding has its end")

	assert.Equal(t, 30, count(`SELECT count(*) FROM alerting_costs WHERE source = 'aws-cost'`))
	assert.Equal(t, 1, count(`SELECT count(*) FROM alerting_sources WHERE bot_id = ?`, DefaultBotID))

	start = time.Now()
	_, err = migrations.DownTo(ctx, version-1)
	require.NoError(t, err)
	t.Logf("down with %d findings: %s", alertingRows, time.Since(start))

	assert.Zero(t, count(`SELECT count(*) FROM sqlite_schema WHERE name LIKE 'alerting%'`),
		"no table or index of the store is left")
	assert.Equal(t, 1, count(`SELECT count(*) FROM bots WHERE id = ?`, DefaultBotID), "the Bot a source named stays")

	_, err = migrations.UpTo(ctx, version)
	require.NoError(t, err, "and up again")
	assert.Zero(t, count(`SELECT count(*) FROM alerting_findings`))
}

// seedAlertingRows writes alertingRows findings over alertingRows/2 fingerprints, each with a resolved episode and an
// open one, 30 days of one service's cost and a source that wakes the default Bot.
func seedAlertingRows(t *testing.T, db *sql.DB) {
	t.Helper()

	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	finding, err := tx.PrepareContext(ctx, `INSERT INTO alerting_findings (id, source, subject, rule, title, severity,
		labels, blocks, state, starts_at, last_seen_at, ends_at, state_changed_at, notified_at, notified_severity)
		VALUES (?, 'aws-cost', ?, 'rise', ?, 'warning', '{"service":"made-up"}', '[{"kind":"text","text":"made up"}]',
		?, ?, ?, ?, ?, ?, ?)`)
	require.NoError(t, err)

	defer func() { _ = finding.Close() }()

	for i := range alertingRows {
		subject := fmt.Sprintf("svc-%d", i/2)
		at := int64(i) * 1000

		if i%2 == 0 {
			_, err = finding.ExecContext(ctx, fmt.Sprintf("fnd_%05d", i), subject, "Resolved rise", "resolved", at, at,
				at+500, at+500, at, "warning")
		} else {
			_, err = finding.ExecContext(ctx, fmt.Sprintf("fnd_%05d", i), subject, "Open rise", "firing", at, at,
				nil, at, nil, nil)
		}

		require.NoError(t, err)
	}

	for d := range 30 {
		_, err = tx.ExecContext(ctx, `INSERT INTO alerting_costs (source, day, service, amount, unit, read_at)
			VALUES ('aws-cost', ?, 'Amazon EC2', ?, 'USD', 1)`, fmt.Sprintf("2026-11-%02d", d+1), 12.5+float64(d))
		require.NoError(t, err)
	}

	_, err = tx.ExecContext(ctx, `INSERT INTO alerting_sources (name, enabled, connection, bot_id, paid_requests,
		paid_day, created_at, updated_at) VALUES ('aws-cost', 1, 'aws:main-read', ?, 2, '2026-12-02', 1, 1)`,
		DefaultBotID)
	require.NoError(t, err)

	require.NoError(t, tx.Commit())
}
