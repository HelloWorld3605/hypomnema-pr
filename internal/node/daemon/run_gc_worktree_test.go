package daemon_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario: issues #2099 and #2112. A Dispatch whose run directory was freed by CleanRunDir appears in a cleanup
// batch's Accepted list; cleanBatch checks it with missingOK=false via Supervisor.CheckStopped, sees the trim proof,
// and removes the worktree.
func TestCleanupBatchRemovesWorktreeForFreedAcceptedDispatch(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	runID := platform.NewID("run")
	taskID := platform.NewID("tsk")
	dspID := platform.NewID("dsp")
	wtRoot := filepath.Join(root, "worktrees")
	wtPath := filepath.Join(wtRoot, runID, taskID)
	require.NoError(t, os.MkdirAll(wtPath, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(wtPath, "file.txt"), []byte("work"), 0o600))

	runDir := filepath.Join(root, "run", dspID)
	require.NoError(t, os.MkdirAll(filepath.Join(runDir, "tmp"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "never-started"), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(runDir, shim.JournalFile), []byte("{}\n"), 0o600))

	sup := &runner.Supervisor{
		Home:   root,
		Logger: slog.New(slog.DiscardHandler),
		Tagged: func(map[string]bool) map[string][]int { return nil },
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		require.NoError(t, sup.CleanRunDir(t.Context(), dspID))
		assert.NoFileExists(t, filepath.Join(runDir, shim.JournalFile))
		assert.NoDirExists(t, filepath.Join(runDir, "tmp"))
	} else {
		// diskguard.RemoveManagedChildren requires a Unix mount table; simulate the freed state directly on Windows.
		require.NoError(t, os.RemoveAll(filepath.Join(runDir, "tmp")))
		require.NoError(t, os.Remove(filepath.Join(runDir, "never-started")))
		require.NoError(t, os.Remove(filepath.Join(runDir, shim.JournalFile)))
		require.NoError(t, os.WriteFile(filepath.Join(runDir, transcript.SentFile), nil, 0o600))
		raw, err := json.Marshal(shim.Trimmed{DispatchID: dspID})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(runDir, shim.TrimmedFile), raw, 0o600))
	}

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	d := daemon.New(daemon.Config{
		WorktreeRoot: wtRoot,
		Maintenance: &daemon.Maintenance{
			NodeHome: root,
			ShimRoot: filepath.Join(root, "run"),
			Stopped:  sup.CheckStopped,
			CleanWorktree: func(ctx context.Context, path string, _ bool, stopped func() bool) error {
				if !stopped() {
					return diskguard.ErrInUse
				}
				return os.RemoveAll(path)
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	wirePath := nodeproto.WorktreePath{RunID: runID, TaskID: taskID, Path: wtPath}
	out, acks := make(chan nodeproto.Message, 1), make(chan nodeproto.CleanupAck, 1)
	var report daemon.CleanupReport
	kept := map[string]struct{}{}
	done := make(chan error, 1)
	go func() {
		done <- d.CleanBatchForTest(t.Context(), out, acks, []nodeproto.WorktreePath{wirePath}, &report, kept)
	}()

	msg := <-out
	var check nodeproto.CleanupCheck
	require.NoError(t, json.Unmarshal(msg.Payload, &check))
	protected := []string{}
	acks <- nodeproto.CleanupAck{
		ID:        check.ID,
		Protected: &protected,
		Worktrees: []nodeproto.CleanupWorktree{{
			WorktreePath: wirePath,
			Dispatches:   []string{dspID},
			Accepted:     []string{dspID},
		}},
	}

	require.NoError(t, <-done)
	assert.NoDirExists(t, wtPath, "worktree of a freed Accepted Dispatch must be removed")
	assert.Empty(t, kept)
	assert.Empty(t, report.Kept)
	require.Len(t, report.Removed, 1)
	assert.Equal(t, daemon.ClassWorktree, report.Removed[0].Class)
	assert.Equal(t, 1, report.Removed[0].Count)
}
