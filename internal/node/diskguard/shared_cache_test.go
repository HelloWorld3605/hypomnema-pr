package diskguard

import (
	"log/slog"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSharedCachePathsAndTargets(t *testing.T) {
	t.Parallel()

	assert.Empty(t, SharedCacheRoot(""))
	assert.Empty(t, SharedCacheDir("", "go-build"))

	nodeHome := t.TempDir()
	userHome := t.TempDir()

	assert.Equal(t, filepath.Join(nodeHome, "cache"), SharedCacheRoot(nodeHome))
	assert.Equal(t, filepath.Join(nodeHome, "cache", "go-build"), SharedCacheDir(nodeHome, "go-build"))

	caches := Caches{
		NodeHome: nodeHome,
		UserHome: userHome,
		Logger:   slog.New(slog.DiscardHandler),
	}

	roots := caches.defaultCaches(t.Context(), nil)
	wantGoBuild := SharedCacheDir(nodeHome, "go-build")
	wantLint := SharedCacheDir(nodeHome, "golangci-lint")

	assert.True(t, slices.ContainsFunc(roots, func(r cacheRoot) bool {
		return r.path == wantGoBuild && r.readme == goCacheReadme && r.managed
	}), "node-shared go-build cache must be registered as a managed root")
	assert.True(t, slices.ContainsFunc(roots, func(r cacheRoot) bool {
		return r.path == wantLint && r.readme == lintCacheReadme && r.managed
	}), "node-shared golangci-lint cache must be registered as a managed root")

	stores := caches.pnpmStores()
	require.GreaterOrEqual(t, len(stores), 2)
	assert.Equal(t, pnpmStoreTarget{
		path:    SharedCacheDir(nodeHome, "pnpm-store"),
		allowed: SharedCacheDir(nodeHome, "pnpm-store"),
	}, stores[0])
	assert.Equal(t, pnpmStoreTarget{
		path:    filepath.Clean(pnpmStore(userHome)),
		allowed: "",
	}, stores[1])
}
