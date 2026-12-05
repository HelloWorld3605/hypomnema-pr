//go:build linux || darwin

package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestCleanConversationTempsRemovesLegacyCachesAndKeepsAuthState(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	convs := filepath.Join(root, "conversations")

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	idleConv := platform.NewID("cnv")
	removedDirs := []string{
		filepath.Join("agy", ".cache", "go-build"),
		filepath.Join("agy", ".cache", "golangci-lint"),
		filepath.Join("agy", ".cache", "ms-playwright"),
		filepath.Join("agy", "go", "pkg", "mod"),
		filepath.Join("agy", ".npm"),
		filepath.Join("agy", ".local", "share", "pnpm", "store"),
		filepath.Join("opencode", "cache", "go-build"),
		filepath.Join("opencode", "cache", "golangci-lint"),
		filepath.Join("opencode", "cache", "ms-playwright"),
		filepath.Join("opencode", "data", "pnpm", "store"),
	}
	keptDirs := []string{
		filepath.Join("agy", ".gemini", "antigravity-cli"),
		filepath.Join("agy", ".config"),
		filepath.Join("agy", ".local", "state"),
		filepath.Join("opencode", "config"),
		filepath.Join("opencode", "state"),
		filepath.Join("opencode", "data", "opencode"),
	}
	for _, rel := range append(removedDirs, keptDirs...) {
		dir := filepath.Join(convs, idleConv, rel)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), []byte("data"), 0o600))
	}
	// Simulate read-only Go module cache directory (0500).
	modDir := filepath.Join(convs, idleConv, "agy", "go", "pkg", "mod")
	require.NoError(t, os.Chmod(modDir, 0o500))         //nolint:gosec // read-only directory test fixture
	t.Cleanup(func() { _ = os.Chmod(modDir, 0o700) }) //nolint:gosec // restore temp dir permissions for cleanup

	d := New(Config{
		Maintenance: &Maintenance{
			NodeHome: root,
			ProcessesUsing: func([]string) (map[string]bool, bool) {
				return map[string]bool{}, true
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	var report CleanupReport
	d.cleanConversationTemps(t.Context(), &report)

	require.Empty(t, report.Failed)
	require.Empty(t, report.Kept)
	require.Len(t, report.Removed, 1)
	assert.Equal(t, ClassConversationTemp, report.Removed[0].Class)
	assert.Equal(t, len(removedDirs), report.Removed[0].Count)

	for _, rel := range removedDirs {
		assert.NoDirExists(t, filepath.Join(convs, idleConv, rel))
	}
	for _, rel := range keptDirs {
		assert.FileExists(t, filepath.Join(convs, idleConv, rel, "file"))
	}
}
