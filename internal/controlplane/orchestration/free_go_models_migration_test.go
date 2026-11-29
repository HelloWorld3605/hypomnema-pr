package orchestration

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #1424. Before the upgrade a used-up Go allowance made every Go model wait until its reset, a free
// one too, and a Task whose Dispatch failed on a free model kept that reset. The migration forgets every Go model's
// wait still to come, and leaves the other providers' waits and the past resets as they were.
func TestMigrationForgetsTheWaitsOfGoModels(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_free_go_models_wait_no_more.sql")
	db, p := databaseAt(t, own-1)

	const later, past = int64(9_000_000_000_000), int64(1)

	for _, stmt := range []string{
		`INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at) VALUES
			('/v1/chat/completions', 'opencode-go/hy4-flash-free', 1, 9000000000000),
			('/v1/chat/completions', 'opencode-go/glm-5.3', 1, 9000000000000),
			('/v1/responses', 'codex-subscription/gpt-6.2-sol', 1, 9000000000000)`,
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at) VALUES ('r', 'o', 'open', 'owner', 1, 1)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at)
		 VALUES ('a', 'r', 1, 'implement', 'a', 'ready', 1, 1)`,
		`INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, created_at, updated_at)
		 VALUES ('c', 'a', 'node_a', '/w', 'omp', 'acct', 'open', 1, 1)`,
		`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, epoch, model, failure_class, resets_at,
			created_at, updated_at) VALUES
			('d_free', 'a', 'c', 'node_a', 'failed', 1, 'opencode-go/hy4-flash-free', 'rate_limited', 9000000000000, 1, 1),
			('d_past', 'a', 'c', 'node_a', 'failed', 1, 'opencode-go/glm-5.3', 'rate_limited', 1, 1, 1),
			('d_codex', 'a', 'c', 'node_a', 'failed', 1, 'codex-subscription/gpt-6.2-sol', 'rate_limited',
				9000000000000, 1, 1)`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	_, err := p.UpTo(ctx, own)
	require.NoError(t, err)

	var models []string

	rows, err := db.QueryContext(ctx, `SELECT model FROM gateway_model_cooling ORDER BY model`)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var m string
		require.NoError(t, rows.Scan(&m))
		models = append(models, m)
	}

	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"codex-subscription/gpt-6.2-sol"}, models)

	for id, want := range map[string]sql.NullInt64{
		"d_free": {}, "d_past": {Int64: past, Valid: true}, "d_codex": {Int64: later, Valid: true},
	} {
		var got sql.NullInt64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT resets_at FROM dispatches WHERE id = ?`, id).Scan(&got))
		assert.Equal(t, want, got, id)
	}
}
