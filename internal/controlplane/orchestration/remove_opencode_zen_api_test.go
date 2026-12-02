package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// zenAgents is a control plane on main's schema, before Zen is removed, with a profile and a Bot saved through the
// API on Zen's kimi-k3 with Go's glm-5.3 as their fallback, as main's API saved them (review of PR #1712, round 1).
// This code knows no Zen any more, so each is saved on Go's kimi-k3 and then moved to Zen's in the database, in its
// columns, its YAML and its Bot version alike.
type zenAgents struct {
	s       *Service
	up      func()
	version string // the profile's version id
	bot     Bot
	botVer  string // the Bot's version id
}

func newZenAgents(t *testing.T) zenAgents {
	t.Helper()

	ctx := t.Context()
	version := migrationVersion(t, "_remove_opencode_zen_provider.sql")
	db, p := databaseAt(t, version-1)
	s := New(db, platform.SystemClock{}, platform.NewID)

	profile, _, err := s.Profiles().ApplyProfile(ctx, "",
		"name: zen-profile\ndescription: d\nruntime: omp\n"+
			"model: {provider: opencode-go, name: kimi-k3}\nfallbacks: [opencode-go/glm-5.3]\n")
	require.NoError(t, err)

	bot, err := s.PutBot(ctx, Bot{
		Name: "Zen",
		AgentSpec: AgentSpec{
			Provider: "opencode-go", Model: "kimi-k3", Fallbacks: []string{"opencode-go/glm-5.3"},
		},
	})
	require.NoError(t, err)

	versions, err := s.ListBotVersions(ctx, bot.ID)
	require.NoError(t, err)
	require.NotEmpty(t, versions)

	for _, stmt := range []string{
		`UPDATE profile_versions SET provider = 'opencode-zen',
		 source = replace(source, 'provider: opencode-go', 'provider: opencode-zen') WHERE profile = 'zen-profile'`,
		`UPDATE bots SET provider = 'opencode-zen' WHERE name = 'Zen'`,
		`UPDATE bot_versions SET settings = json_set(settings, '$.provider', 'opencode-zen')
		 WHERE bot_id = (SELECT id FROM bots WHERE name = 'Zen')`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	return zenAgents{
		s: s, version: profile.VersionID, bot: bot, botVer: versions[0].ID,
		up: func() {
			t.Helper()

			_, err := p.UpTo(ctx, version)
			require.NoError(t, err)
		},
	}
}

// Scenario (review of PR #1712, round 1, P1): a profile version saved on a Zen model restores once Zen is gone. The
// YAML the page edits and restores carries what the migration did to the model: no model, and so no fallbacks.
func TestAZenProfileVersionRestoresAfterZenWent(t *testing.T) {
	t.Parallel()

	w := newZenAgents(t)
	w.up()

	shown, err := w.s.Profiles().GetProfile(t.Context(), "zen-profile")
	require.NoError(t, err)
	assert.NotContains(t, shown.Source, "opencode-zen", "the editor shows no Zen model")

	restored, _, err := w.s.RestoreProfileVersion(t.Context(), "", "zen-profile", w.version)
	require.NoError(t, err)
	assert.Empty(t, restored.Model)
	assert.Empty(t, restored.Fallbacks)

	_, _, err = w.s.Profiles().ApplyProfile(t.Context(), "", shown.Source)
	require.NoError(t, err, "the profile's YAML as the editor shows it saves again")
}

// Scenario (review of PR #1712, round 1, P1): a Bot on a Zen model with a Go fallback saves again through the API
// once Zen is gone, and one of its versions from before restores: fallbacks follow a primary (CheckFallbacksTx), so
// the migration takes them off with the primary.
func TestAZenBotSavesAndRestoresAfterZenWent(t *testing.T) {
	t.Parallel()

	w := newZenAgents(t)
	w.up()

	b, err := w.s.GetBot(t.Context(), w.bot.ID)
	require.NoError(t, err)
	assert.Empty(t, b.Model)
	assert.Empty(t, b.Fallbacks)

	b.Instructions = "Only the instructions change."
	_, err = w.s.PutBot(t.Context(), b)
	require.NoError(t, err)

	restored, err := w.s.RestoreBotVersion(t.Context(), w.bot.ID, w.botVer)
	require.NoError(t, err)
	assert.Empty(t, restored.Provider)
	assert.Empty(t, restored.Fallbacks)
}
