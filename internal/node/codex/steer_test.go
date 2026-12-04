package codex

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestCodexOutcomeSetsResumeFailedWhenResumedTurnFails(t *testing.T) {
	t.Parallel()

	tr := &turn{resuming: true, failure: "thread not found"}
	fin := tr.Outcome(nodeproto.Exit{Kind: "exit"})
	assert.Equal(t, "worker_error", fin.Class)
	assert.True(t, fin.ResumeFailed)

	// Non-resumed failure must not set ResumeFailed.
	fresh := &turn{resuming: false, failure: "syntax error"}
	assert.False(t, fresh.Outcome(nodeproto.Exit{Kind: "exit"}).ResumeFailed)

	// Adopted turn preserves resuming flag.
	rt := &CodexRuntime{}
	adopted, ok := rt.Adopted(tr.State()).(*turn)
	require.True(t, ok)
	assert.True(t, adopted.resuming)
}
