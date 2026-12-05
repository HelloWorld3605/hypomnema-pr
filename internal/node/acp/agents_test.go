package acp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: omp is given the wire of its model's subscription (issue #549):
// Anthropic Messages at the gateway's root, where omp adds /v1/messages;
// OpenAI Responses under /v1; chat under /v1 for any other model.
func TestOmpSpeaksTheSubscriptionsOwnWire(t *testing.T) {
	t.Parallel()

	for api, want := range map[string][2]string{
		"anthropic-messages": {"anthropic-messages", `"https://hypomnema.example"`},
		"openai-responses":   {"openai-responses", `"https://hypomnema.example/v1"`},
		"":                   {"openai-completions", `"https://hypomnema.example/v1"`},
	} {
		dir := t.TempDir()

		_, _, err := prepareOmp(launch{
			Dir: dir, URL: "https://hypomnema.example/v1", Model: "claude-subscription/claude-opus-5-5", API: api,
		})
		require.NoError(t, err, api)

		models, err := os.ReadFile(filepath.Join(dir, "agent", "models.yml")) //nolint:gosec // the test's own
		require.NoError(t, err, api)
		assert.Contains(t, string(models), "    api: "+want[0]+"\n", api)
		assert.Contains(t, string(models), "    baseUrl: "+want[1]+"\n", api)
	}
}

func envToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok {
			m[k] = v
		}
	}

	return m
}

// Scenario: omp, opencode, and agy all share the node's language-agnostic cache root (including XDG_CACHE_HOME,
// GOCACHE, GOMODCACHE, PNPM_CONFIG_STORE_DIR, PLAYWRIGHT_BROWSERS_PATH), while keeping per-conversation state
// (HOME/XDG_CONFIG_HOME/XDG_DATA_HOME/XDG_STATE_HOME for agy, XDG_CONFIG_HOME/XDG_DATA_HOME/XDG_STATE_HOME for
// opencode, PI_CODING_AGENT_DIR for omp) strictly isolated and honoring daemon overrides.
func TestACPAgentsShareNodeCachesAndIsolatePerConversationState(t *testing.T) {
	nodeHome := t.TempDir()
	cacheRoot := filepath.Join(nodeHome, "cache")
	customPlaywright := filepath.Join(t.TempDir(), "system-playwright")

	for _, key := range []string{
		"XDG_CACHE_HOME", "GOCACHE", "GOMODCACHE", "GOLANGCI_LINT_CACHE",
		"PNPM_CONFIG_STORE_DIR", "npm_config_cache", "COREPACK_HOME",
		"UV_CACHE_DIR", "UV_PYTHON_INSTALL_DIR", "PIP_CACHE_DIR",
		"CARGO_HOME", "RUSTUP_HOME", "CCACHE_DIR",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", customPlaywright)

	rt := &ACPRuntime{Home: nodeHome, URL: "https://hypomnema.example"}

	t.Run("omp", func(t *testing.T) {
		convDir := filepath.Join(nodeHome, "conversations", "cnv_omp", "omp")
		_, agentEnv, err := prepareOmp(launch{
			Dir: convDir, URL: "https://hypomnema.example/v1", Model: "gpt-5",
		})
		require.NoError(t, err)

		got := envToMap(append(rt.env("key_omp"), agentEnv...))
		assert.Equal(t, filepath.Join(convDir, "agent"), got["PI_CODING_AGENT_DIR"])
		assert.Equal(t, filepath.Join(cacheRoot, "xdg"), got["XDG_CACHE_HOME"])
		assert.Equal(t, filepath.Join(cacheRoot, "go-build"), got["GOCACHE"])
		assert.Equal(t, filepath.Join(cacheRoot, "go-mod"), got["GOMODCACHE"])
		assert.Equal(t, filepath.Join(cacheRoot, "pnpm-store"), got["PNPM_CONFIG_STORE_DIR"])
		assert.Equal(t, customPlaywright, got["PLAYWRIGHT_BROWSERS_PATH"])
	})

	t.Run("opencode", func(t *testing.T) {
		convDir := filepath.Join(nodeHome, "conversations", "cnv_oc", "opencode")
		_, agentEnv, err := prepareOpencode(launch{
			Dir: convDir, URL: "https://hypomnema.example/v1", Model: "gpt-5",
		})
		require.NoError(t, err)

		got := envToMap(append(rt.env("key_oc"), agentEnv...))
		assert.Equal(t, filepath.Join(convDir, "opencode.json"), got["OPENCODE_CONFIG"])
		assert.Equal(t, filepath.Join(convDir, "config"), got["XDG_CONFIG_HOME"])
		assert.Equal(t, filepath.Join(convDir, "data"), got["XDG_DATA_HOME"])
		assert.Equal(t, filepath.Join(convDir, "state"), got["XDG_STATE_HOME"])
		assert.Equal(t, filepath.Join(cacheRoot, "xdg"), got["XDG_CACHE_HOME"],
			"opencode must not override XDG_CACHE_HOME into its per-conversation dir")
		assert.Equal(t, filepath.Join(cacheRoot, "go-build"), got["GOCACHE"])
		assert.Equal(t, filepath.Join(cacheRoot, "go-mod"), got["GOMODCACHE"])
		assert.Equal(t, filepath.Join(cacheRoot, "pnpm-store"), got["PNPM_CONFIG_STORE_DIR"])
		assert.Equal(t, customPlaywright, got["PLAYWRIGHT_BROWSERS_PATH"])
	})

	t.Run("agy", func(t *testing.T) {
		convDir := filepath.Join(nodeHome, "conversations", "cnv_agy", "agy")
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		_, agentEnv, err := prepareAgy(launch{
			Dir: convDir,
			Credentials: &nodeproto.AgyCredentials{
				AccessToken: "ya29.tok", RefreshToken: "1//ref", Expiry: now.Add(time.Hour),
			},
			Now: now,
		})
		require.NoError(t, err)

		got := envToMap(append(rt.env(""), agentEnv...))
		assert.Equal(t, convDir, got["HOME"])
		assert.Equal(t, convDir, got["USERPROFILE"])
		assert.Equal(t, filepath.Join(convDir, ".config"), got["XDG_CONFIG_HOME"])
		assert.Equal(t, filepath.Join(convDir, ".local", "share"), got["XDG_DATA_HOME"])
		assert.Equal(t, filepath.Join(convDir, ".local", "state"), got["XDG_STATE_HOME"])
		assert.Equal(t, filepath.Join(cacheRoot, "xdg"), got["XDG_CACHE_HOME"],
			"agy must not override XDG_CACHE_HOME into its per-conversation home")
		assert.Equal(t, filepath.Join(cacheRoot, "go-build"), got["GOCACHE"])
		assert.Equal(t, filepath.Join(cacheRoot, "go-mod"), got["GOMODCACHE"])
		assert.Equal(t, filepath.Join(cacheRoot, "pnpm-store"), got["PNPM_CONFIG_STORE_DIR"])
		assert.Equal(t, customPlaywright, got["PLAYWRIGHT_BROWSERS_PATH"])
	})
}
