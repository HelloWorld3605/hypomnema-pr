//go:build linux || darwin

package runner

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: issue #1472, section 5. An ended Dispatch whose TMPDIR holds a Go module cache (read-only directories)
// and symlinks has its temp directory removed; before the fix every pass failed on the first read-only directory
// and the folder stayed for days.
func TestCleanTempRemovesAReadOnlyModuleCache(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	sup := &Supervisor{Home: home, Logger: slog.New(slog.DiscardHandler)}
	dir := sup.dir("dsp_1")
	tmp := filepath.Join(dir, "tmp")
	module := filepath.Join(tmp, "gomod", "example.com", "lib@v1.0.0")
	require.NoError(t, os.MkdirAll(module, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(module, "lib.go"), nil, 0o444)) //nolint:gosec // as Go writes it
	require.NoError(t, os.Symlink(home, filepath.Join(module, "home-link")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, neverStartedFile), nil, 0o600))
	for path := module; path != tmp; path = filepath.Dir(path) {
		require.NoError(t, os.Chmod(path, 0o555)) //nolint:gosec // read-only as Go writes it
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700) //nolint:gosec // the test's own directory
			}
			return nil
		})
	})

	require.NoError(t, sup.CleanTemp(t.Context(), "dsp_1"))

	assert.NoDirExists(t, tmp)
	assert.FileExists(t, filepath.Join(dir, neverStartedFile), "only the temp directory goes")
}
