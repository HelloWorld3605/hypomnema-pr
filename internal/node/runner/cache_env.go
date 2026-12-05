package runner

import (
	"os"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// sharedCacheVar maps one language/tool cache environment variable to its subdirectory under the node's shared cache
// root (<nodeHome>/cache). Per-worker state (HOME, XDG_CONFIG_HOME, XDG_DATA_HOME, XDG_STATE_HOME, agent auth/session
// stores) stays isolated per worker, while shared cache paths are resolved from the node home before any per-worker
// HOME override (Orca data-account-commands.ts:92-103; OpenHands control-openhands.mjs:695-705).
//
// Unsafe-to-share directories are intentionally omitted: PNPM_HOME (shims), pnpm_config_cache_dir (per-job metadata),
// RUNNER_TOOL_CACHE (per-slot tool installs), and SCCACHE_DIR (single-server local disk store).
type sharedCacheVar struct {
	key    string
	subdir string
}

// sharedCacheVars are the language-agnostic shared build/package/browser caches given to every worker runtime
// (OpenClaw crabbox-hydrate.yml:85-107, Buildkite pipeline.yml:52-53, t3code action.yml:92-93,
// Hermes Dockerfile:58-62, ccache manual.adoc:1996-2017).
var sharedCacheVars = []sharedCacheVar{
	{key: "XDG_CACHE_HOME", subdir: "xdg"},
	// Go
	{key: "GOCACHE", subdir: "go-build"},
	{key: "GOMODCACHE", subdir: "go-mod"},
	{key: "GOLANGCI_LINT_CACHE", subdir: "golangci-lint"},
	// JS/TS
	{key: "PNPM_CONFIG_STORE_DIR", subdir: "pnpm-store"},
	{key: "npm_config_cache", subdir: "npm"},
	{key: "COREPACK_HOME", subdir: "corepack"},
	// Python
	{key: "UV_CACHE_DIR", subdir: "uv"},
	{key: "UV_PYTHON_INSTALL_DIR", subdir: "uv-python"},
	{key: "PIP_CACHE_DIR", subdir: "pip"},
	// Rust / C
	{key: "CARGO_HOME", subdir: "cargo"},
	{key: "RUSTUP_HOME", subdir: "rustup"},
	{key: "CCACHE_DIR", subdir: "ccache"},
	// Browsers
	{key: "PLAYWRIGHT_BROWSERS_PATH", subdir: "ms-playwright"},
}

// SharedCacheRoot returns the node-shared cache root (<nodeHome>/cache) on the same filesystem as default worktrees.
// When nodeHome is empty, it falls back to ~/.hypomnema-node/cache under the daemon's real user home.
func SharedCacheRoot(nodeHome string) string {
	if root := diskguard.SharedCacheRoot(nodeHome); root != "" {
		return root
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}

	return filepath.Join(home, ".hypomnema-node", "cache")
}

// SharedCacheEnv returns the node-shared cache environment variables for a worker process. Any non-empty operator
// override already set on the node daemon's environment is preserved instead of clobbered.
func SharedCacheEnv(nodeHome string) []string {
	return sharedCacheEnv(SharedCacheRoot(nodeHome), os.LookupEnv)
}

func sharedCacheEnv(cacheRoot string, lookup func(string) (string, bool)) []string {
	out := make([]string, 0, len(sharedCacheVars))

	for _, entry := range sharedCacheVars {
		if v, ok := lookup(entry.key); ok && v != "" {
			out = append(out, entry.key+"="+v)
			continue
		}

		if cacheRoot != "" {
			out = append(out, entry.key+"="+filepath.Join(cacheRoot, entry.subdir))
		}
	}

	return out
}
