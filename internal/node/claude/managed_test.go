package claude

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// Scenario (issue #919): the node installs a new Claude Code while it runs. The next Dispatch starts with it, without
// a restart; only a copy Hypomnema installed runs with Claude Code's own updater off, and a person's CLI keeps its.
func TestANewClaudeCodeIsUsedWithoutARestart(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	spec := func() shim.Spec {
		t.Helper()

		launch, err := g.rt.Prepare(t.Context(), g.dispatch("dsp_1"))
		require.NoError(t, err)

		s, err := launch.Write(t.TempDir(), nil)
		require.NoError(t, err)

		return s
	}

	own := spec()
	assert.Equal(t, g.rt.Claude, own.Argv[0])
	assert.NotContains(t, own.Env, "DISABLE_AUTOUPDATER=1", "a person's CLI keeps its own updater")

	const managed = "/home/n/.hypomnema-node/tools/claude/2.1.332/claude"

	g.rt.SetCLI(managed, true)

	next := spec()
	assert.Equal(t, managed, next.Argv[0], "the next Dispatch uses the new copy")
	assert.Contains(t, next.Env, "DISABLE_AUTOUPDATER=1")
}
