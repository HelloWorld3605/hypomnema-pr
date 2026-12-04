package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

func TestInboxTriageSettingsAndMigrate(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newSecretaryChatsWorld(t, botFolder{
		orchestration.DefaultBotID: {
			"thu-ky/filters.json":      `{"dropChats":["^1001$"],"ownerNames":["Đạt"],"perRun":8,"unknownField":1}`,
			"thu-ky/new-messages.json": `{"sources":{"zalo:main":{"mark":"2026-12-04T03:00:00Z"}},"woke":"2026-12-04T03:00:00Z"}`,
		},
	})

	// Non-owner cannot read or write settings.
	gotBot, err := w.chatBot.GetInboxTriageSettingsWithResponse(ctx)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, gotBot.StatusCode())

	// Owner gets defaults.
	got, err := w.owner.GetInboxTriageSettingsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, got.StatusCode())
	require.NotNil(t, got.JSON200)
	assert.Equal(t, 15, got.JSON200.PerRun)
	assert.False(t, got.JSON200.TriageDecisions)

	// Owner saves updated settings.
	in := openapi.InboxTriageSettingsInput{
		FirstLookBackMinutes: got.JSON200.FirstLookBackMinutes,
		NoReply:              got.JSON200.NoReply,
		GmailQuery:           got.JSON200.GmailQuery,
		ListHeaders:          got.JSON200.ListHeaders,
		PerSource:            got.JSON200.PerSource,
		LarkChats:            got.JSON200.LarkChats,
		LarkMessages:         got.JSON200.LarkMessages,
		DropLarkApps:         false,
		LarkIdleStop:         got.JSON200.LarkIdleStop,
		LarkSearchPages:      got.JSON200.LarkSearchPages,
		ScanMessages:         got.JSON200.ScanMessages,
		PrintBytes:           got.JSON200.PrintBytes,
		PerRun:               12,
		OwnerNames:           []string{"anh Dat"},
		TriageDecisions:      false,
	}
	saved, err := w.owner.SetInboxTriageSettingsWithResponse(ctx, in)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, saved.StatusCode())
	assert.Equal(t, 12, saved.JSON200.PerRun)
	assert.Equal(t, []string{"anh Dat"}, saved.JSON200.OwnerNames)
	assert.False(t, saved.JSON200.DropLarkApps)

	// Create triage Routine so migration imports new-messages.json into its DB state.
	rtn, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
		Bot: orchestration.DefaultBotID, Name: "triage", Kind: routinestore.RoutinePrompt,
		Prompt: "Triage.", BuiltinCheck: routinestore.BuiltinCheckInboxTriage,
		EveryMinutes: 15, Access: routinestore.AccessRead,
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)

	mig, err := w.owner.MigrateInboxTriageFiltersWithResponse(ctx, openapi.InboxTriageMigrate{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, mig.StatusCode())
	require.NotNil(t, mig.JSON200)
	assert.Equal(t, []string{"ownerNames", "perRun"}, mig.JSON200.Imported)
	assert.Equal(t, []string{"unknownField"}, mig.JSON200.UnknownKeys)
	assert.True(t, mig.JSON200.StateImported)
	assert.Equal(t, 8, mig.JSON200.Settings.PerRun)
	assert.Equal(t, []string{"Đạt"}, mig.JSON200.Settings.OwnerNames)
	assert.Len(t, mig.JSON200.DropChats.Moved, 1)

	st, err := w.svc.Inbox().TriageState(ctx, rtn.ID)
	require.NoError(t, err)
	assert.Equal(t, "2026-12-04T03:00:00Z", st.Woke)
	assert.Equal(t, "2026-12-04T03:00:00Z", st.Sources["zalo:main"].Mark)
}
