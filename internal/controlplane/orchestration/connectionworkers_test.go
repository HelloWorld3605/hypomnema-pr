package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1772, PR 9; owner, 2026-12-04): the owner gives a remote MCP server to every worker. A Dispatch of a
// Run that names no Connection is offered with the server whose workers switch is on, not one whose switch is off;
// once he turns it off, the next Dispatch is offered without it. The Run keeps only what it was given. No other kind
// of Connection has the switch.
func TestAnMCPServerOnForWorkersReachesEveryDispatchUntilTurnedOff(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	for _, c := range []Connection{
		{Integration: MCPIntegration, Label: "library-docs", Secret: "conn-mcp-library-docs"},
		{Integration: MCPIntegration, Label: "designs", Secret: "conn-mcp-designs"},
		{Integration: "google", Label: "work", Account: "sam@example.com", Secret: "conn-google-work"},
	} {
		_, err := w.s.SaveServiceConnection(ctx, c, nil)
		require.NoError(t, err)
	}

	docs, err := w.s.ConnectionOf(ctx, MCPIntegration, "library-docs")
	require.NoError(t, err)
	assert.False(t, docs.Workers, "off until the owner turns it on")

	docs, err = w.s.SetConnectionWorkers(ctx, MCPIntegration, "library-docs", true)
	require.NoError(t, err)
	assert.True(t, docs.Workers)

	_, err = w.s.SetConnectionWorkers(ctx, "google", "work", true)
	require.ErrorIs(t, err, ErrInvalid, "only a remote MCP server has the switch")

	_, err = w.s.SetConnectionWorkers(ctx, MCPIntegration, "missing", true)
	require.ErrorIs(t, err, ErrNotFound)

	tasks := w.tasks(specs(2)...)

	first := w.dispatch(tasks[0].ID)

	offer := w.offerOf(first.ID)
	assert.Equal(t, []string{"mcp:library-docs"}, offer.Uses, "the server on for workers, not the one off")

	run, err := w.s.GetRun(ctx, w.run.ID)
	require.NoError(t, err)
	assert.Empty(t, run.Uses, "not kept on the Run")

	_, err = w.s.SetConnectionWorkers(ctx, MCPIntegration, "library-docs", false)
	require.NoError(t, err)

	w.accept(first)

	second := w.dispatch(tasks[1].ID)
	assert.Empty(t, w.offerOf(second.ID).Uses, "a switch turned off reaches no later Dispatch")
}

// Scenario (issue #1772, PR 9): a worker of a Run a coordinator made may use a server given to every worker though the
// server is off for chats, which a Connection its Run was given would need; not once the owner turned both off.
func TestAWorkerOfACoordinatorsRunMayUseAServerOnForWorkers(t *testing.T) {
	t.Parallel()

	session := AgentSession{Uses: []string{"mcp:library-docs"}, ByCoordinator: true}
	server := Connection{Integration: MCPIntegration, Label: "library-docs"}

	assert.False(t, session.May(server), "off for chats and for workers")

	server.Workers = true
	assert.True(t, session.May(server))
}

// offerOf is the offer the world's node is sent for a Dispatch.
func (w *world) offerOf(dispatchID string) Offer {
	w.t.Helper()

	p, err := w.s.NodePending(w.t.Context(), w.node.ID)
	require.NoError(w.t, err)

	for _, o := range p.Offers {
		if o.DispatchID == dispatchID {
			return o
		}
	}

	w.t.Fatalf("no offer of %s", dispatchID)

	return Offer{}
}
