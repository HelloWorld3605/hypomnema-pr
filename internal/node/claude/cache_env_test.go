package claude

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClaudeEnvSharesNodeCachesAndIsolatesConfigDir(t *testing.T) {
	nodeHome := t.TempDir()
	configDir := filepath.Join(nodeHome, "accounts", "acc_1", "claude")
	customPlaywright := filepath.Join(t.TempDir(), "browsers")

	t.Setenv("GOCACHE", "")
	t.Setenv("GOMODCACHE", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("PNPM_CONFIG_STORE_DIR", "")
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", customPlaywright)

	rt := &ClaudeRuntime{Home: nodeHome}
	env := rt.env(configDir, []string{"ANTHROPIC_AUTH_TOKEN=tok"})

	got := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			got[k] = v
		}
	}

	assert.Equal(t, configDir, got["CLAUDE_CONFIG_DIR"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "xdg"), got["XDG_CACHE_HOME"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "go-build"), got["GOCACHE"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "go-mod"), got["GOMODCACHE"])
	assert.Equal(t, filepath.Join(nodeHome, "cache", "pnpm-store"), got["PNPM_CONFIG_STORE_DIR"])
	assert.Equal(t, customPlaywright, got["PLAYWRIGHT_BROWSERS_PATH"])
}
