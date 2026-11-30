//go:build linux || darwin

package worktree

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// moduleCacheIn lays a Go module cache, read-only as Go writes it, under dir/name, and gives back the owner's write
// bit at the test's end so its own cleanup can remove what the node kept.
func moduleCacheIn(t *testing.T, dir, name string) {
	t.Helper()
	module := filepath.Join(dir, name, "cache", "example.com", "lib@v1.0.0")
	require.NoError(t, os.MkdirAll(module, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(module, "lib.go"), nil, 0o444)) //nolint:gosec // as Go writes it
	require.NoError(t, os.Symlink(dir, filepath.Join(module, "back")))
	for path := module; path != dir; path = filepath.Dir(path) {
		require.NoError(t, os.Chmod(path, 0o555)) //nolint:gosec // read-only as Go writes it
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700) //nolint:gosec // the test's own directory
			}
			return nil
		})
	})
}

// Scenario: issue #1472, section 5. A disposable worktree of a finished Run that holds a Go module cache is removed.
func TestCleanRemovesADisposableWorktreeWithAModuleCache(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	path := filepath.Join(home, "worktrees", "run_1", "tsk_1")
	require.NoError(t, os.MkdirAll(path, 0o700))
	moduleCacheIn(t, path, "gomod")

	require.NoError(t, Maker{Root: home}.Clean(t.Context(), path, false, func() bool { return true }))

	assert.NoDirExists(t, path)
}

// Scenario: issue #1472, section 5. A clean Git worktree of a finished Run whose ignored module cache is read-only
// is removed with `git worktree remove`, which unlinks without making a directory writable; before the fix it
// failed half way and left a tree with no .git.
func TestCleanRemovesAGitWorktreeWithAnIgnoredModuleCache(t *testing.T) {
	t.Parallel()
	if !diskguard.ScopeAvailable() {
		t.Skip("filesystem confinement is unavailable")
	}
	m, repo, path, _ := declaring(t, "scripts: {}\n")
	require.NoError(t, m.Ensure(t.Context(), repo, "main", "tsk_1", path))
	common := strings.TrimSpace(run(t, path, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	require.NoError(t, os.MkdirAll(filepath.Join(common, "info"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(common, "info", "exclude"), []byte("/gomod/\n"), 0o600))
	moduleCacheIn(t, path, "gomod")
	require.Empty(t, run(t, path, "status", "--porcelain", "--untracked-files=all"))

	require.NoError(t, m.Clean(t.Context(), path, true, func() bool { return true }))

	assert.NoDirExists(t, path)
	assert.NotEmpty(t, run(t, common, "rev-parse", "--verify", "refs/heads/hyp/tsk_1"), "the Task's branch stays")
}
