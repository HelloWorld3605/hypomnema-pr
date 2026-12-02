package orchestration

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
)

// Scenario: issue #1736. Going up seeds Qoder as the built-in provider qoder of kind qoder, with 9router-go's rows,
// the same the gateway falls back to (qoder.StaticModels), Sonus and Cantus last. Going down after the owner used it
// (a Bot on a Qoder model with a Qoder fallback, a chat, a Task, a gateway model whose only target is Qoder and one
// with another target) leaves each without it and the provider gone, as 00222's Down does for opencode-free.
func TestTheQoderMigrationSeedsItsProviderAndGoesBackAfterUse(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	own := migrationVersion(t, "_qoder_provider.sql")
	db, p := databaseAt(t, own-1)

	_, err := p.UpTo(ctx, own)
	require.NoError(t, err)

	var kind string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT kind FROM providers WHERE name = 'qoder'`).Scan(&kind))
	assert.Equal(t, "qoder", kind)

	var source string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT source FROM providers WHERE name = 'qoder'`).Scan(&source))

	keys := make([]string, 0, len(qoder.StaticModels))
	for _, m := range qoder.StaticModels {
		keys = append(keys, m.Key)
	}

	assert.Contains(t, strings.Join(strings.Fields(source), " "), "models: ["+strings.Join(keys, ", ")+"]")
	assert.ElementsMatch(t, keys, textColumn(t, db, `SELECT name FROM models WHERE provider = 'qoder'`))

	for _, stmt := range []string{
		`INSERT INTO bots (id, name, provider, model, instructions, fallbacks, created_at, updated_at)
		 VALUES ('bot_q', 'q', 'qoder', 'qmodel_latest', 'i', 'qoder/smodel,codex-subscription/gpt-6.2-sol', 1, 1)`,
		`INSERT INTO chats (id, title, provider, model, created_at, updated_at)
		 VALUES ('cht_q', 'c', 'qoder', 'cmodel', 1, 1)`,
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at) VALUES ('r', 'o', 'open', 'owner', 1, 1)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, model, created_at, updated_at)
		 VALUES ('a', 'r', 1, 'implement', 'a', 'ready', 'qoder/dfmodel', 1, 1)`,
		`INSERT INTO gateway_models (name, capability, source, created_at, updated_at) VALUES
		 ('only-qoder', 'chat', 's', 1, 1), ('mixed', 'chat', 's', 1, 1)`,
		`INSERT INTO gateway_model_targets (model, position, provider, upstream_model) VALUES
		 ('only-qoder', 0, 'qoder', 'qmodel'), ('mixed', 0, 'qoder', 'qmodel'), ('mixed', 1, 'opencode-go', 'glm-5.3')`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	_, err = p.Down(ctx)
	require.NoError(t, err)

	assert.Empty(t, textColumn(t, db, `SELECT name FROM providers WHERE name = 'qoder'`))
	assert.Empty(t, textColumn(t, db, `SELECT name FROM models WHERE provider = 'qoder'`))
	assert.NotEmpty(t, textColumn(t, db, `SELECT name FROM providers WHERE name = 'opencode-go'`))

	var provider, model sql.NullString

	var fallbacks string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT provider, model, fallbacks FROM bots WHERE id = 'bot_q'`).
		Scan(&provider, &model, &fallbacks))
	assert.False(t, provider.Valid || model.Valid, "the Bot runs with its default")
	assert.Equal(t, "codex-subscription/gpt-6.2-sol", fallbacks, "its other fallback stays")

	require.NoError(t, db.QueryRowContext(ctx, `SELECT provider, model FROM chats WHERE id = 'cht_q'`).
		Scan(&provider, &model))
	assert.False(t, provider.Valid || model.Valid)

	require.NoError(t, db.QueryRowContext(ctx, `SELECT model FROM tasks WHERE id = 'a'`).Scan(&model))
	assert.False(t, model.Valid, "the Task runs with its profile's model")

	assert.Equal(t, []string{"mixed:opencode-go"},
		textColumn(t, db, `SELECT model || ':' || provider FROM gateway_model_targets ORDER BY model`))
	assert.Equal(t, []string{"mixed"}, textColumn(t, db, `SELECT name FROM gateway_models ORDER BY name`))
}

// Scenario: issue #1736. A Qoder PAT is an account kept here, as an OpenCode Go key is, and the gateway serves the
// seeded provider through it; a model of it can be picked by hand (a chat, a Bot) as any subscription's, through the
// gateway. No role's default chain names it: the plan's credits are few.
func TestQoderIsPickedByHandOnly(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)

	p, err := s.Profiles().GetProvider(t.Context(), "qoder")
	require.NoError(t, err, "the migration seeds the provider")
	assert.Equal(t, profilestore.ProviderQoder, p.Kind)
	assert.Contains(t, p.Models, "smodel")
	assert.True(t, profilestore.ThroughGateway(p.Kind))
	assert.Equal(t, "qoder/qmodel_latest", profilestore.GatewayModelName(p.Kind, p.Name, "qmodel_latest"))

	a, err := s.AddTokenAccount(t.Context(), QoderRuntime, "pro", func(string) string { return "vault:x" })
	require.NoError(t, err)
	assert.Equal(t, QoderRuntime, a.Runtime)

	assert.NotContains(t, profilestore.DefaultRoleRouting, "qoder")

	routing, err := s.Profiles().RoleRouting(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, routing, "qoder")
}
