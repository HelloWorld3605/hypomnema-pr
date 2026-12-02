package clientcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario (issue #1548): `tasks end-stop` is the owner's command for a Task whose worker's stop could not be
// confirmed. It reaches the control plane, which refuses a Task with no such stop, and refuses a coordinator's token
// whatever the Task.
func TestTasksEndStopIsTheOwners(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	run, err := w.svc.CreateRun(t.Context(), orchestration.NewRun{Objective: "o", CreatedBy: "owner"})
	require.NoError(t, err)
	tasks, err := w.svc.CreateTasks(t.Context(), run.ID, []orchestration.NewTask{{Ref: "a", Spec: "work"}})
	require.NoError(t, err)

	w.login(t, bearertoken.Owner)
	_, err = w.cmd(t, "tasks", "end-stop", tasks[0].ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no stop waiting to be confirmed")

	w.login(t, bearertoken.Coordinator)
	_, err = w.cmd(t, "tasks", "end-stop", tasks[0].ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only the owner's token may do this")
}
