package clientapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type stubCoordinatorSync struct{ st *coordinatorsync.Status }

func (s stubCoordinatorSync) Status(context.Context) *coordinatorsync.Status { return s.st }

// The Machines page's agent CLIs (issue #919): only the owner reads and changes them. The switch is off after the
// migration and the owner turns it on; omp and opencode are named at this release's pins until a lookup finds a
// release; a version no node used cannot be fixed, and a CLI that is not one of the four is not found. A person's
// retry raises the count. A node's failed update is on its machine with its reason, tries and next try.
func TestTheOwnerSeesAndSetsTheFleetsAgentCLIs(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clis := agentclis.New(agentclis.Config{DB: db})
	require.NoError(t, clis.KeepPins(ctx))
	w.srv.WithAgentCLIs(clis).WithCoordinatorSync(stubCoordinatorSync{st: &coordinatorsync.Status{
		PiInstalled:    "1.5.2",
		PiWanted:       "1.8.0",
		PiError:        "npm ci failed",
		PiTries:        1,
		OutOfDateFiles: []string{"/usr/local/bin/hypomnema-pi"},
		FixCommand:     "sudo /usr/local/bin/hypomnema update coordinator --user dat --home /home/dat/hypomnema-cp",
	}})

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	denied, err := pi.GetAgentCLIsWithResponse(ctx)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, denied.StatusCode(), "only the owner")

	listed, err := owner.GetAgentCLIsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	assert.False(t, listed.JSON200.On, "off until the owner turns it on")
	require.Len(t, listed.JSON200.Clis, 6)
	assert.Equal(t, openapi.AgentCLIName("claude"), listed.JSON200.Clis[0].Name)
	assert.Nil(t, listed.JSON200.Clis[0].Target, "no Claude Code is named while off")
	assert.Equal(t, "18.18.6", val(listed.JSON200.Clis[2].Target), "omp stays at the pin")
	assert.Empty(t, listed.JSON200.Clis[2].Downloads, "nothing is downloaded while off")
	assert.Equal(t, openapi.AgentCLIName("pi"), listed.JSON200.Clis[5].Name)
	assert.NotEmpty(t, val(listed.JSON200.Clis[5].Target), "pi stays at the pin")
	require.NotNil(t, listed.JSON200.Coordinator)
	assert.Equal(t, "1.5.2", val(listed.JSON200.Coordinator.PiInstalled))
	assert.Equal(t, "1.8.0", val(listed.JSON200.Coordinator.PiWanted))
	assert.Equal(t, "npm ci failed", val(listed.JSON200.Coordinator.PiError))
	assert.Equal(t, 1, val(listed.JSON200.Coordinator.PiTries))
	assert.Equal(t, []string{"/usr/local/bin/hypomnema-pi"}, listed.JSON200.Coordinator.OutOfDateFiles)
	assert.Contains(t, val(listed.JSON200.Coordinator.FixCommand), "update coordinator")

	on, err := owner.SetAgentCLIUpdatesWithResponse(ctx, openapi.AgentCLIUpdates{On: true})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, on.StatusCode(), string(on.Body))
	assert.True(t, on.JSON200.On)
	assert.Contains(t, on.JSON200.Clis[2].Downloads, openapi.AgentCLIDownload{System: "linux/amd64", Bytes: 286021808},
		"on, a machine without the pin downloads it")

	fixed, err := owner.ChooseAgentCLIWithResponse(ctx, "omp", openapi.AgentCLIChoice{Version: "18.18.6"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, fixed.StatusCode(), "no node has used it yet")

	clis.Passed(ctx, []nodeproto.ToolState{{Name: "omp", Version: "18.18.6"}})

	fixed, err = owner.ChooseAgentCLIWithResponse(ctx, "omp", openapi.AgentCLIChoice{Version: "18.18.6"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, fixed.StatusCode(), string(fixed.Body))
	assert.Equal(t, "18.18.6", val(fixed.JSON200.Clis[2].Fixed))
	assert.Equal(t, []string{"18.18.6"}, fixed.JSON200.Clis[2].Passed)

	unknown, err := owner.ChooseAgentCLIWithResponse(ctx, "unknown-cli", openapi.AgentCLIChoice{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, unknown.StatusCode())

	retried, err := owner.RetryAgentCLIWithResponse(ctx, "codex")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, retried.StatusCode(), string(retried.Body))
	assert.Equal(t, 1, retried.JSON200.Clis[1].Retry)

	node, _, err := w.svc.AddNode(ctx, "box", 0)
	require.NoError(t, err)

	retryAt := time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC)
	require.NoError(t, w.svc.NodeTools(ctx, node.ID, []orchestration.NodeTool{{
		Name: "codex", Version: "0.170.0", Wanted: "0.172.0", Error: "waiting for disk", Tries: 1, RetryAt: &retryAt,
	}}))

	nodes, err := owner.ListNodesWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, nodes.StatusCode(), string(nodes.Body))
	require.NotNil(t, nodes.JSON200.Data[0].Tools)
	tool := (*nodes.JSON200.Data[0].Tools)[0]
	assert.Equal(t, "0.172.0", val(tool.Wanted))
	assert.Equal(t, 1, val(tool.Tries))
	assert.Equal(t, retryAt, val(tool.RetryAt).UTC())
}
