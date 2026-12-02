package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #1548): a Task's worker was asked to stop and its node could not confirm the stop. Only the owner
// ends it: the Run's coordinator is refused, and the owner's word ends the Task canceled. A Task whose worker runs is
// not ended this way.
func TestOnlyTheOwnerEndsAnUnconfirmedStop(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	laptop, laptopTok := w.token("laptop", bearertoken.Coordinator)
	w.srv.WithRunCoordinator(laptopTok.Name)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	run := w.createRun(laptop, "review a pull request")
	question := w.askFromAWorker(laptop, run.Id, "which library?", orchestration.AddressOwner)
	d, err := w.svc.GetDispatch(ctx, w.workers[question].call.DispatchID)
	require.NoError(t, err)

	running, err := owner.EndUnconfirmedStopWithResponse(ctx, d.TaskID)
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, running.Body, running.StatusCode(), http.StatusConflict),
		"a worker that runs is stopped first")

	// The stop is asked, acknowledged and never confirmed.
	require.NoError(t, w.svc.CancelTask(ctx, d.TaskID))
	w.exec("UPDATE dispatches SET status = 'stop_unknown', unknown_cause = 'stop_timeout', lease_expires_at = NULL " +
		"WHERE id = '" + d.ID + "'")

	refused, err := laptop.EndUnconfirmedStopWithResponse(ctx, d.TaskID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode(), string(refused.Body))

	ended, err := owner.EndUnconfirmedStopWithResponse(ctx, d.TaskID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, ended.StatusCode(), string(ended.Body))
	assert.Equal(t, openapi.TaskStatusCanceled, ended.JSON200.Status)
}
