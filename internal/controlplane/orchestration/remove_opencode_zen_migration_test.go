package orchestration

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1707): a fresh control plane has the OpenCode Zen provider 00156 seeded, and a second provider of
// kind opencode_zen the owner named; a Bot, a profile version, a chat, a Task, a gateway model and a hidden model name
// Zen, a Bot's and a profile's fallbacks mix a Zen model with a Go one, and a gateway call to Zen is on record. The
// migration takes every Zen provider off with its models, leaves what named one without it and keeps the Go parts
// and the usage; Down seeds the provider again as 00156 did, and Up takes it off again.
func TestRemovingOpenCodeZenTakesOffItsProviderAndWhatNamesIt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_remove_opencode_zen_provider.sql")
	db, p := databaseAt(t, version-1)

	count := func(query string, args ...any) int {
		t.Helper()

		var n int
		require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&n), query)

		return n
	}

	require.Equal(t, 1, count(`SELECT count(*) FROM providers WHERE name = 'opencode-zen' AND kind = 'opencode_zen'`),
		"00156 seeded the provider")
	require.Equal(t, 5, count(`SELECT count(*) FROM models WHERE provider = 'opencode-zen'`))

	for _, stmt := range []string{
		`INSERT INTO providers (name, kind, source, created_at, updated_at)
		 VALUES ('my-zen', 'opencode_zen', 'name: my-zen', 0, 0)`,
		`INSERT INTO models (provider, name) VALUES ('my-zen', 'kimi-k3')`,
		`INSERT INTO hidden_models (provider, model) VALUES ('opencode-zen', 'glm-5.3'), ('opencode-go', 'glm-5.3')`,
		`INSERT INTO bots (id, name, provider, model, fallbacks, created_at, updated_at)
		 VALUES ('zen-bot', 'Zen', 'opencode-zen', 'glm-5.3', 'opencode-go/glm-5.3,my-zen/kimi-k3,opencode-go/kimi-k3', 0, 0),
		        ('go-bot', 'Go', 'opencode-go', 'glm-5.3', 'opencode-zen/glm-5.3,opencode-go/kimi-k3,my-zen/kimi-k3',
		         0, 0)`,
		`INSERT INTO bot_versions (id, bot_id, version, settings, source, created_at)
		 VALUES ('bv1', 'go-bot', 1, '{"provider":"opencode-go","model":"glm-5.3",` +
			`"fallbacks":["opencode-zen/glm-5.3","opencode-go/kimi-k3","my-zen/kimi-k3"],"connections":null}', 'save', 0),
		        ('bv2', 'go-bot', 2, '{"provider":"opencode-go","model":"glm-5.3",` +
			`"fallbacks":["my-zen/kimi-k3"],"connections":null}', 'save', 0)`,
		`INSERT INTO profiles (name, current_version_id, created_at, updated_at) VALUES ('zen-profile', 'pv1', 0, 0)`,
		`INSERT INTO profile_versions (id, profile, version, source, digest, runtime, provider, model, fallbacks,
		 created_at)
		 VALUES ('pv1', 'zen-profile', 1, 's', 'd', 'pi', 'opencode-zen', 'glm-5.3',
		         'opencode-zen/kimi-k3,opencode-go/glm-5.3', 0),
		        ('pv2', 'zen-profile', 2, 's', 'd', 'pi', 'opencode-go', 'glm-5.3',
		         'opencode-zen/kimi-k3,opencode-go/kimi-k3,my-zen/glm-5.3', 0)`,
		`INSERT INTO chats (id, title, provider, model, created_at, updated_at)
		 VALUES ('zen-chat', 't', 'my-zen', 'kimi-k3', 0, 0)`,
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		 VALUES ('r1', 'o', 'open', 'owner', 0, 0)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, model, status, created_at, updated_at)
		 VALUES ('zen-task', 'r1', 0, 'implementer', 's', 'opencode-zen/glm-5.3', 'pending', 0, 0),
		        ('go-task', 'r1', 1, 'implementer', 's', 'opencode-go/glm-5.3', 'pending', 0, 0)`,
		`INSERT INTO gateway_models (name, capability, source, created_at, updated_at)
		 VALUES ('only-zen', 'chat', 's', 0, 0), ('zen-and-go', 'chat', 's', 0, 0)`,
		`INSERT INTO gateway_model_targets (model, position, provider, upstream_model)
		 VALUES ('only-zen', 0, 'opencode-zen', 'glm-5.3'),
		        ('zen-and-go', 0, 'my-zen', 'kimi-k3'), ('zen-and-go', 1, 'opencode-go', 'kimi-k3')`,
		`INSERT INTO gateway_keys (id, name, key_hash, models, created_at)
		 VALUES ('k1', 'pi', 'h', '["*"]', 0)`,
		`INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		 duration_ms, created_at)
		 VALUES ('u1', 'k1', 'opencode-zen/glm-5.3', 'opencode-zen', 'glm-5.3', 1, 1, 'ok', 200, 5, 0)`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	// The providers of other kinds the migrations seeded before this one, with their models, are left as they are.
	keptModels := map[string]int{}
	for _, kept := range []string{"opencode-go", "opencode-free", "openrouter"} {
		keptModels[kept] = count(`SELECT count(*) FROM models WHERE provider = ?`, kept)
	}

	up := func() {
		t.Helper()

		_, err := p.UpTo(ctx, version)
		require.NoError(t, err)

		assert.Zero(t, count(`SELECT count(*) FROM providers WHERE kind = 'opencode_zen'`), "no Zen provider is left")
		assert.Zero(t, count(`SELECT count(*) FROM models WHERE provider IN ('opencode-zen', 'my-zen')`))
		assert.Zero(t, count(`SELECT count(*) FROM hidden_models WHERE provider = 'opencode-zen'`))
		assert.Equal(t, 1, count(`SELECT count(*) FROM hidden_models WHERE provider = 'opencode-go'`))
		assert.Zero(t, count(`SELECT count(*) FROM pragma_foreign_key_check`))
		assert.Equal(t, 1, count(`SELECT count(*) FROM gateway_usage WHERE id = 'u1' AND provider = 'opencode-zen'`),
			"a past call stays as history")
		assert.Positive(t, count(`SELECT count(*) FROM models WHERE provider = 'opencode-go'`), "Go keeps its models")
		for _, kept := range []string{"opencode-go", "opencode-free", "openrouter"} {
			assert.Equal(t, 1, count(`SELECT count(*) FROM providers WHERE name = ?`, kept), "%s stays", kept)
			assert.Equal(t, keptModels[kept], count(`SELECT count(*) FROM models WHERE provider = ?`, kept),
				"%s keeps its models", kept)
		}
	}

	up()

	text := func(query string) sql.NullString {
		t.Helper()

		var v sql.NullString
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&v), query)

		return v
	}

	assert.False(t, text(`SELECT provider FROM bots WHERE id = 'zen-bot'`).Valid)
	assert.Empty(t, text(`SELECT fallbacks FROM bots WHERE id = 'zen-bot'`).String,
		"fallbacks follow a primary: a Bot that lost its own model keeps none")
	assert.Equal(t, "opencode-go", text(`SELECT provider FROM bots WHERE id = 'go-bot'`).String)
	assert.Equal(t, "opencode-go/kimi-k3", text(`SELECT fallbacks FROM bots WHERE id = 'go-bot'`).String,
		"a Bot that keeps its own model keeps its fallbacks but Zen's, in their order")
	assert.JSONEq(t, `{"provider":"opencode-go","model":"glm-5.3","fallbacks":["opencode-go/kimi-k3"],"connections":null}`,
		text(`SELECT settings FROM bot_versions WHERE id = 'bv1'`).String, "a version keeps its fallbacks but Zen's")
	assert.JSONEq(t, `{"provider":"opencode-go","model":"glm-5.3","connections":null}`,
		text(`SELECT settings FROM bot_versions WHERE id = 'bv2'`).String, "and none when only Zen's were left")
	assert.False(t, text(`SELECT model FROM profile_versions WHERE id = 'pv1'`).Valid)
	assert.Empty(t, text(`SELECT fallbacks FROM profile_versions WHERE id = 'pv1'`).String)
	assert.Equal(t, "opencode-go/kimi-k3", text(`SELECT fallbacks FROM profile_versions WHERE id = 'pv2'`).String)
	assert.False(t, text(`SELECT provider FROM chats WHERE id = 'zen-chat'`).Valid)
	assert.False(t, text(`SELECT model FROM tasks WHERE id = 'zen-task'`).Valid)
	assert.Equal(t, "opencode-go/glm-5.3", text(`SELECT model FROM tasks WHERE id = 'go-task'`).String)
	assert.Zero(t, count(`SELECT count(*) FROM gateway_models WHERE name = 'only-zen'`))
	assert.Equal(t, []string{"opencode-go"}, func() []string {
		rows, err := db.QueryContext(ctx, `SELECT provider FROM gateway_model_targets WHERE model = 'zen-and-go'`)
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
	}())

	_, err := p.DownTo(ctx, version-1)
	require.NoError(t, err)
	assert.Equal(t, 1, count(`SELECT count(*) FROM providers WHERE name = 'opencode-zen' AND kind = 'opencode_zen'`),
		"Down seeds the provider again")
	assert.Equal(t, 5, count(`SELECT count(*) FROM models WHERE provider = 'opencode-zen'`))

	up()

	// The migrations after it, so the schema is the binary's whatever came after (as cleanup_migrations_test.go).
	_, err = p.Up(ctx)
	require.NoError(t, err)
	require.NoError(t, CheckSchema(ctx, db))
}
