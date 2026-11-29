package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #1413): a Task is blocked because its provider refused the worker's request for its safety policy.
// The Run's coordinator, which may reopen a Task that failed or needs a login, cannot reopen this one; the owner's
// token can.
func TestOnlyTheOwnerReopensARefusedTask(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	laptop, laptopTok := w.token("laptop", bearertoken.Coordinator)
	w.srv.WithRunCoordinator(laptopTok.Name)
	owner, _ := w.token("web", bearertoken.Owner)
	ctx := t.Context()

	run := w.createRun(laptop, "review a pull request")
	made, err := laptop.CreateTasksWithResponse(ctx, run.Id, nil, openapi.NewTasks{Tasks: []openapi.NewTask{
		{Ref: "a", Spec: "review it"},
	}})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, made.StatusCode(), string(made.Body))
	task := made.JSON201.Data[0].Id

	w.exec("UPDATE tasks SET status = 'blocked', blocked_reason = 'policy_refusal' WHERE id = '" + task + "'")

	got, err := laptop.GetRunWithResponse(ctx, run.Id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, got.StatusCode())
	assert.Equal(t, openapi.BlockedReasonPolicyRefusal, val(got.JSON200.Tasks[0].BlockedReason))

	reopened, err := laptop.ReopenTaskWithResponse(ctx, task)
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, reopened.Body, reopened.StatusCode(), http.StatusConflict))

	reopened, err = owner.ReopenTaskWithResponse(ctx, task)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, reopened.StatusCode(), string(reopened.Body))
	assert.Equal(t, openapi.TaskStatusReady, reopened.JSON200.Status)
}
