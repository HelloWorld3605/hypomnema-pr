//go:build linux || darwin

package diskguard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario: issue #2099. RemoveManagedChildren removes a managed directory's entries but the kept ones, read-only
// directories with them; nothing goes while its owner may still use it or in a dry run, and a directory that holds
// only kept entries does not ask again.
func TestRemoveManagedChildrenKeepsTheNamedEntries(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	dir := filepath.Join(home, "run", platform.NewID("dsp"))
	module := filepath.Join(dir, "tmp", "mod")
	require.NoError(t, os.MkdirAll(module, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(module, "a.go"), nil, 0o444)) //nolint:gosec // as Go writes it
	require.NoError(t, os.Chmod(module, 0o555))                                 //nolint:gosec // as Go writes it
	t.Cleanup(func() { _ = os.Chmod(module, 0o700) })                           //nolint:gosec // the test's own
	for _, name := range []string{"journal.jsonl", "trimmed", "sent.done"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600))
	}
	keep := []string{"sent.done", "trimmed"}

	err := RemoveManagedChildren(t.Context(), dir, home, keep, func() bool { return false })
	require.ErrorIs(t, err, ErrInUse)
	assert.FileExists(t, filepath.Join(dir, "journal.jsonl"), "nothing goes while in use")

	require.NoError(t, RemoveManagedChildren(WithDryRun(t.Context()), dir, home, keep, func() bool { return true }))
	assert.FileExists(t, filepath.Join(dir, "journal.jsonl"), "a dry run removes nothing")

	require.NoError(t, RemoveManagedChildren(t.Context(), dir, home, keep, func() bool { return true }))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.Equal(t, keep, names)

	asked := false
	require.NoError(t, RemoveManagedChildren(t.Context(), dir, home, keep, func() bool { asked = true; return true }))
	assert.False(t, asked, "only kept entries: nothing to ask about")
}
