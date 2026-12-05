package orchestration

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// zmRoleRoutingBefore mirrors zm's live role_routing row before issue #2065: planner uses an anchor with Fable 5.2
// first, reused by narrow and quick.
const zmRoleRoutingBefore = `implementer:
  broad: &opus_first
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
  narrow:
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  quick: &flash_trial
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
planner:
  broad: &fable_planner
    - {runtime: claude, provider: claude-subscription, model: claude-fable-5-2}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: agy, provider: antigravity-subscription, model: gemini-3-pro}
  narrow: *fable_planner
  quick: *fable_planner
explorer: {broad: *flash_trial, narrow: *flash_trial, quick: *flash_trial}
reviewer:
  broad: &independent
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow: *independent
  quick: *independent
`

// Scenario (issue #2065): migrating a server whose role_routing has planner: (with Fable 5.2 first and anchors)
// renames only the top-level key to architect:, keeping the chain, order and anchors identical. A server whose
// role_routing has no planner: key or no row is unchanged. Down restores planner: byte for byte.
func TestRenamePlannerToArchitectRoleRoutingMigration(t *testing.T) {
	t.Parallel()

	version := migrationVersion(t, "_rename_planner_to_architect.sql")

	t.Run("renames zm role_routing preserving chain order and anchors and down restores it", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db, p := databaseAt(t, version-1)

		_, err := db.ExecContext(ctx, `INSERT INTO role_routing (id, source) VALUES (1, ?)`, zmRoleRoutingBefore)
		require.NoError(t, err)

		_, err = p.UpTo(ctx, version)
		require.NoError(t, err)

		var got string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT source FROM role_routing WHERE id = 1`).Scan(&got))
		assert.NotContains(t, "\n"+got, "\nplanner:")
		assert.Contains(t, "\n"+got, "\narchitect:")
		assert.Equal(t, strings.Replace(zmRoleRoutingBefore, "\nplanner:", "\narchitect:", 1), got)

		// Check parsed chains for all three kinds: Fable 5.2 first, exact order preserved through anchors.
		q := store.New(db)
		want := []profilestore.RoleEntry{
			{Runtime: "claude", Provider: "claude-subscription", Model: "claude-fable-5-2"},
			{Runtime: "claude", Provider: "claude-subscription", Model: "claude-opus-5-5"},
			{Runtime: "agy", Provider: "antigravity-subscription", Model: "gemini-3-pro"},
		}
		for _, kind := range []string{"broad", "narrow", "quick"} {
			chain, err := profilestore.RoleChainTx(ctx, q, "architect", kind)
			require.NoError(t, err)
			assert.Equal(t, want, chain, "architect/%s chain preserved", kind)

			oldChain, err := profilestore.RoleChainTx(ctx, q, "planner", kind)
			require.NoError(t, err)
			assert.Empty(t, oldChain, "planner/%s removed", kind)
		}

		// Down restores the original role_routing row verbatim.
		_, err = p.DownTo(ctx, version-1)
		require.NoError(t, err)

		var restored string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT source FROM role_routing WHERE id = 1`).Scan(&restored))
		assert.Equal(t, zmRoleRoutingBefore, restored)
	})

	t.Run("planner on line 1 is also renamed and restored", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db, p := databaseAt(t, version-1)

		firstLine := "planner:\n  broad: &fable_planner\n" +
			"    - {runtime: claude, provider: claude-subscription, model: claude-fable-5-2}\n" +
			"  narrow: *fable_planner\n  quick: *fable_planner\n"
		_, err := db.ExecContext(ctx, `INSERT INTO role_routing (id, source) VALUES (1, ?)`, firstLine)
		require.NoError(t, err)

		_, err = p.UpTo(ctx, version)
		require.NoError(t, err)

		var got string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT source FROM role_routing WHERE id = 1`).Scan(&got))
		assert.True(t, strings.HasPrefix(got, "architect:\n"))
		assert.NotContains(t, "\n"+got, "\nplanner:")

		_, err = p.DownTo(ctx, version-1)
		require.NoError(t, err)

		var restored string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT source FROM role_routing WHERE id = 1`).Scan(&restored))
		assert.Equal(t, firstLine, restored)
	})

	t.Run("row without planner key is unchanged", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db, p := databaseAt(t, version-1)

		already := strings.Replace(zmRoleRoutingBefore, "\nplanner:", "\narchitect:", 1)
		_, err := db.ExecContext(ctx, `INSERT INTO role_routing (id, source) VALUES (1, ?)`, already)
		require.NoError(t, err)

		_, err = p.UpTo(ctx, version)
		require.NoError(t, err)

		var got string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT source FROM role_routing WHERE id = 1`).Scan(&got))
		assert.Equal(t, already, got)
	})

	t.Run("database without role_routing row stays empty", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db, p := databaseAt(t, version-1)

		_, err := p.UpTo(ctx, version)
		require.NoError(t, err)

		var count int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM role_routing`).Scan(&count))
		assert.Zero(t, count)
	})
}

// Scenario (issue #2065): migrating a server with a planner profile (multiple versions), memory, Bot worker allow-list,
// a queued planner Task and an older finished planner Task renames the profile and preserves its version history,
// places the queued Task as architect on architect's chain, keeps the finished Task readable, and Down reverses it.
func TestRenamePlannerProfileKeepsHistoryAndPlacesQueuedTask(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_rename_planner_to_architect.sql")
	db, p := databaseAt(t, version-1)

	v1Source := "name: planner\ndescription: Old description.\npreset: report\n"
	v2Source := "name: planner\ndescription: New description.\npreset: report\n"

	// Seed pre-migration state: planner profile with 2 versions, role_routing with Fable 5.2 first,
	// memories, memory_notes, a Bot with workers list, an open Run with a queued Task, and a finished Run + Task.
	stmts := []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO models (provider, name) VALUES ('claude-subscription', 'claude-fable-5-2')`, nil},
		{`INSERT INTO role_routing (id, source) VALUES (1, ?)`, []any{zmRoleRoutingBefore}},
		{
			`INSERT INTO profiles (name, current_version_id, created_at, updated_at)
			 VALUES ('planner', 'pfv_plan_2', 100, 200)`,
			nil,
		},
		{
			`INSERT INTO profile_versions (id, profile, version, source, digest, description, runtime, preset, created_at)
			 VALUES ('pfv_plan_1', 'planner', 1, ?, 'd1', 'Old description.', '@role', 'report', 100),
			        ('pfv_plan_2', 'planner', 2, ?, 'd2', 'New description.', '@role', 'report', 200)`,
			[]any{v1Source, v2Source},
		},
		{
			`INSERT INTO memories (kind, name, memory, updated_at)
			 VALUES ('agent', 'planner', 'Compare three references.', 200)`,
			nil,
		},
		{
			`INSERT INTO memory_notes (kind, name, path, text, updated_at)
			 VALUES ('agent', 'planner', 'notes.md', 'Keep it simple.', 200)`,
			nil,
		},
		{`UPDATE bots SET workers = 'implementer,planner,reviewer' WHERE id = 'bot_mainaaaaaaaaaaaaaaaaaaaaaa'`, nil},
		{
			`INSERT INTO bot_versions (id, bot_id, version, settings, source, saved_by, created_at)
			 VALUES ('btv_plan_1', 'bot_mainaaaaaaaaaaaaaaaaaaaaaa', 1,
			         '{"name":"coordinator","workers":{"limited":true,"names":["implementer","planner","reviewer"]}}',
			         'save', 'owner', 100)`,
			nil,
		},
		{
			`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
			 VALUES ('run_open', 'Design sync', 'open', 'owner', 100, 100)`,
			nil,
		},
		{
			`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at, finished_at)
			 VALUES ('run_done', 'Old design', 'finished', 'owner', 50, 80, 80)`,
			nil,
		},
		{
			`INSERT INTO tasks (id, run_id, position, profile, spec, status, kind, created_at, updated_at)
			 VALUES ('tsk_queued', 'run_open', 1, 'planner', 'Design the new module', 'ready', 'broad', 100, 100)`,
			nil,
		},
		{
			`INSERT INTO tasks (id, run_id, position, profile, spec, status, kind, result, created_at, updated_at, finished_at)
			 VALUES ('tsk_done', 'run_done', 1, 'planner', 'Old architecture', 'succeeded', 'broad', 'done', 50, 80, 80)`,
			nil,
		},
		{
			`INSERT INTO conversations (id, task_id, node_id, runtime, account_ref, worktree, status, created_at, updated_at)
			 VALUES ('cnv_done', 'tsk_done', 'nod_old', 'claude', 'gateway', '/wt', 'open', 50, 80)`,
			nil,
		},
		{
			`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, profile_version_id, created_at, updated_at, settled_at)
			 VALUES ('dsp_done', 'tsk_done', 'cnv_done', 'nod_old', 'succeeded', 'pfv_plan_1', 50, 80, 80)`,
			nil,
		},
	}
	for _, st := range stmts {
		_, err := db.ExecContext(ctx, st.query, st.args...)
		require.NoError(t, err, st.query)
	}

	// Migrate to latest so the current Service can operate on the database.
	_, err := p.Up(ctx)
	require.NoError(t, err)

	clock := &fakeClock{now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	svc := New(db, clock, platform.NewID)
	w := &world{t: t, s: svc, db: db, clock: clock}

	// 1. Profile renamed to architect, version history preserved, YAML name updated, restore works.
	profiles, err := svc.Profiles().ListProfiles(ctx)
	require.NoError(t, err)
	var names []string
	for _, pr := range profiles {
		names = append(names, pr.Name)
	}
	assert.Contains(t, names, "architect")
	assert.NotContains(t, names, "planner")

	versions, err := svc.Profiles().ListProfileVersions(ctx, "architect")
	require.NoError(t, err)
	require.Len(t, versions, 2)
	assert.Equal(t, 2, versions[0].Version)
	assert.Equal(t, "pfv_plan_2", versions[0].VersionID)
	assert.Contains(t, versions[0].Source, "name: architect\n")
	assert.NotContains(t, versions[0].Source, "name: planner")
	assert.Equal(t, 1, versions[1].Version)
	assert.Equal(t, "pfv_plan_1", versions[1].VersionID)
	assert.Contains(t, versions[1].Source, "name: architect\n")

	// Applying the migrated current source again is a no-op (no spurious v3).
	_, created, err := svc.Profiles().ApplyProfile(ctx, "architect", versions[0].Source)
	require.NoError(t, err)
	assert.False(t, created)

	// Restoring an older migrated version succeeds.
	restored, created, err := svc.RestoreProfileVersion(ctx, "", "architect", "pfv_plan_1")
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, 3, restored.Version)
	assert.Equal(t, "Old description.", restored.Description)

	// 2. Memory and notes moved with the profile.
	mem, err := svc.Memories().AgentMemory(ctx, "architect")
	require.NoError(t, err)
	assert.Equal(t, "Compare three references.", mem.Text)
	note, err := svc.Memories().ReadNote(ctx, memorystore.AgentDir("architect"), "/memories/notes.md")
	require.NoError(t, err)
	assert.Equal(t, "Keep it simple.", note.Text)

	// 3. Bot workers allow-list and bot_versions moved planner -> architect.
	mainBot, err := svc.GetBot(ctx, DefaultBotID)
	require.NoError(t, err)
	assert.True(t, mainBot.Workers.Allows("architect"))
	assert.False(t, mainBot.Workers.Allows("planner"))
	var bvSettings string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT settings FROM bot_versions WHERE id = 'btv_plan_1'`).
		Scan(&bvSettings))
	assert.Contains(t, bvSettings, `"architect"`)
	assert.NotContains(t, bvSettings, `"planner"`)

	// 4. Queued planner Task is now architect and is placed by the scheduler on Fable 5.2 first.
	w.addNode("node-arch", 4, "claude")
	w.gatewayAccount("claude")

	res, err := svc.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, res.Created, 1, "queued planner Task must be placed as architect")

	queuedTask, err := svc.GetTask(ctx, "tsk_queued")
	require.NoError(t, err)
	assert.Equal(t, "architect", queuedTask.Profile)
	dsp, err := svc.LatestDispatch(ctx, "tsk_queued")
	require.NoError(t, err)
	assert.Equal(t, "claude-subscription/claude-fable-5-2", dsp.Model)
	assert.Equal(t, "xhigh", dsp.Effort, "the architect's default (issue #2155)")

	// 5. Old finished Task stays readable with its Dispatch.
	doneTask, err := svc.GetTask(ctx, "tsk_done")
	require.NoError(t, err)
	assert.Equal(t, TaskSucceeded, doneTask.Status)
	doneDsp, err := svc.LatestDispatch(ctx, "tsk_done")
	require.NoError(t, err)
	assert.Equal(t, "dsp_done", doneDsp.ID)

	// 6. Down restores profiles, profile_versions, tasks, memories, bots.workers and role_routing.
	_, err = p.DownTo(ctx, version-1)
	require.NoError(t, err)

	var profileName, pvProfile, pvSource, taskProfile, workers string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM profiles WHERE name = 'planner'`).Scan(&profileName))
	assert.Equal(t, "planner", profileName)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT profile, source FROM profile_versions WHERE id = 'pfv_plan_1'`).
		Scan(&pvProfile, &pvSource))
	assert.Equal(t, "planner", pvProfile)
	assert.Equal(t, v1Source, pvSource)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT profile FROM tasks WHERE id = 'tsk_queued'`).Scan(&taskProfile))
	assert.Equal(t, "planner", taskProfile)
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT workers FROM bots WHERE id = 'bot_mainaaaaaaaaaaaaaaaaaaaaaa'`).Scan(&workers))
	assert.Equal(t, "implementer,planner,reviewer", workers)
	archErr := db.QueryRowContext(ctx, `SELECT name FROM profiles WHERE name = 'architect'`).Scan(&profileName)
	assert.ErrorIs(t, archErr, sql.ErrNoRows)
}

// Scenario (issue #2065): callers still passing "planner" to CreateTasks, GetProfile or ApplyRoleRouting receive a
// clear error naming "architect" (no silent alias).
func TestPlannerCallersGetClearErrorNamingArchitect(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	ctx := t.Context()

	_, err := w.s.CreateTasks(ctx, w.run.ID, []NewTask{{Ref: "old", Profile: "planner", Spec: "design"}})
	require.ErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "architect")

	_, err = w.s.Profiles().GetProfile(ctx, "planner")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "architect")

	err = w.s.Profiles().ApplyRoleRouting(ctx, zmRoleRoutingBefore)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "architect")

	_, _, err = w.s.Profiles().ApplyProfile(ctx, "planner", "name: planner\ndescription: Old role.\n")
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "architect")
}

// Scenario (PR #2075 review round 1, P1): restoring a migrated profile version by its old name "planner"
// returns a clear error naming "architect" (no alias), while restoring it under "architect" succeeds.
func TestReview2065Upgrade(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_rename_planner_to_architect.sql")
	db, p := databaseAt(t, version-1)

	v1Source := "name: planner\ndescription: Old description.\npreset: report\n"
	for _, st := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO role_routing (id, source) VALUES (1, ?)`, []any{zmRoleRoutingBefore}},
		{
			`INSERT INTO profiles (name, current_version_id, created_at, updated_at)
			 VALUES ('planner', 'pfv_plan_1', 100, 100)`,
			nil,
		},
		{
			`INSERT INTO profile_versions (id, profile, version, source, digest, description, runtime, preset, created_at)
			 VALUES ('pfv_plan_1', 'planner', 1, ?, 'd1', 'Old description.', '@role', 'report', 100)`,
			[]any{v1Source},
		},
	} {
		_, err := db.ExecContext(ctx, st.query, st.args...)
		require.NoError(t, err, st.query)
	}

	_, err := p.Up(ctx)
	require.NoError(t, err)

	svc := New(db, &fakeClock{now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}, platform.NewID)

	// Calling Restore with the old profile name must error naming architect.
	_, _, err = svc.RestoreProfileVersion(ctx, "", "planner", "pfv_plan_1")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "architect")

	// Calling Restore with the renamed profile name succeeds on the preserved version ID.
	restored, created, err := svc.RestoreProfileVersion(ctx, "", "architect", "pfv_plan_1")
	require.NoError(t, err)
	assert.False(t, created, "restoring the current migrated version is idempotent")
	assert.Equal(t, "architect", restored.Name)
}

// Scenario (PR #2075 review round 1, P1): re-applying the old "planner" profile YAML with a pinned runtime
// (e.g. runtime: claude) must still be refused with a clear error naming "architect", and creating a Task
// with profile "planner" must never succeed.
func TestReview2065OldNameWithPinnedRuntime(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	ctx := t.Context()

	pinnedYAML := "name: planner\ndescription: Old pinned planner.\nruntime: claude\n"
	_, created, err := w.s.Profiles().ApplyProfile(ctx, "planner", pinnedYAML)
	require.ErrorIs(t, err, ErrInvalid)
	assert.False(t, created)
	assert.Contains(t, err.Error(), "architect")

	_, created, err = w.s.Profiles().ApplyProfile(ctx, "", pinnedYAML)
	require.ErrorIs(t, err, ErrInvalid)
	assert.False(t, created)
	assert.Contains(t, err.Error(), "architect")

	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{Ref: "old", Profile: "planner", Spec: "design"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architect")

	restricted := Bot{Name: "restricted", Workers: AllowList{Limited: true, Names: []string{"implementer"}}}
	err = restricted.MayGive("planner")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architect")
}

// Scenario (PR #2075 review round 1, P2): if a server already had a custom "architect" profile before
// migration 00256, Up must not collide with it or hijack planner Tasks onto it, and Down must only rename
// profiles and tasks that Up actually migrated.
func TestReview2065DownOnlyRenamesMigratedProfiles(t *testing.T) {
	t.Parallel()

	version := migrationVersion(t, "_rename_planner_to_architect.sql")

	t.Run("custom architect without planner stays architect after Up and Down", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db, p := databaseAt(t, version-1)

		customSrc := "name: architect\ndescription: Custom architect.\nruntime: claude\n"
		for _, st := range []struct {
			query string
			args  []any
		}{
			{
				`INSERT INTO profiles (name, current_version_id, created_at, updated_at)
				 VALUES ('architect', 'pfv_custom_1', 100, 100)`,
				nil,
			},
			{
				`INSERT INTO profile_versions (id, profile, version, source, digest, description, runtime, preset, created_at)
				 VALUES ('pfv_custom_1', 'architect', 1, ?, 'dc', 'Custom architect.', 'claude', 'full', 100)`,
				[]any{customSrc},
			},
			{
				`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
				 VALUES ('run_custom', 'Custom', 'open', 'owner', 100, 100)`,
				nil,
			},
			{
				`INSERT INTO tasks (id, run_id, position, profile, spec, status, kind, created_at, updated_at)
				 VALUES ('tsk_custom', 'run_custom', 1, 'architect', 'Custom task', 'ready', 'broad', 100, 100)`,
				nil,
			},
		} {
			_, err := db.ExecContext(ctx, st.query, st.args...)
			require.NoError(t, err, st.query)
		}

		_, err := p.UpTo(ctx, version)
		require.NoError(t, err)
		_, err = p.DownTo(ctx, version-1)
		require.NoError(t, err)

		var name, pvProfile, pvSource, taskProfile string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM profiles WHERE name = 'architect'`).Scan(&name))
		assert.Equal(t, "architect", name)
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT profile, source FROM profile_versions WHERE id = 'pfv_custom_1'`).Scan(&pvProfile, &pvSource))
		assert.Equal(t, "architect", pvProfile)
		assert.Equal(t, customSrc, pvSource)
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT profile FROM tasks WHERE id = 'tsk_custom'`).Scan(&taskProfile))
		assert.Equal(t, "architect", taskProfile)
	})

	t.Run("custom architect alongside planner does not hijack planner tasks", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db, p := databaseAt(t, version-1)

		customSrc := "name: architect\ndescription: Custom architect.\nruntime: claude\n"
		plannerSrc := "name: planner\ndescription: Old planner.\npreset: report\n"
		for _, st := range []struct {
			query string
			args  []any
		}{
			{
				`INSERT INTO profiles (name, current_version_id, created_at, updated_at)
				 VALUES ('architect', 'pfv_custom_1', 100, 100), ('planner', 'pfv_plan_1', 100, 100)`,
				nil,
			},
			{
				`INSERT INTO profile_versions (id, profile, version, source, digest, description, runtime, preset, created_at)
				 VALUES ('pfv_custom_1', 'architect', 1, ?, 'dc', 'Custom architect.', 'claude', 'full', 100),
				        ('pfv_plan_1', 'planner', 1, ?, 'dp', 'Old planner.', '@role', 'report', 100)`,
				[]any{customSrc, plannerSrc},
			},
			{
				`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
				 VALUES ('run_both', 'Both', 'open', 'owner', 100, 100)`,
				nil,
			},
			{
				`INSERT INTO tasks (id, run_id, position, profile, spec, status, kind, created_at, updated_at)
				 VALUES ('tsk_plan_col', 'run_both', 1, 'planner', 'Planner task', 'ready', 'broad', 100, 100)`,
				nil,
			},
		} {
			_, err := db.ExecContext(ctx, st.query, st.args...)
			require.NoError(t, err, st.query)
		}

		_, err := p.UpTo(ctx, version)
		require.NoError(t, err)

		var taskProfile string
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT profile FROM tasks WHERE id = 'tsk_plan_col'`).Scan(&taskProfile))
		assert.Equal(t, "planner", taskProfile, "planner task must not be hijacked onto custom architect")

		_, err = p.DownTo(ctx, version-1)
		require.NoError(t, err)

		var customName string
		require.NoError(t, db.QueryRowContext(ctx,
			`SELECT name FROM profiles WHERE name = 'architect'`).Scan(&customName))
		assert.Equal(t, "architect", customName)
	})
}

// Scenario (PR #2075 review round 4, P1): a Task created under `architect` after Up must go back to `planner`
// with the migrated profile on Down, or it would point at a profile that no longer exists.
func TestReview2065DownRenamesTasksCreatedAfterUp(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_rename_planner_to_architect.sql")
	db, p := databaseAt(t, version-1)

	for _, q := range []string{
		`INSERT INTO profiles (name, current_version_id, created_at, updated_at) VALUES ('planner', 'pfv_p1', 100, 100)`,
		`INSERT INTO profile_versions (id, profile, version, source, digest, description, runtime, preset, created_at)
		 VALUES ('pfv_p1', 'planner', 1, 'name: planner' || char(10), 'd', 'Planner.', 'claude', 'report', 100)`,
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		 VALUES ('run_a', 'A', 'open', 'owner', 100, 100)`,
	} {
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}

	_, err := p.UpTo(ctx, version)
	require.NoError(t, err)

	_, err = db.ExecContext(ctx,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, kind, created_at, updated_at)
		 VALUES ('tsk_after_up', 'run_a', 1, 'architect', 'Design', 'ready', 'broad', 200, 200)`)
	require.NoError(t, err)

	_, err = p.DownTo(ctx, version-1)
	require.NoError(t, err)

	var profile string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT profile FROM tasks WHERE id = 'tsk_after_up'`).Scan(&profile))
	assert.Equal(t, "planner", profile)
}

// Scenario (issue #2097): if the owner hard-deleted a custom "architect" profile before migration 00256 Up while
// "planner" still existed, 00256 is immutable once merged and its Down would mislabel that deleted profile's
// historical rows as "planner". The documented pre-/post-Down SQL in docs/role-routing.md preserves the deleted
// custom architect's historical memories, memory_notes, setup_changes, bot_versions, bots.workers and tasks while
// still returning migrated planner rows and post-Up architect rows to "planner".
func TestDownManualStepPreservesDeletedCustomArchitectHistory(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_rename_planner_to_architect.sql")
	db, p := databaseAt(t, version-1)

	const upgradeTS = 500

	// Seed pre-migration state: planner profile exists, custom architect was hard-deleted (no profiles row),
	// leaving historical architect rows with timestamps < upgradeTS.
	seed := []string{
		`INSERT INTO profiles (name, current_version_id, created_at, updated_at) VALUES ('planner', 'pfv_p1', 100, 100)`,
		`INSERT INTO profile_versions (id, profile, version, source, digest, description, runtime, preset, created_at)
		 VALUES ('pfv_p1', 'planner', 1, 'name: planner' || char(10), 'd', 'Planner.', 'claude', 'report', 100)`,
		`INSERT INTO chats (id, title, created_at, updated_at)
		 VALUES ('cht_hist', 'Setup', 100, 100)`,
		`INSERT INTO memories (kind, name, memory, updated_at)
		 VALUES ('agent', 'architect', 'Custom architect memory before delete.', 150)`,
		`INSERT INTO memory_notes (kind, name, path, text, updated_at)
		 VALUES ('agent', 'architect', 'custom.md', 'Custom architect note.', 150)`,
		`INSERT INTO setup_changes (id, chat_id, kind, name, action, before, after, created_at)
		 VALUES ('sc_custom_arch', 'cht_hist', 'profile', 'architect', 'removed', 'pfv_old_arch', '', 160)`,
		`UPDATE bots SET workers = 'implementer,architect', updated_at = 160 WHERE id = 'bot_mainaaaaaaaaaaaaaaaaaaaaaa'`,
		`INSERT INTO bot_versions (id, bot_id, version, settings, source, saved_by, created_at)
		 VALUES ('btv_custom_arch', 'bot_mainaaaaaaaaaaaaaaaaaaaaaa', 1,
		         '{"name":"coordinator","workers":{"limited":true,"names":["implementer","architect"]}}',
		         'save', 'owner', 160)`,
		`INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
		 VALUES ('run_hist', 'History', 'open', 'owner', 100, 100)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, kind, created_at, updated_at)
		 VALUES ('tsk_custom_arch', 'run_hist', 1, 'architect', 'Old custom architect task', 'succeeded', 'broad', 150, 160),
		        ('tsk_planner_pre', 'run_hist', 2, 'planner', 'Pre-up planner task', 'ready', 'broad', 170, 170)`,
	}
	for _, q := range seed {
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}

	_, err := p.UpTo(ctx, version)
	require.NoError(t, err)

	// Post-Up rows created under the migrated architect profile (timestamps >= upgradeTS).
	postUp := []string{
		`INSERT INTO memory_notes (kind, name, path, text, updated_at)
		 VALUES ('agent', 'architect', 'post_up.md', 'Created after Up.', 600)`,
		`INSERT INTO setup_changes (id, chat_id, kind, name, action, before, after, created_at)
		 VALUES ('sc_post_up', 'cht_hist', 'profile', 'architect', 'changed', 'pfv_p1', 'pfv_p2', 600)`,
		`INSERT INTO bot_versions (id, bot_id, version, settings, source, saved_by, created_at)
		 VALUES ('btv_post_up', 'bot_mainaaaaaaaaaaaaaaaaaaaaaa', 2,
		         '{"name":"coordinator","workers":{"limited":true,"names":["implementer","architect"]}}',
		         'save', 'owner', 600)`,
		`INSERT INTO tasks (id, run_id, position, profile, spec, status, kind, created_at, updated_at)
		 VALUES ('tsk_post_up', 'run_hist', 3, 'architect', 'Created after Up', 'ready', 'broad', 600, 600)`,
	}
	for _, q := range postUp {
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}

	// Step 1 (docs/role-routing.md): capture deleted custom architect history before Down.
	preDown := []struct {
		query string
		args  []any
	}{
		{`CREATE TABLE rollback_00256_custom_architect (
		      kind TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY (kind, id)
		  ) STRICT`, nil},
		{`INSERT INTO rollback_00256_custom_architect (kind, id)
		  SELECT 'memory', 'agent' FROM memories
		  WHERE kind = 'agent' AND name = 'architect' AND updated_at < ?
		    AND NOT EXISTS (
		        SELECT 1 FROM planner_to_architect_migration WHERE kind = 'memory' AND id = 'agent'
		    )`, []any{upgradeTS}},
		{`INSERT INTO rollback_00256_custom_architect (kind, id)
		  SELECT 'memory_note', path FROM memory_notes
		  WHERE kind = 'agent' AND name = 'architect' AND updated_at < ?
		    AND path NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'memory_note')`, []any{upgradeTS}},
		{`INSERT INTO rollback_00256_custom_architect (kind, id)
		  SELECT 'setup_change', id FROM setup_changes
		  WHERE kind = 'profile' AND name = 'architect' AND created_at < ?
		    AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'setup_change')`, []any{upgradeTS}},
		{`INSERT INTO rollback_00256_custom_architect (kind, id)
		  SELECT 'bot_version', id FROM bot_versions
		  WHERE created_at < ?
		    AND json_type(settings, '$.workers.names') = 'array'
		    AND EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'architect')
		    AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'bot_version')`, []any{upgradeTS}},
		{`INSERT INTO rollback_00256_custom_architect (kind, id)
		  SELECT 'bot_workers', id FROM bots
		  WHERE updated_at < ?
		    AND workers IS NOT NULL
		    AND instr(',' || workers || ',', ',architect,') > 0
		    AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'bot_workers')`, []any{upgradeTS}},
		{`INSERT INTO rollback_00256_custom_architect (kind, id)
		  SELECT 'task', id FROM tasks
		  WHERE profile = 'architect' AND created_at < ?
		    AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'task')`, []any{upgradeTS}},
	}
	for _, st := range preDown {
		_, err := db.ExecContext(ctx, st.query, st.args...)
		require.NoError(t, err, st.query)
	}

	// Step 2: run Down past 00256.
	_, err = p.DownTo(ctx, version-1)
	require.NoError(t, err)

	// Confirm the 00256 Down behavior reproduced before restore: historical rows were mislabeled as planner.
	var mislabeledSC string
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT name FROM setup_changes WHERE id = 'sc_custom_arch'`).Scan(&mislabeledSC))
	assert.Equal(t, "planner", mislabeledSC)

	// Step 3 (docs/role-routing.md): restore recorded custom architect history and drop helper table.
	postDown := []string{
		`UPDATE memories SET name = 'architect'
		 WHERE kind = 'agent' AND name = 'planner'
		   AND EXISTS (SELECT 1 FROM rollback_00256_custom_architect WHERE kind = 'memory' AND id = 'agent')
		   AND NOT EXISTS (SELECT 1 FROM memories WHERE kind = 'agent' AND name = 'architect')`,
		`UPDATE memory_notes SET name = 'architect'
		 WHERE kind = 'agent' AND name = 'planner'
		   AND path IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'memory_note')
		   AND NOT EXISTS (
		       SELECT 1 FROM memory_notes m2
		       WHERE m2.kind = 'agent' AND m2.name = 'architect' AND m2.path = memory_notes.path
		   )`,
		`UPDATE setup_changes SET name = 'architect'
		 WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'setup_change')`,
		`UPDATE bot_versions
		 SET settings = json_set(settings, '$.workers.names', json((
		     SELECT json_group_array(CASE WHEN value = 'planner' THEN 'architect' ELSE value END)
		     FROM (SELECT value FROM json_each(bot_versions.settings, '$.workers.names') ORDER BY key)
		 )))
		 WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'bot_version')
		   AND json_type(settings, '$.workers.names') = 'array'
		   AND EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'planner')
		   AND NOT EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'architect')`,
		`UPDATE bots
		 SET workers = substr(
		     replace(',' || workers || ',', ',planner,', ',architect,'),
		     2,
		     length(replace(',' || workers || ',', ',planner,', ',architect,')) - 2
		 )
		 WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'bot_workers')
		   AND workers IS NOT NULL
		   AND instr(',' || workers || ',', ',planner,') > 0
		   AND instr(',' || workers || ',', ',architect,') = 0`,
		`UPDATE tasks SET profile = 'architect'
		 WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'task')`,
		`DROP TABLE rollback_00256_custom_architect`,
	}
	for _, q := range postDown {
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}

	// Verify deleted custom architect history is preserved as architect.
	var memName, noteName, scName, bvSettings, botWorkers, taskProf string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM memories WHERE kind = 'agent'`).Scan(&memName))
	assert.Equal(t, "architect", memName)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM memory_notes WHERE path = 'custom.md'`).Scan(&noteName))
	assert.Equal(t, "architect", noteName)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM setup_changes WHERE id = 'sc_custom_arch'`).Scan(&scName))
	assert.Equal(t, "architect", scName)
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT settings FROM bot_versions WHERE id = 'btv_custom_arch'`).Scan(&bvSettings))
	assert.Contains(t, bvSettings, `"architect"`)
	assert.NotContains(t, bvSettings, `"planner"`)
	require.NoError(t, db.QueryRowContext(ctx,
		`SELECT workers FROM bots WHERE id = 'bot_mainaaaaaaaaaaaaaaaaaaaaaa'`).Scan(&botWorkers))
	assert.Equal(t, "implementer,architect", botWorkers)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT profile FROM tasks WHERE id = 'tsk_custom_arch'`).Scan(&taskProf))
	assert.Equal(t, "architect", taskProf)

	// Verify migrated planner profile and post-Up rows returned to planner.
	var profileName, postNote, postSC, postBV, preTask, postTask string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM profiles WHERE name = 'planner'`).Scan(&profileName))
	assert.Equal(t, "planner", profileName)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM memory_notes WHERE path = 'post_up.md'`).Scan(&postNote))
	assert.Equal(t, "planner", postNote)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT name FROM setup_changes WHERE id = 'sc_post_up'`).Scan(&postSC))
	assert.Equal(t, "planner", postSC)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT settings FROM bot_versions WHERE id = 'btv_post_up'`).Scan(&postBV))
	assert.Contains(t, postBV, `"planner"`)
	assert.NotContains(t, postBV, `"architect"`)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT profile FROM tasks WHERE id = 'tsk_planner_pre'`).Scan(&preTask))
	assert.Equal(t, "planner", preTask)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT profile FROM tasks WHERE id = 'tsk_post_up'`).Scan(&postTask))
	assert.Equal(t, "planner", postTask)
}
