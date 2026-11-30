package node

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/agentcli"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// fakeClaude is a Claude Code of a version: it answers --version.
func fakeClaude(version string) []byte {
	return []byte("#!/bin/sh\necho \"" + version + " (Claude Code)\"\n")
}

// Scenario (issue #919): before the node has a copy of its own, it runs the Claude Code on its PATH. Once a copy is
// installed it runs that one, and keeps it when a later install fails: it never goes back to the PATH.
func TestTheNodeKeepsItsOwnCopyOverThePath(t *testing.T) {
	home := t.TempDir()

	bin := t.TempDir()
	//nolint:gosec // a command
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), fakeClaude("2.1.300"), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	found := func(states []nodeproto.ToolState) nodeproto.RuntimeInfo {
		t.Helper()

		for _, r := range FindRuntimes(t.Context(), home, states) {
			if r.Runtime == "claude" {
				return r
			}
		}

		t.Fatal("no claude found")

		return nodeproto.RuntimeInfo{}
	}

	assert.Equal(t, nodeproto.RuntimeInfo{
		Runtime: "claude", Path: filepath.Join(bin, "claude"), Version: "2.1.300 (Claude Code)",
	}, found(nil), "before its own copy, the node runs the one on its PATH")

	body := fakeClaude("2.1.332")
	sum := sha256.Sum256(body)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()

	m := &agentcli.Manager{Home: home, Client: srv.Client()}
	tool := nodeproto.Tool{
		Name: "claude", Version: "2.1.332", URL: srv.URL + "/claude", Binary: "claude",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body)),
	}
	state := m.Install(t.Context(), tool)
	require.Equal(t, nodeproto.ToolState{Name: "claude", Version: "2.1.332"}, state)

	own := nodeproto.RuntimeInfo{
		Runtime: "claude", Path: filepath.Join(home, "tools", "claude", "2.1.332", "claude"),
		Version: "2.1.332 (Claude Code)", Managed: true,
	}
	assert.Equal(t, own, found([]nodeproto.ToolState{state}))

	failed := []nodeproto.ToolState{{Name: "claude", Version: "2.1.332", Wanted: "2.1.340", Error: "status 503"}}
	assert.Equal(t, own, found(failed), "a failed install keeps the node's own copy")
	assert.Equal(t, own, found(nil), "and so does a restart, before the control plane names a version")

	// A copy of its own that is no longer whole leaves the CLI unavailable, never the one on the PATH (review of
	// #1579, P2-1).
	require.NoError(t, os.RemoveAll(filepath.Join(home, "tools", "claude", "2.1.332")))

	for _, r := range FindRuntimes(t.Context(), home, []nodeproto.ToolState{state}) {
		assert.NotEqual(t, "claude", r.Runtime, "no claude: the PATH's is not the node's own")
	}
}
