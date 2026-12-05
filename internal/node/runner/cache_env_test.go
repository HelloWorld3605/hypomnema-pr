package runner

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func envToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			m[k] = v
		}
	}

	return m
}

func TestSharedCacheEnvDefaultsUnderNodeHome(t *testing.T) {
	t.Parallel()

	nodeHome := t.TempDir()
	cacheRoot := SharedCacheRoot(nodeHome)
	require.Equal(t, filepath.Join(nodeHome, "cache"), cacheRoot)

	emptyLookup := func(string) (string, bool) { return "", false }
	got := envToMap(sharedCacheEnv(cacheRoot, emptyLookup))

	want := map[string]string{
		"XDG_CACHE_HOME":           filepath.Join(cacheRoot, "xdg"),
		"GOCACHE":                  filepath.Join(cacheRoot, "go-build"),
		"GOMODCACHE":               filepath.Join(cacheRoot, "go-mod"),
		"GOLANGCI_LINT_CACHE":      filepath.Join(cacheRoot, "golangci-lint"),
		"PNPM_CONFIG_STORE_DIR":    filepath.Join(cacheRoot, "pnpm-store"),
		"npm_config_cache":         filepath.Join(cacheRoot, "npm"),
		"COREPACK_HOME":            filepath.Join(cacheRoot, "corepack"),
		"UV_CACHE_DIR":             filepath.Join(cacheRoot, "uv"),
		"UV_PYTHON_INSTALL_DIR":    filepath.Join(cacheRoot, "uv-python"),
		"PIP_CACHE_DIR":            filepath.Join(cacheRoot, "pip"),
		"CARGO_HOME":               filepath.Join(cacheRoot, "cargo"),
		"RUSTUP_HOME":              filepath.Join(cacheRoot, "rustup"),
		"CCACHE_DIR":               filepath.Join(cacheRoot, "ccache"),
		"PLAYWRIGHT_BROWSERS_PATH": filepath.Join(cacheRoot, "ms-playwright"),
	}
	assert.Equal(t, want, got)

	for _, unsafe := range []string{"PNPM_HOME", "pnpm_config_cache_dir", "SCCACHE_DIR", "RUNNER_TOOL_CACHE"} {
		_, present := got[unsafe]
		assert.False(t, present, "unsafe dir %s must not be shared", unsafe)
	}
}

func TestSharedCacheEnvRespectsDaemonOverrides(t *testing.T) {
	t.Parallel()

	cacheRoot := filepath.Join(t.TempDir(), "cache")
	overrides := map[string]string{
		"GOMODCACHE":               filepath.Join(t.TempDir(), "custom-go-mod"),
		"PLAYWRIGHT_BROWSERS_PATH": filepath.Join(t.TempDir(), "system-playwright"),
		"GOCACHE":                  "", // empty override falls back to shared cache root
	}
	lookup := func(key string) (string, bool) {
		v, ok := overrides[key]
		return v, ok
	}

	got := envToMap(sharedCacheEnv(cacheRoot, lookup))

	assert.Equal(t, overrides["GOMODCACHE"], got["GOMODCACHE"])
	assert.Equal(t, overrides["PLAYWRIGHT_BROWSERS_PATH"], got["PLAYWRIGHT_BROWSERS_PATH"])
	assert.Equal(t, filepath.Join(cacheRoot, "go-build"), got["GOCACHE"])
	assert.Equal(t, filepath.Join(cacheRoot, "xdg"), got["XDG_CACHE_HOME"])
}

func TestSharedCacheEnvUsesProcessEnvOverrides(t *testing.T) {
	nodeHome := t.TempDir()
	customPlaywright := filepath.Join(t.TempDir(), "preinstalled-browsers")
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", customPlaywright)
	t.Setenv("GOMODCACHE", "")

	got := envToMap(SharedCacheEnv(nodeHome))

	assert.Equal(t, customPlaywright, got["PLAYWRIGHT_BROWSERS_PATH"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "go-mod"), got["GOMODCACHE"])
}
