package orchestration

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #1706. Going up seeds OpenCode Free as the built-in provider opencode-free of kind opencode_free,
// with the free models of the issue's live check. Going down after the owner used it (a Bot on a free model with a
// free fallback, a chat, a Task, a gateway model whose only target is free and one with another target) leaves each
// without it and the provider gone, as 00156's Down does for opencode-zen; the other providers' rows stay.
func TestTheOpenCodeFreeMigrationSeedsItsProviderAndGoesBackAfterUse(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_opencode_free_provider.sql")
	db, p := databaseAt(t, own-1)

	_, err := p.UpTo(ctx, own)
	require.NoError(t, err)

	var kind string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT kind FROM providers WHERE name = 'opencode-free'`).Scan(&kind))
	assert.Equal(t, "opencode_free", kind)
	assert.Equal(t, []string{
		"deepseek-v4.1-flash-free", "hy4-flash-free", "iceman-free", "mimo-v2.6-flash-free",
		"nemotron-3.5-lightning-free", "nemotron-3.5-super-vl-free",
	}, textColumn(t, db, `SELECT name FROM models WHERE provider = 'opencode-free' ORDER BY name`))

	for _, stmt := range []string{
		`INSERT INTO bots (id, name, provider, model, instructions, fallbacks, created_at, updated_at)
		 VALUES ('bot_free', 'free', 'opencode-free', 'hy4-flash-free', 'i',
		         'opencode-free/iceman-free,codex-subscription/gpt-6.2-sol', 1, 1)`,
		`INSERT INTO chats (id, title, provider, model, created_at, updated_at)
		 VALUES ('cht_free', 'c', 'opencode-free', 'iceman-free', 1, 1)`,
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at) VALUES ('r', 'o', 'open', 'owner', 1, 1)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, model, created_at, updated_at)
		 VALUES ('a', 'r', 1, 'implement', 'a', 'ready', 'opencode-free/hy4-flash-free', 1, 1)`,
		`INSERT INTO gateway_models (name, capability, source, created_at, updated_at) VALUES
		 ('only-free', 'chat', 's', 1, 1), ('mixed', 'chat', 's', 1, 1)`,
		`INSERT INTO gateway_model_targets (model, position, provider, upstream_model) VALUES
		 ('only-free', 0, 'opencode-free', 'iceman-free'),
		 ('mixed', 0, 'opencode-free', 'iceman-free'), ('mixed', 1, 'opencode-zen', 'glm-5.3')`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	_, err = p.Down(ctx)
	require.NoError(t, err)

	assert.Empty(t, textColumn(t, db, `SELECT name FROM providers WHERE name = 'opencode-free'`))
	assert.Empty(t, textColumn(t, db, `SELECT name FROM models WHERE provider = 'opencode-free'`))
	assert.NotEmpty(t, textColumn(t, db, `SELECT name FROM providers WHERE name = 'opencode-zen'`), "Zen is not touched")

	var provider, model sql.NullString

	var fallbacks string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT provider, model, fallbacks FROM bots WHERE id = 'bot_free'`).
		Scan(&provider, &model, &fallbacks))
	assert.False(t, provider.Valid || model.Valid, "the Bot runs with its default")
	assert.Equal(t, "codex-subscription/gpt-6.2-sol", fallbacks, "its other fallback stays")

	require.NoError(t, db.QueryRowContext(ctx, `SELECT provider, model FROM chats WHERE id = 'cht_free'`).
		Scan(&provider, &model))
	assert.False(t, provider.Valid || model.Valid)

	require.NoError(t, db.QueryRowContext(ctx, `SELECT model FROM tasks WHERE id = 'a'`).Scan(&model))
	assert.False(t, model.Valid, "the Task runs with its profile's model")

	assert.Equal(t, []string{"mixed:opencode-zen"},
		textColumn(t, db, `SELECT model || ':' || provider FROM gateway_model_targets ORDER BY model`),
		"a model with only free targets goes; the other keeps its other target")
	assert.Equal(t, []string{"mixed"}, textColumn(t, db, `SELECT name FROM gateway_models ORDER BY name`))
}

// Scenario: issue #1706. An owner who already named a provider opencode-free, of another kind, keeps it as it is,
// and nothing is seeded, as for opencode-zen (00156).
func TestTheOpenCodeFreeMigrationLeavesAnOwnersProviderOfThatName(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_opencode_free_provider.sql")
	db, p := databaseAt(t, own-1)

	_, err := db.ExecContext(ctx, `INSERT INTO providers (name, kind, source, created_at, updated_at)
		VALUES ('opencode-free', 'openai_compatible', 'name: opencode-free', 1, 1)`)
	require.NoError(t, err)

	_, err = p.UpTo(ctx, own)
	require.NoError(t, err)

	assert.Equal(t, []string{"openai_compatible"}, textColumn(t, db, `SELECT kind FROM providers WHERE name = 'opencode-free'`))
	assert.Empty(t, textColumn(t, db, `SELECT name FROM models WHERE provider = 'opencode-free'`))

	_, err = p.Down(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"openai_compatible"}, textColumn(t, db, `SELECT kind FROM providers WHERE name = 'opencode-free'`),
		"going down leaves the owner's provider too")
}

// textColumn is the one text column a query reads, in its order.
func textColumn(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()

	rows, err := db.QueryContext(t.Context(), query)
	require.NoError(t, err)

	defer func() { _ = rows.Close() }()

	var out []string

	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}

	require.NoError(t, rows.Err())

	return out
}
