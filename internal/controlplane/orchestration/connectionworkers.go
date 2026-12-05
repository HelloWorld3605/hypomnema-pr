package orchestration

import (
	"context"
	"fmt"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// The workers switch of a remote MCP server (issue #1772, PR 9; owner, 2026-12-04). A worker is given the
// Connections of its Run; a Connection of kind mcp whose switch is on is given to every worker besides, added to its
// Run's Connections when its Dispatch's offer is made, not kept on the Run: a switch turned off reaches no later
// Dispatch. Its tools keep their answers (allow, ask, never), which the service proxy decides at each call. This is
// how Claude Code and Codex give their user-level MCP servers (`mcpServers`, `mcp_servers`) to every session,
// OpenClaw its global MCP servers to every agent, and Coder its deployment-wide MCP servers to every workspace chat;
// the switch follows the house pattern of the one for chats.

// MCPIntegration is the Integration of the remote MCP servers, integration.MCPID, which orchestration may not import:
// the only kind with a workers switch.
const MCPIntegration = "mcp"

// SetConnectionWorkers turns a remote MCP server's workers switch on or off (Connection.Workers). A Connection of
// another kind has none: ErrInvalid.
func (s *Service) SetConnectionWorkers(ctx context.Context, integration, label string, on bool) (Connection, error) {
	if integration != MCPIntegration {
		return Connection{}, fmt.Errorf("%w: only a remote MCP server (mcp:<name>) is given to every worker; give "+
			"%s:%s to a Run instead", ErrInvalid, integration, label)
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetConnectionWorkers(ctx, store.SetConnectionWorkersParams{
			Workers: boolInt(on), Now: now, Integration: integration, Label: label,
		})
		if err == nil && n == 0 {
			err = fmt.Errorf("%w: connection %s:%s", ErrNotFound, integration, label)
		}

		return err
	})
	if err != nil {
		return Connection{}, fmt.Errorf("turning workers of %s:%s: %w", integration, label, err)
	}

	return s.ConnectionOf(ctx, integration, label)
}

// dispatchUses are the Connections a Dispatch's worker is given: its Run's, and every remote MCP server whose
// workers switch is on, in the fixed order runUses gives a Run's.
func dispatchUses(ctx context.Context, q *store.Queries, run []string) ([]string, error) {
	rows, err := q.ListWorkerConnections(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the connections given to every worker: %w", err)
	}

	if len(rows) == 0 {
		return run, nil
	}

	out := slices.Clone(run)

	for _, r := range rows {
		if r.Integration == MCPIntegration {
			out = append(out, Use(r.Integration, r.Label))
		}
	}

	slices.Sort(out)

	return slices.Compact(out), nil
}
