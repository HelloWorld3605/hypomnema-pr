//go:build linux || darwin

package diskguard

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestTrimSharedCachesEvictsOldestLRUAndProtectsRecentAndGoMod(t *testing.T) {
	t.Parallel()

	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	nodeHome := filepath.Join(root, "node")
	wtRoot := filepath.Join(nodeHome, "worktrees")
	require.NoError(t, os.MkdirAll(wtRoot, 0o700))

	now := time.Now()
	writeAged := func(cacheName, rel string, age time.Duration) string {
		t.Helper()
		full := filepath.Join(SharedCacheDir(nodeHome, cacheName), rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte("cached-payload"), 0o600))
		ts := now.Add(-age)
		require.NoError(t, os.Chtimes(full, ts, ts))
		return full
	}

	// Populate old files across multiple regenerable caches, a fresh (<1h) file, and protected go-mod.
	oldest := writeAged("uv", filepath.Join("archive-v0", "oldest.whl"), 10*time.Hour)
	second := writeAged("ms-playwright", filepath.Join("chromium-1", "blob.bin"), 6*time.Hour)
	third := writeAged("cargo", filepath.Join("registry", "crate.tar"), 3*time.Hour)
	recent := writeAged("pip", filepath.Join("http", "fresh.whl"), 20*time.Minute)
	goMod := writeAged("go-mod", filepath.Join("cache", "mod.zip"), 24*time.Hour)

	// Simulate disk pressure where deleting 2 files satisfies the shortfall (leaving the 3rd old file).
	const (
		floor     int64 = 5 << 30
		threshold int64 = 15 << 30
		target    int64 = 20 << 30
	)
	caches := Caches{
		NodeHome:     nodeHome,
		WorktreeRoot: wtRoot,
		Logger:       slog.New(slog.DiscardHandler),
		measure: func(context.Context) (nodeproto.DiskSpace, int64) {
			var existing int
			for _, f := range []string{oldest, second, third} {
				if _, err := os.Stat(f); err == nil {
					existing++
				}
			}
			// Start below threshold (3 files -> 10 GiB); after 2 deletions (1 file -> 25 GiB >= target).
			free := int64(25<<30) - int64(existing)*(5<<30)
			return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: threshold}, target
		},
	}

	blocked := caches.Trim(t.Context(), func(fn func()) { fn() })
	assert.False(t, blocked)
	assert.NoFileExists(t, oldest, "oldest shared cache file must be evicted first")
	assert.NoFileExists(t, second, "second oldest shared cache file must be evicted next")
	assert.FileExists(t, third, "eviction must stop once free space reaches target")
	assert.FileExists(t, recent, "files modified within 1h must never be evicted")
	assert.FileExists(t, goMod, "go-mod must remain protected")
	assert.NoDirExists(t, filepath.Dir(oldest), "empty subdirectory should be pruned")
	assert.DirExists(t, SharedCacheDir(nodeHome, "uv"), "shared cache root dir itself must remain")

	// Under sustained pressure, the remaining >1h file is evicted, while <1h and go-mod stay protected.
	caches.measure = func(context.Context) (nodeproto.DiskSpace, int64) {
		free := int64(1 << 30)
		return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: threshold}, target
	}
	blocked = caches.Trim(t.Context(), func(fn func()) { fn() })
	assert.True(t, blocked)
	assert.NoFileExists(t, third, "remaining >1h file must be evicted under sustained pressure")
	assert.FileExists(t, recent, "files modified within 1h must still be kept under sustained pressure")
	assert.FileExists(t, goMod, "go-mod must still be protected under sustained pressure")
}
