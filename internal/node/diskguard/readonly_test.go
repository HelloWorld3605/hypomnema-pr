//go:build linux || darwin

package diskguard

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #1472, section 5. A Go module cache in a Dispatch's TMPDIR is made of read-only directories
// (mode 555, as Go writes them); the removal makes each one it opened writable for its owner, as Go's own
// RemoveAll does (cmd/go/internal/modfetch/fetch.go:527-541), and never changes what a symlink inside points at.
func TestRemovalTakesReadOnlyDirectoriesButNotWhatALinkNames(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	target := filepath.Join(root, "tmp")
	outside := filepath.Join(root, "outside")
	require.NoError(t, os.MkdirAll(outside, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "kept"), []byte("kept"), 0o600))
	require.NoError(t, os.Chmod(outside, 0o555)) //nolint:gosec // read-only as Go writes it
	t.Cleanup(func() { writable(t, root) })

	readOnlyModuleCache(t, target)
	require.NoError(t, os.Symlink(outside, filepath.Join(target, "mod", "linked-dir")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "kept"), filepath.Join(target, "mod", "linked-file")))
	require.NoError(t, os.Chmod(filepath.Join(target, "mod"), 0o555)) //nolint:gosec // read-only as Go writes it

	require.NoError(t, RemoveManagedTree(t.Context(), target, "", "", func() bool { return true }))

	assert.NoDirExists(t, target)
	info, err := os.Stat(outside)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o555), info.Mode().Perm(), "a directory named by a link is not made writable")
	assert.FileExists(t, filepath.Join(outside, "kept"))
}

// readOnlyModuleCache lays out the shape of a Go module cache under dir: an extracted module whose directories
// and files Go made read-only.
func readOnlyModuleCache(t *testing.T, dir string) {
	t.Helper()
	module := filepath.Join(dir, "mod", "example.com", "lib@v1.0.0", "internal")
	require.NoError(t, os.MkdirAll(module, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(module, "lib.go"), nil, 0o444)) //nolint:gosec // as Go writes it
	for path := module; path != filepath.Join(dir, "mod"); path = filepath.Dir(path) {
		require.NoError(t, os.Chmod(path, 0o555)) //nolint:gosec // read-only as Go writes it
	}
}

// writable gives back the owner's write bit under root so the test's own cleanup can remove it.
func writable(t *testing.T, root string) {
	t.Helper()
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700) //nolint:gosec // a test's own directory
		}
		return nil
	})
}
