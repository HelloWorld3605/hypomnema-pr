package codex

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCodexEnvSharesNodeCachesAndIsolatesCodexHome(t *testing.T) {
	nodeHome := t.TempDir()
	codexHome := filepath.Join(nodeHome, "conversations", "cnv_1", "codex")
	customModCache := filepath.Join(t.TempDir(), "custom-go-mod")

	t.Setenv("GOCACHE", "")
	t.Setenv("GOMODCACHE", customModCache)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("PNPM_CONFIG_STORE_DIR", "")
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", "")

	rt := &CodexRuntime{Home: nodeHome}
	env := rt.env(codexHome, "key_1")

	got := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			got[k] = v
		}
	}

	assert.Equal(t, codexHome, got["CODEX_HOME"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "xdg"), got["XDG_CACHE_HOME"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "go-build"), got["GOCACHE"])
	assert.Equal(t, customModCache, got["GOMODCACHE"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "pnpm-store"), got["PNPM_CONFIG_STORE_DIR"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "ms-playwright"), got["PLAYWRIGHT_BROWSERS_PATH"])
}
