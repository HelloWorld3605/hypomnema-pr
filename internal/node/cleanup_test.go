//go:build linux || darwin

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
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
		serveCleanup(ctx, socket, d, nil, slog.New(slog.DiscardHandler))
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

// Scenario: issue #1705, D5. The dry run's record lists what ended Dispatches left, by Dispatch, each process with its
// pid, start, RSS and command, and says what cannot be counted.
func TestADryRunPrintsTheLeftovers(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	require.NoError(t, printReport(&out, daemon.CleanupReport{
		At: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), DryRun: true,
		Leftovers: &daemon.Leftovers{
			Dispatches: []daemon.DispatchLeftovers{{
				ID: "dsp_1", Scope: "hypomnema-worker-dsp_1.scope", Processes: []daemon.LeftoverProcess{
					{PID: 4242, Command: "gradle", Started: time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), RSS: 300 << 20},
					{PID: 4250, Command: "node", RSS: 2 << 20, Tagged: true},
				},
			}},
			Uncounted: []string{"untagged processes outside a verified scope"},
		},
	}))

	text := out.String()
	assert.Contains(t, text, "Leftovers of Dispatches that are not live (counted only; nothing was stopped):")
	assert.Contains(t, text, "  dsp_1 (hypomnema-worker-dsp_1.scope):")
	assert.Regexp(t, `4242\s+2026-12-02T08:00:00Z\s+300\.0 MiB\s+scope\s+gradle`, text)
	assert.Regexp(t, `4250\s+-\s+2\.0 MiB\s+tag\s+node`, text)
	assert.Contains(t, text, "Not counted: untagged processes outside a verified scope")
}

// Scenario: issue #1705, the owner's command. `hypomnema-node cleanup kill-scope <dispatch>` asks the running node:
// without --yes it prints what it would kill and kills nothing; with --yes it prints what it killed, the kills for
// memory read first and the proof; a refusal is the command's error.
func TestKillScopeAsksTheRunningNode(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	id, liveID := platform.NewID("dsp"), platform.NewID("dsp")
	socket := cleanupSocket(home)
	if len(socket) >= maxSocketPath {
		t.Skip("the temporary path is too long for a Unix socket")
	}
	var out bytes.Buffer
	require.ErrorContains(t, KillScope(t.Context(), home, id, false, &out), "not running")

	db, err := statedb.Open(t.Context(), filepath.Join(home, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	d := daemon.New(daemon.Config{Maintenance: &daemon.Maintenance{}}, db, nil, slog.New(slog.DiscardHandler))
	type call struct {
		id  string
		yes bool
	}
	calls := make(chan call, 4)
	plan := runner.ScopeKill{
		ID: id, Scope: "hypomnema-worker-" + id + ".scope",
		Processes: []daemon.LeftoverProcess{{PID: 4242, Command: "gradle", RSS: 300 << 20}},
		Tagged:    []daemon.LeftoverProcess{{PID: 4250, Command: "node", RSS: 2 << 20, Tagged: true}},
	}
	kill := func(_ context.Context, asked string, yes bool) (runner.ScopeKill, error) {
		calls <- call{asked, yes}
		if asked == liveID {
			return runner.ScopeKill{}, errors.New("the Dispatch is live on this node")
		}
		if !yes {
			return plan, nil
		}
		done := plan
		done.Killed, done.OOMKills, done.Proof = true, 1, "scope-emptied"
		done.Cleanup = "the stop is proven"
		return done, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan struct{})
	go func() {
		defer close(served)
		serveCleanup(ctx, socket, d, kill, slog.New(slog.DiscardHandler))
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

	out.Reset()
	require.NoError(t, KillScope(t.Context(), home, id, false, &out))
	assert.Equal(t, call{id, false}, <-calls)
	text := out.String()
	assert.Contains(t, text, "Would kill the scope hypomnema-worker-"+id+".scope of "+id)
	assert.Regexp(t, `4242\s+-\s+300\.0 MiB\s+scope\s+gradle`, text)
	assert.Regexp(t, `4250\s+-\s+2\.0 MiB\s+tag\s+node`, text)
	assert.Contains(t, text, "Nothing was killed. Run it again with --yes to kill this scope.")

	out.Reset()
	require.NoError(t, KillScope(t.Context(), home, id, true, &out))
	assert.Equal(t, call{id, true}, <-calls)
	text = out.String()
	assert.Contains(t, text, "Read the scope's kills for memory first: 1.")
	assert.Contains(t, text, "Killed the scope hypomnema-worker-"+id+".scope of "+id)
	assert.Contains(t, text, "Proof: scope-emptied")
	assert.Contains(t, text, "Cleanup: the stop is proven")

	require.ErrorContains(t, KillScope(t.Context(), home, liveID, true, &out), "live on this node")
	assert.Equal(t, call{liveID, true}, <-calls)
}

// Scenario (review round 1 of PR #1743, P2): `cleanup kill-scope` checks the Dispatch's id before it builds its
// request, so an id with a space, as "<id> yes", can never be read by the node as a confirmation; it never asks the
// node.
func TestReviewKillScopeRejectsMalformedIDWithoutConfirmation(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	for _, id := range []string{"dsp_1 yes", platform.NewID("dsp") + " yes", "../dsp_1", platform.NewID("run")} {
		err := KillScope(t.Context(), t.TempDir(), id, false, &out)
		require.ErrorContains(t, err, "is not a Dispatch id", id)
	}
	assert.Empty(t, out.String())
}
