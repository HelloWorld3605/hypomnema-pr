package inboxstore_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

func TestTriageSettingsDefaultsSaveAndValidate(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	got, err := w.svc.Inbox().TriageSettings(ctx)
	require.NoError(t, err)
	assert.Equal(t, inboxstore.DefaultTriageSettings(), got)
	assert.False(t, got.TriageDecisions, "decision model is off by default")

	want := got
	want.PerRun = 10
	want.OwnerNames = []string{"Đạt", "anh Dat"}
	want.DropLarkApps = false
	want.TriageDecisions = true

	saved, err := w.svc.Inbox().SetTriageSettings(ctx, want)
	require.NoError(t, err)
	assert.False(t, saved.UpdatedAt.IsZero())
	want.UpdatedAt = saved.UpdatedAt
	assert.Equal(t, want, saved)

	readBack, err := w.svc.Inbox().TriageSettings(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, readBack)

	badRegex := want
	badRegex.OwnerNames = []string{"[unclosed"}
	_, err = w.svc.Inbox().SetTriageSettings(ctx, badRegex)
	require.ErrorIs(t, err, storeerr.ErrInvalid)

	badBounds := want
	badBounds.PerRun = 0
	_, err = w.svc.Inbox().SetTriageSettings(ctx, badBounds)
	require.ErrorIs(t, err, storeerr.ErrInvalid)
}

func TestTriageStateRoundTripAndCascadeDelete(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	rtn, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "triage", Kind: routinestore.RoutinePrompt,
		Prompt: "Triage.", BuiltinCheck: routinestore.BuiltinCheckInboxTriage,
		EveryMinutes: 15, Access: routinestore.AccessRead,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	empty, err := w.svc.Inbox().TriageState(ctx, rtn.ID)
	require.NoError(t, err)
	assert.Empty(t, empty.Sources)
	assert.Empty(t, empty.Carry)
	assert.Empty(t, empty.Woke)

	st := inboxstore.TriageState{
		Sources: map[string]inboxstore.TriageSourceState{
			"zalo:main": {
				Mark: "2026-12-04T04:00:00Z",
				Gaps: []inboxstore.TriageSpanGap{{
					After: "2026-12-04T03:00:00Z", Before: "2026-12-04T03:30:00Z",
					Seen: []string{"g_1\x00m_1"},
				}},
			},
		},
		Carry: []inboxstore.TriageCarriedConversation{{
			Where: `zalo:main chat "Ops" (id g_ops)`, Account: "zalo:main", Chat: "g_ops", Name: "Ops",
			Count: 2, Mine: 1, From: []string{"Lan"}, Latest: "2026-12-04T03:55:00Z", Rank: 1,
		}},
		Woke: "2026-12-04T04:00:00Z",
	}

	require.NoError(t, w.svc.Inbox().SaveTriageState(ctx, rtn.ID, st))

	got, err := w.svc.Inbox().TriageState(ctx, rtn.ID)
	require.NoError(t, err)
	assert.False(t, got.UpdatedAt.IsZero())
	st.UpdatedAt = got.UpdatedAt
	assert.Equal(t, st, got)

	// Deleting the Routine cascades to its triage state.
	_, err = w.svc.Routines().DeleteRoutine(ctx, rtn.ID)
	require.NoError(t, err)

	afterDelete, err := w.svc.Inbox().TriageState(ctx, rtn.ID)
	require.NoError(t, err)
	assert.Empty(t, afterDelete.Sources)

	// Legacy string source state unmarshals cleanly.
	var legacy inboxstore.TriageState
	require.NoError(t, json.Unmarshal([]byte(`{"sources":{"zalo:main":"2026-11-20T00:00:00Z"}}`), &legacy))
	assert.Equal(t, "2026-11-20T00:00:00Z", legacy.Sources["zalo:main"].Mark)
}
