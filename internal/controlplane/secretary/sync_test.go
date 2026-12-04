package secretary

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
	"github.com/kl3inIT/hypomnema/internal/shared/workspacefs"
)

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time { return c.now }

type fakeBotFiles struct {
	files map[string]string
	err   error
}

func (f *fakeBotFiles) Ask(_ context.Context, bot string, req workspacefs.Request) (workspacefs.Result, error) {
	if f.err != nil {
		return workspacefs.Result{}, f.err
	}

	content, ok := f.files[bot+":"+req.Path]
	if !ok {
		return workspacefs.Result{
			Error: &workspacefs.Error{Code: workspacefs.CodeNotFound, Message: "not found"},
		}, nil
	}

	return workspacefs.Result{File: &workspacefs.File{Content: content}}, nil
}

func newTestService(t *testing.T) (*orchestration.Service, *fixedClock) {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "cp.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	require.NoError(t, orchestration.Migrate(t.Context(), db))

	clk := &fixedClock{now: time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)}
	svc := orchestration.New(db, clk, platform.NewID)

	return svc, clk
}

func TestSyncFreshInstallAndRestartIdempotency(t *testing.T) {
	t.Parallel()

	svc, clk := newTestService(t)
	ctx := t.Context()

	require.NotEmpty(t, strings.TrimSpace(TriagePrompt()))
	require.NotEmpty(t, strings.TrimSpace(BriefPrompt()))

	results, err := Sync(ctx, svc, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Len(t, results, 2)

	assert.Equal(t, routinestore.BuiltinCreated, results[0].Action)
	triage := results[0].Routine
	assert.Equal(t, orchestration.DefaultBotID, triage.Bot)
	assert.Equal(t, "triage", triage.Name)
	assert.Equal(t, BuiltinKeyTriage, triage.BuiltinKey)
	assert.Equal(t, routinestore.PromptHash(TriagePrompt()), triage.BuiltinPromptHash)
	assert.Equal(t, routinestore.AccessRead, triage.Access)
	assert.Equal(t, routinestore.BuiltinCheckInboxTriage, triage.BuiltinCheck)
	assert.Empty(t, triage.Script)
	assert.Equal(t, 15, triage.EveryMinutes)
	assert.Equal(t, 300*time.Second, triage.Timeout)
	assert.False(t, triage.Announce)
	assert.Equal(t, routinestore.RoutineOn, triage.State)
	assert.NotNil(t, triage.NextRunAt)

	assert.Equal(t, routinestore.BuiltinCreated, results[1].Action)
	brief := results[1].Routine
	assert.Equal(t, orchestration.DefaultBotID, brief.Bot)
	assert.Equal(t, "brief", brief.Name)
	assert.Equal(t, BuiltinKeyBrief, brief.BuiltinKey)
	assert.Equal(t, routinestore.PromptHash(BriefPrompt()), brief.BuiltinPromptHash)
	assert.Equal(t, routinestore.AccessFull, brief.Access)
	assert.Equal(t, "0 8,17 * * *", brief.Cron)
	assert.Equal(t, "Asia/Ho_Chi_Minh", brief.Timezone)
	assert.True(t, brief.Announce)
	assert.Equal(t, routinestore.RoutinePaused, brief.State)
	assert.Equal(t, "set a chat for the brief", brief.PausedReason)
	assert.Nil(t, brief.NextRunAt)

	// Restart with no changes: strictly idempotent.
	clk.now = clk.now.Add(10 * time.Minute)

	again, err := Sync(ctx, svc, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Len(t, again, 2)
	assert.Equal(t, routinestore.BuiltinUnchanged, again[0].Action)
	assert.Equal(t, triage.ID, again[0].Routine.ID)
	assert.Equal(t, triage.UpdatedAt, again[0].Routine.UpdatedAt)
	assert.Equal(t, triage.Revision, again[0].Routine.Revision)

	assert.Equal(t, routinestore.BuiltinUnchanged, again[1].Action)
	assert.Equal(t, brief.ID, again[1].Routine.ID)
	assert.Equal(t, brief.UpdatedAt, again[1].Routine.UpdatedAt)
	assert.Equal(t, brief.Revision, again[1].Routine.Revision)
}

func TestSyncAdoptsExistingSetupRoutinesAndImportsLegacyState(t *testing.T) {
	t.Parallel()

	svc, _ := newTestService(t)
	ctx := t.Context()

	chat, err := svc.CreateChat(ctx, orchestration.DefaultBotID, "owner lark")
	require.NoError(t, err)

	// Seed pre-existing setup.sh Routines (empty builtin_key, custom schedule/state/summary).
	oldTriage, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot:            orchestration.DefaultBotID,
		Name:           "triage",
		Kind:           routinestore.RoutinePrompt,
		Access:         routinestore.AccessRead,
		Prompt:         "old triage prompt",
		Script:         "new-messages.mjs",
		ScriptText:     "console.log('old');",
		EveryMinutes:   30,
		TimeoutSeconds: 420,
		Summary:        "Owner custom triage summary",
		Announce:       false,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	oldTriage, err = svc.Routines().PauseRoutine(ctx, oldTriage.ID)
	require.NoError(t, err)

	oldBrief, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot:      orchestration.DefaultBotID,
		Name:     "brief",
		Kind:     routinestore.RoutinePrompt,
		Access:   routinestore.AccessFull,
		Prompt:   "old brief prompt",
		Cron:     "0 9 * * *",
		Timezone: "UTC",
		Summary:  "Owner custom brief summary",
		ChatID:   chat.ID,
		Announce: true,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	legacyJSON := `{"sources":{"zalo:main":{"mark":"2026-12-04T07:45:00Z"}},` +
		`"carry":[{"where":"zalo:main/c1","rank":1}],"woke":"2026-12-04T07:30:00Z"}`
	files := &fakeBotFiles{files: map[string]string{
		orchestration.DefaultBotID + ":" + triageStateFile: legacyJSON,
	}}

	results, err := Sync(ctx, svc, files, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Len(t, results, 2)

	// Triage adopted in place, switched to inbox_triage, owner settings preserved.
	assert.Equal(t, routinestore.BuiltinAdopted, results[0].Action)
	triage := results[0].Routine
	assert.Equal(t, oldTriage.ID, triage.ID)
	assert.Equal(t, BuiltinKeyTriage, triage.BuiltinKey)
	assert.Equal(t, routinestore.BuiltinCheckInboxTriage, triage.BuiltinCheck)
	assert.Empty(t, triage.Script)
	assert.Empty(t, triage.ScriptText)
	assert.Equal(t, strings.TrimSpace(TriagePrompt()), triage.Prompt)
	assert.Equal(t, routinestore.PromptHash(TriagePrompt()), triage.BuiltinPromptHash)
	assert.Equal(t, 30, triage.EveryMinutes)
	assert.Equal(t, 420*time.Second, triage.Timeout)
	assert.Equal(t, routinestore.RoutinePaused, triage.State)
	assert.Equal(t, "Owner custom triage summary", triage.Summary)
	assert.Equal(t, routinestore.AccessRead, triage.Access)

	// Brief adopted in place, owner schedule/chat/state/summary preserved.
	assert.Equal(t, routinestore.BuiltinAdopted, results[1].Action)
	brief := results[1].Routine
	assert.Equal(t, oldBrief.ID, brief.ID)
	assert.Equal(t, BuiltinKeyBrief, brief.BuiltinKey)
	assert.Equal(t, strings.TrimSpace(BriefPrompt()), brief.Prompt)
	assert.Equal(t, "0 9 * * *", brief.Cron)
	assert.Equal(t, "UTC", brief.Timezone)
	assert.Equal(t, chat.ID, brief.ChatID)
	assert.Equal(t, routinestore.RoutineOn, brief.State)
	assert.Equal(t, oldBrief.NextRunAt, brief.NextRunAt)
	assert.Equal(t, "Owner custom brief summary", brief.Summary)

	// Legacy new-messages.json imported into inbox_triage_state.
	st, err := svc.Inbox().TriageState(ctx, triage.ID)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-04T07:45:00Z", st.Sources["zalo:main"].Mark)
	require.Len(t, st.Carry, 1)
	assert.Equal(t, "zalo:main/c1", st.Carry[0].Where)
	assert.Equal(t, "2026-12-04T07:30:00Z", st.Woke)
}

func TestSyncAdoptionDoesNotOverwriteExistingDBState(t *testing.T) {
	t.Parallel()

	svc, _ := newTestService(t)
	ctx := t.Context()

	oldTriage, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot:          orchestration.DefaultBotID,
		Name:         "triage",
		Kind:         routinestore.RoutinePrompt,
		Access:       routinestore.AccessRead,
		Prompt:       "old triage",
		Script:       "new-messages.mjs",
		ScriptText:   "console.log('old');",
		EveryMinutes: 15,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	require.NoError(t, svc.Inbox().SaveTriageState(ctx, oldTriage.ID, inboxstore.TriageState{
		Sources: map[string]inboxstore.TriageSourceState{"zalo:main": {Mark: "2026-12-04T08:00:00Z"}},
		Woke:    "2026-12-04T08:00:00Z",
	}))

	oldJSON := `{"sources":{"zalo:main":{"mark":"2026-12-01T00:00:00Z"}},"woke":"2026-12-01T00:00:00Z"}`
	files := &fakeBotFiles{files: map[string]string{
		orchestration.DefaultBotID + ":" + triageStateFile: oldJSON,
	}}

	_, err = Sync(ctx, svc, files, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	st, err := svc.Inbox().TriageState(ctx, oldTriage.ID)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-04T08:00:00Z", st.Sources["zalo:main"].Mark)
	assert.Equal(t, "2026-12-04T08:00:00Z", st.Woke)
}

func TestSyncReleaseUpgradeUpdatesUneditedPromptAndPreservesOwnerSettings(t *testing.T) {
	t.Parallel()

	svc, _ := newTestService(t)
	ctx := t.Context()

	v1 := DefaultSpecs(orchestration.DefaultBotID)
	v1[0].Spec.Prompt = "triage prompt v1"
	v1[1].Spec.Prompt = "brief prompt v1"

	res1, err := syncSpecs(ctx, svc, nil, slog.New(slog.DiscardHandler), v1)
	require.NoError(t, err)
	require.Equal(t, routinestore.BuiltinCreated, res1[0].Action)

	// Owner customizes schedule, summary, and pauses triage; keeps prompt unchanged.
	edited, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot:            orchestration.DefaultBotID,
		Name:           "triage",
		Kind:           routinestore.RoutinePrompt,
		Access:         routinestore.AccessRead,
		Prompt:         res1[0].Routine.Prompt,
		BuiltinCheck:   routinestore.BuiltinCheckInboxTriage,
		EveryMinutes:   25,
		TimeoutSeconds: 300,
		Summary:        "Owner edited summary",
		Announce:       false,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	edited, err = svc.Routines().PauseRoutine(ctx, edited.ID)
	require.NoError(t, err)

	// Release v2 ships a new prompt.
	v2 := DefaultSpecs(orchestration.DefaultBotID)
	v2[0].Spec.Prompt = "triage prompt v2"
	v2[1].Spec.Prompt = "brief prompt v2"

	res2, err := syncSpecs(ctx, svc, nil, slog.New(slog.DiscardHandler), v2)
	require.NoError(t, err)

	assert.Equal(t, routinestore.BuiltinUpdated, res2[0].Action)
	triage := res2[0].Routine
	assert.Equal(t, "triage prompt v2", triage.Prompt)
	assert.Equal(t, routinestore.PromptHash("triage prompt v2"), triage.BuiltinPromptHash)
	assert.Equal(t, 25, triage.EveryMinutes)
	assert.Equal(t, "Owner edited summary", triage.Summary)
	assert.Equal(t, routinestore.RoutinePaused, triage.State)
	assert.Greater(t, triage.Revision, edited.Revision)

	assert.Equal(t, routinestore.BuiltinUpdated, res2[1].Action)
	assert.Equal(t, "brief prompt v2", res2[1].Routine.Prompt)
}

func TestSyncReleaseUpgradePreservesOwnerHandEditedPrompt(t *testing.T) {
	t.Parallel()

	svc, _ := newTestService(t)
	ctx := t.Context()

	v1 := DefaultSpecs(orchestration.DefaultBotID)
	v1[0].Spec.Prompt = "triage prompt v1"

	_, err := syncSpecs(ctx, svc, nil, slog.New(slog.DiscardHandler), v1[:1])
	require.NoError(t, err)

	// Owner hand-edits the triage prompt.
	_, err = svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot:            orchestration.DefaultBotID,
		Name:           "triage",
		Kind:           routinestore.RoutinePrompt,
		Access:         routinestore.AccessRead,
		Prompt:         "owner hand-edited triage prompt",
		BuiltinCheck:   routinestore.BuiltinCheckInboxTriage,
		EveryMinutes:   15,
		TimeoutSeconds: 300,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	// Release v2 ships a new prompt: owner's prompt must stay and a warning is logged.
	v2 := DefaultSpecs(orchestration.DefaultBotID)
	v2[0].Spec.Prompt = "triage prompt v2"

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))

	res2, err := syncSpecs(ctx, svc, nil, logger, v2[:1])
	require.NoError(t, err)
	require.Len(t, res2, 1)

	assert.Equal(t, routinestore.BuiltinKeptOwnerEdit, res2[0].Action)
	assert.Equal(t, "owner hand-edited triage prompt", res2[0].Routine.Prompt)
	assert.Equal(t, routinestore.PromptHash("triage prompt v1"), res2[0].Routine.BuiltinPromptHash)
	assert.Contains(t, logs.String(), "secretary.routine_prompt_kept")
}

func TestSyncRespectsOwnerDeletionReceipt(t *testing.T) {
	t.Parallel()

	svc, _ := newTestService(t)
	ctx := t.Context()

	res1, err := Sync(ctx, svc, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Len(t, res1, 2)

	// Owner deletes both built-in Routines.
	_, err = svc.Routines().DeleteRoutine(ctx, res1[0].Routine.ID)
	require.NoError(t, err)
	_, err = svc.Routines().DeleteRoutine(ctx, res1[1].Routine.ID)
	require.NoError(t, err)

	// Restart: receipts prevent recreation.
	res2, err := Sync(ctx, svc, nil, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Len(t, res2, 2)
	assert.Equal(t, routinestore.BuiltinSkippedDeleted, res2[0].Action)
	assert.Equal(t, routinestore.BuiltinSkippedDeleted, res2[1].Action)

	all, err := svc.Routines().ListRoutines(ctx, routinestore.RoutineFilter{Bot: orchestration.DefaultBotID})
	require.NoError(t, err)
	assert.Empty(t, all)
}

func TestSyncAdoptionBestEffortHandlesLegacyStateErrors(t *testing.T) {
	t.Parallel()

	svc, _ := newTestService(t)
	ctx := t.Context()

	_, err := svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot:          orchestration.DefaultBotID,
		Name:         "triage",
		Kind:         routinestore.RoutinePrompt,
		Access:       routinestore.AccessRead,
		Prompt:       "old",
		Script:       "new-messages.mjs",
		ScriptText:   "console.log('old');",
		EveryMinutes: 15,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	res, err := Sync(ctx, svc, &fakeBotFiles{err: errors.New("helper unavailable")}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Equal(t, routinestore.BuiltinAdopted, res[0].Action)
}
