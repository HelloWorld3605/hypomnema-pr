package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// zenAgents is a control plane on main's schema, before Zen is removed, with a profile and a Bot on Zen's kimi-k3
// with Go's glm-5.3 as their fallback, as main's API saved them (review of PR #1712, round 1). This code knows no Zen
// any more, so the profile is saved on Go's kimi-k3 and then moved to Zen's in the database, and the Bot and its
// version are written in SQL (issue #2176: this code reads a Bot's columns added after that schema). up migrates to
// the latest schema, which this code runs on.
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

	// The Bot is written as main's API wrote it on that schema, in SQL as the other migration tests seed what an
	// older schema held (removed_bots_test.go, departments_test.go): this code reads columns added after it. Its
	// fallbacks are stored joined by commas, as insertBot stores them (bots.go), and its version's settings as
	// botSettings' JSON (setupchanges.go).
	const botID, botVer = "bot_zen", "bov_zen"

	for _, stmt := range []string{
		`UPDATE profile_versions SET provider = 'opencode-zen',
		 source = replace(source, 'provider: opencode-go', 'provider: opencode-zen') WHERE profile = 'zen-profile'`,
		`INSERT INTO bots (id, name, provider, model, fallbacks, created_at, updated_at)
		 VALUES ('` + botID + `', 'Zen', 'opencode-zen', 'kimi-k3', 'opencode-go/glm-5.3', 1, 1)`,
		`INSERT INTO bot_versions (id, bot_id, version, settings, source, saved_by, created_at)
		 VALUES ('` + botVer + `', '` + botID + `', 1, '{"provider":"opencode-zen","model":"kimi-k3",` +
			`"fallbacks":["opencode-go/glm-5.3"],"connections":{"limited":false},"workers":{"limited":false}}',
		 'save', 'owner', 1)`,
	} {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	return zenAgents{
		s: s, version: profile.VersionID, bot: Bot{ID: botID}, botVer: botVer,
		up: func() {
			t.Helper()

			_, err := p.Up(ctx)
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

// zenProfiles saves each source through the API on main's schema, as main saved it, moves what it names to Zen with
// each statement (the API of this code knows no Zen), and returns the control plane, the migration and each
// profile's first version by its name.
func zenProfiles(
	t *testing.T, sources map[string]string, moves ...string,
) (s *Service, up func(), first map[string]string) {
	t.Helper()

	ctx := t.Context()
	version := migrationVersion(t, "_remove_opencode_zen_provider.sql")
	db, p := databaseAt(t, version-1)
	s = New(db, platform.SystemClock{}, platform.NewID)
	first = map[string]string{}

	for name, source := range sources {
		profile, _, err := s.Profiles().ApplyProfile(ctx, "", source)
		require.NoError(t, err, name)

		first[name] = profile.VersionID

		// A later version, so restoring the first makes a version of its own.
		_, _, err = s.Profiles().ApplyProfile(ctx, "",
			"name: "+name+"\ndescription: later\nruntime: omp\nmodel: {provider: opencode-go, name: glm-5.3}\n")
		require.NoError(t, err, name)
	}

	for _, stmt := range moves {
		_, err := db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	return s, func() {
		t.Helper()

		_, err := p.Up(ctx)
		require.NoError(t, err)
	}, first
}

// zenProvider moves the first versions' own model to Zen, in their columns and their YAML.
const zenProvider = `UPDATE profile_versions SET provider = 'opencode-zen',
	source = replace(source, 'provider: opencode-go', 'provider: opencode-zen') WHERE version = 1`

// Scenario (review of PR #1712, round 2, P1): a profile version on a Zen model with effort high, then a later
// version. Once Zen is gone, restoring the first keeps its effort: the migration kept it, so the YAML restored keeps
// model: {effort: high}, the shape the profile builder writes for an effort without a model.
func TestARestoredZenProfileVersionKeepsItsEffort(t *testing.T) {
	t.Parallel()

	s, up, first := zenProfiles(t, map[string]string{
		"zen-effort": "name: zen-effort\ndescription: d\nruntime: omp\n" +
			"model: {provider: opencode-go, name: kimi-k3, effort: high}\n",
	}, zenProvider)
	up()

	restored, _, err := s.RestoreProfileVersion(t.Context(), "", "zen-effort", first["zen-effort"])
	require.NoError(t, err)
	assert.Empty(t, restored.Model)
	assert.Equal(t, "high", restored.Effort)
}

// Scenario (review of PR #1712, round 2, P2): profile versions written by hand, each of a shape main saved and
// restored: a model of a Zen provider alone, a model and a fallback through a YAML merge, and an alias to an anchor
// inside the model taken off. Once Zen is gone, each restores, without Zen and with what else it said.
func TestHandWrittenZenProfileVersionsRestoreAfterZenWent(t *testing.T) {
	t.Parallel()

	s, up, first := zenProfiles(t, map[string]string{
		"zen-alone": "name: zen-alone\ndescription: d\nruntime: omp\nmodel: {provider: opencode-go}\n",
		"zen-merged-model": "name: zen-merged-model\ndescription: d\nruntime: omp\n" +
			"<<: {model: {provider: opencode-go, name: kimi-k3, effort: high}}\n",
		"zen-merged-fallback": "name: zen-merged-fallback\ndescription: d\nruntime: omp\n" +
			"model: {provider: opencode-go, name: kimi-k3}\n" +
			"<<: {fallbacks: [opencode-go/glm-5.3, opencode-go/minimax-m3]}\n",
		"zen-anchor": "name: zen-anchor\nruntime: omp\n" +
			"model: {provider: opencode-go, name: kimi-k3, effort: &e high}\ndescription: *e\n",
	},
		`UPDATE profile_versions SET provider = 'opencode-zen',
		 source = replace(source, 'provider: opencode-go', 'provider: opencode-zen')
		 WHERE version = 1 AND profile <> 'zen-merged-fallback'`,
		`UPDATE profile_versions SET source = replace(source, 'opencode-go/glm-5.3', 'opencode-zen/glm-5.3'),
		 fallbacks = replace(fallbacks, 'opencode-go/glm-5.3', 'opencode-zen/glm-5.3')
		 WHERE version = 1 AND profile = 'zen-merged-fallback'`,
	)
	up()

	for name, want := range map[string]struct {
		effort, description string
		fallbacks           []string
	}{
		"zen-alone":           {description: "d"},
		"zen-merged-model":    {effort: "high", description: "d"},
		"zen-merged-fallback": {description: "d", fallbacks: []string{"opencode-go/minimax-m3"}},
		"zen-anchor":          {effort: "high", description: "high"},
	} {
		restored, _, err := s.RestoreProfileVersion(t.Context(), "", name, first[name])
		require.NoError(t, err, name)

		assert.NotContains(t, restored.Source, "opencode-zen", name)
		assert.Equal(t, want.effort, restored.Effort, name)
		assert.Equal(t, want.description, restored.Description, name)
		assert.Equal(t, want.fallbacks, restored.Fallbacks, name)
	}
}

// Scenario (review of PR #1712, round 2, P2): the main Bot took a Go Bot's Zen fallback off from its chat, before Zen
// went. Undoing that change would put back a fallback no provider serves: the undo is refused, as an undo of a model
// no longer served is, and the Bot stays as it is and saves.
func TestUndoingAChangeDoesNotBringBackAZenFallback(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, db, _ := newTestService(t)

	bot, err := s.PutBot(ctx, Bot{
		Name: "Go", AgentSpec: AgentSpec{
			Provider: "opencode-go", Model: "kimi-k3", Fallbacks: []string{"opencode-go/glm-5.3"},
		},
	})
	require.NoError(t, err)

	chat, err := s.CreateChat(ctx, "", "")
	require.NoError(t, err)

	bot.Fallbacks = nil
	_, err = s.PutBotFromChat(ctx, chat.ID, bot)
	require.NoError(t, err)

	changes, err := s.ListSetupChanges(ctx, chat.ID)
	require.NoError(t, err)
	require.NotEmpty(t, changes)

	_, err = db.ExecContext(ctx, `UPDATE setup_changes
		SET before = replace(before, 'opencode-go/glm-5.3', 'opencode-zen/glm-5.3') WHERE id = ?`,
		changes[len(changes)-1].ID)
	require.NoError(t, err)

	_, err = s.UndoSetupChange(ctx, changes[len(changes)-1].ID)
	require.Error(t, err, "the change made before cannot be put back")

	b, err := s.GetBot(ctx, bot.ID)
	require.NoError(t, err)
	assert.Empty(t, b.Fallbacks)

	_, err = s.PutBot(ctx, b)
	require.NoError(t, err, "the Bot saves as it is")
}

// Scenario (review of PR #1712, round 3, P1): a hand-written profile version on Zen whose keys are aliases, beside a
// merge that sets the same keys. A key of the map itself wins over a merged one by the key it stands for, not by its
// anchor's name (yaml.org/type/merge.html): once Zen is gone, the first restores with the instructions only its merge
// sets, and the second with the description it wrote, not the merge's.
func TestAliasKeysWinOverAMergeWhenAZenVersionRestores(t *testing.T) {
	t.Parallel()

	s, up, first := zenProfiles(t, map[string]string{
		"zen-alias-runtime": "name: zen-alias-runtime\ndescription: &instructions runtime\n*instructions : omp\n" +
			"model: {provider: opencode-go, name: kimi-k3}\n<<: {instructions: keep my instructions}\n",
		"zen-alias-description": "name: zen-alias-description\ninstructions: &d description\n*d : written\n" +
			"runtime: omp\nmodel: {provider: opencode-go, name: kimi-k3}\n<<: {description: fallback}\n",
	}, zenProvider)
	up()

	restored, _, err := s.RestoreProfileVersion(t.Context(), "", "zen-alias-runtime", first["zen-alias-runtime"])
	require.NoError(t, err)
	assert.Equal(t, "keep my instructions", restored.Instructions)
	assert.Equal(t, "runtime", restored.Description)

	restored, _, err = s.RestoreProfileVersion(t.Context(), "", "zen-alias-description",
		first["zen-alias-description"])
	require.NoError(t, err)
	assert.Equal(t, "written", restored.Description)
	assert.Equal(t, "description", restored.Instructions)
}
