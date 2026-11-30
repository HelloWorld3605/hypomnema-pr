package codex

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// Scenario (issue #919): the node installs a new Codex while it runs. The next Dispatch starts with it, without a
// restart; only a copy Hypomnema installed is told not to look for an update, and a person's CLI keeps its check.
func TestANewCodexIsUsedWithoutARestart(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	spec := func() shim.Spec {
		t.Helper()

		launch, err := g.rt.Prepare(t.Context(), g.dispatch(""))
		require.NoError(t, err)

		s, err := launch.Write(t.TempDir(), nil)
		require.NoError(t, err)

		return s
	}

	const noUpdate = "check_for_update_on_startup=false"

	own := spec()
	assert.Equal(t, g.rt.Codex, own.Argv[0])
	assert.NotContains(t, own.Argv, noUpdate, "a person's CLI keeps its own check")

	const managed = "/home/n/.hypomnema-node/tools/codex/0.172.0/bin/codex"

	g.rt.SetCLI(managed, true)

	next := spec()
	assert.Equal(t, managed, next.Argv[0], "the next Dispatch uses the new copy")
	assert.Contains(t, next.Argv, noUpdate)
}
