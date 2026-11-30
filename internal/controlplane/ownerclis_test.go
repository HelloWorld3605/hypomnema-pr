package controlplane

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: on the server the owner reads the fleet's agent CLIs: off after the migration, omp and opencode at this
// release's pins. He turns it on, asks the nodes to try Codex again and cannot fix a version no node used; each
// change prints the fleet again (issue #919).
func TestOwnerReadsAndSetsTheFleetsAgentCLIs(t *testing.T) {
	t.Parallel()

	cfg := migratedConfig(t)

	out, err := command(t, cfg, "nodes", "clis")
	require.NoError(t, err)
	assert.Contains(t, out, "agent CLI updates: off")
	assert.Contains(t, out, "omp\ttarget 18.18.6\tautomatic")
	assert.Contains(t, out, "claude\ttarget -\tautomatic")

	out, err = command(t, cfg, "nodes", "clis", "on")
	require.NoError(t, err)
	assert.Contains(t, out, "agent CLI updates: on")

	out, err = command(t, cfg, "nodes", "clis", "retry", "codex")
	require.NoError(t, err)
	assert.Contains(t, out, "codex\ttarget -\tautomatic\tlatest -\tretries 1")

	_, err = command(t, cfg, "nodes", "clis", "fix", "omp", "18.18.6")
	require.ErrorContains(t, err, "no node has used omp 18.18.6")

	_, err = command(t, cfg, "nodes", "clis", "fix", "omp")
	require.ErrorIs(t, err, ErrUsage)
}
