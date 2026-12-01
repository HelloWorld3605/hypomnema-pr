//go:build linux || darwin

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
)

// Scenario: issue #1472, section 7. `hypomnema-node cleanup` prints the last pass's record by classes and ids.
func TestCleanupPrintsTheLastRecord(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	record := daemon.CleanupReport{
		At:      time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC),
		Removed: []daemon.RemovedClass{{Class: daemon.ClassDispatchTemp, Count: 2, Bytes: 3 << 30}},
		Kept:    []daemon.ReportItem{{Class: daemon.ClassWorktree, ID: "run_1/tsk_1", Reason: daemon.KeepOpenRun}},
		Blocked: true, GoCache: &diskguard.CacheAges{UnderHourBytes: 7 << 30, OverFiveDaysBytes: 1 << 30},
	}
	raw, err := json.Marshal(record)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(home, daemon.ReportFile), raw, 0o600))

	var out bytes.Buffer
	require.NoError(t, Cleanup(t.Context(), home, false, &out))

	text := out.String()
	assert.Contains(t, text, "Cleanup pass at 2026-11-30T05:00:00Z.")
	assert.Regexp(t, `dispatch-temp\s+2\s+3\.0 GiB`, text)
	assert.Regexp(t, `worktree\s+run_1/tsk_1\s+open-run`, text)
	assert.Contains(t, text, "under 1 h 7.0 GiB")
	assert.Contains(t, text, "over 5 days 1 h 1.0 GiB", "the label of the trim's own cut")
	assert.Contains(t, text, "takes no new work")
}

// Scenario: issue #1472, section 7. A dry run asked of a node whose daemon has no session says so and changes
// nothing; a dry run with no daemon at all says the node is not running.
func TestDryRunAsksTheRunningNode(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	socket := cleanupSocket(home)
	if len(socket) >= maxSocketPath {
		t.Skip("the temporary path is too long for a Unix socket")
	}
	var out bytes.Buffer
	require.ErrorContains(t, Cleanup(t.Context(), home, true, &out), "not running")

	db, err := statedb.Open(t.Context(), filepath.Join(home, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	d := daemon.New(daemon.Config{Maintenance: &daemon.Maintenance{}}, db, nil, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan struct{})
	go func() {
		defer close(served)
		serveCleanup(ctx, socket, d, slog.New(slog.DiscardHandler))
	}()
	t.Cleanup(func() {
		cancel()
		<-served
	})
	require.Eventually(t, func() bool {
		var dialer net.Dialer
		conn, err := dialer.DialContext(t.Context(), "unix", socket)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	info, err := os.Stat(socket)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "only the node's user may ask")

	require.ErrorContains(t, Cleanup(t.Context(), home, true, &out), "not connected to the control plane")
	assert.NoFileExists(t, filepath.Join(home, daemon.ReportFile))
}
