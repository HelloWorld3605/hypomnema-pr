package clientapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
)

// keptAlerting stands in for the alerting layer: one source, one finding, and the changes it was asked for.
type keptAlerting struct {
	changes []alerting.SourceChange
}

func (k *keptAlerting) Sources(context.Context) ([]alerting.SourceStatus, error) {
	return []alerting.SourceStatus{{Name: "aws-cost", Health: alerting.HealthOff}}, nil
}

func (k *keptAlerting) SetSource(_ context.Context, name string, change alerting.SourceChange,
) (alerting.SourceStatus, error) {
	k.changes = append(k.changes, change)

	return alerting.SourceStatus{Name: name, Enabled: change.Enabled, Health: alerting.HealthUnknown}, nil
}

func (k *keptAlerting) Findings(context.Context, alerting.FindingsQuery) ([]alertingstore.Finding, error) {
	return []alertingstore.Finding{{
		ID: "fnd_1", Fingerprint: alertingstore.Fingerprint{Source: "aws-cost", Subject: "s", Rule: "r"},
		Severity: alertingstore.SeverityWarning, State: alertingstore.StateFiring,
	}}, nil
}

// Scenario: the alerting layer's sources name Connections and Bots, and its findings what is wrong in the owner's
// systems: only the owner reads or changes them. A Bot's token, a coordinator's token (what a worker's Run is
// coordinated with) and a gateway key, a worker's key to the models, are refused, and change nothing.
func TestOnlyTheOwnerReadsAndSetsTheAlertingLayer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	kept := &keptAlerting{}
	w.srv.WithAlerting(kept)

	owner, _ := w.token("web", bearertoken.Owner)
	coordinator, _ := w.token("pi-coordinator", bearertoken.Coordinator)
	// A worker's gateway key is kept by the model gateway, never by the client API.
	workerKey, err := bearertoken.Generate(bearertoken.Gateway)
	require.NoError(t, err)

	gateway := w.client(workerKey)

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	bot := w.piToken("pi-coordinator", chat.ID, orchestration.DefaultBotID)
	on := openapi.AlertingSourceSettings{Enabled: true}

	for name, c := range map[string]*openapi.ClientWithResponses{
		"a Bot": bot, "a coordinator": coordinator, "a gateway key": gateway,
	} {
		sources, err := c.ListAlertingSourcesWithResponse(ctx)
		require.NoError(t, err)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, sources.StatusCode(), name)

		set, err := c.SetAlertingSourceWithResponse(ctx, "aws-cost", on)
		require.NoError(t, err)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, set.StatusCode(), name)

		findings, err := c.ListAlertingFindingsWithResponse(ctx, &openapi.ListAlertingFindingsParams{})
		require.NoError(t, err)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, findings.StatusCode(), name)
	}

	assert.Empty(t, kept.changes, "nothing refused was changed")

	sources, err := owner.ListAlertingSourcesWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, sources.StatusCode(), string(sources.Body))
	assert.Equal(t, "aws-cost", sources.JSON200.Data[0].Name)

	set, err := owner.SetAlertingSourceWithResponse(ctx, "aws-cost", on)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, set.StatusCode(), string(set.Body))
	assert.Equal(t, openapi.AlertingHealthUnknown, set.JSON200.Health)
	assert.Len(t, kept.changes, 1)

	findings, err := owner.ListAlertingFindingsWithResponse(ctx, &openapi.ListAlertingFindingsParams{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, findings.StatusCode(), string(findings.Body))
	assert.Equal(t, "fnd_1", findings.JSON200.Data[0].Id)
}
