package acp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// Scenario (issue #919): the node installs a new omp and opencode while it runs. The next Dispatch starts with them,
// without a restart; only a copy Hypomnema installed runs with opencode's updater off. omp updates itself only in
// its interactive mode and leaves alone a copy whose root names a manager (omp src/main.ts, cli/managed-install.ts),
// which the node writes beside its copies: nothing is set for it here.
func TestNewACPCLIsAreUsedWithoutARestart(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	spec := func(runtime string) shim.Spec {
		t.Helper()

		launch, err := g.rt.Prepare(t.Context(), g.dispatch(runtime, ""))
		require.NoError(t, err)

		s, err := launch.Write(t.TempDir(), nil)
		require.NoError(t, err)

		return s
	}

	const noUpdate = "OPENCODE_DISABLE_AUTOUPDATE=true"

	assert.NotContains(t, spec("opencode").Env, noUpdate, "a person's CLI keeps its own updater")

	paths := map[string]string{
		"omp":      "/home/n/.hypomnema-node/tools/omp/19.3.0/omp",
		"opencode": "/home/n/.hypomnema-node/tools/opencode/2.4.3/opencode",
	}
	g.rt.SetPaths(paths, map[string]bool{"omp": true, "opencode": true})

	for runtime, path := range paths {
		assert.Equal(t, path, spec(runtime).Argv[0], "the next %s Dispatch uses the new copy", runtime)
	}

	assert.Contains(t, spec("opencode").Env, noUpdate)
	assert.NotContains(t, spec("omp").Env, noUpdate)
}
