package daemon

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestDaemonCheckpointDiffRestoreAndConfinement(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	root := t.TempDir()
	wtRoot := filepath.Join(root, "worktrees")
	wt := filepath.Join(wtRoot, "run_1", "tsk_1")
	require.NoError(t, os.MkdirAll(wt, 0o700))

	gitCmd := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...) //nolint:gosec // test git setup
		cmd.Dir = wt
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}

	gitCmd("init", "-q", "-b", "main")
	gitCmd("config", "core.autocrlf", "false")
	require.NoError(t, os.WriteFile(filepath.Join(wt, "f.txt"), []byte("one\n"), 0o600))
	gitCmd("add", "f.txt")
	gitCmd("commit", "-q", "-m", "init")

	maker := worktree.Maker{Root: root}
	preRef := worktree.CheckpointRef("tsk_1", "dsp_1", "pre")
	postRef := worktree.CheckpointRef("tsk_1", "dsp_1", "post")
	_, err := maker.CaptureCheckpoint(t.Context(), wt, preRef)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(wt, "f.txt"), []byte("one\ntwo\n"), 0o600))
	_, err = maker.CaptureCheckpoint(t.Context(), wt, postRef)
	require.NoError(t, err)

	d := &Daemon{
		cfg:    Config{WorktreeRoot: wtRoot, Checkpoints: maker},
		logger: slog.New(slog.DiscardHandler),
	}

	// Reject paths outside WorktreeRoot.
	outside := d.checkpoint(t.Context(), nodeproto.CheckpointRequest{
		Worktree: t.TempDir(),
		Action:   nodeproto.CheckpointActionDiff,
		FromRef:  preRef,
		ToRef:    postRef,
	})
	require.NotNil(t, outside.Error)
	assert.Equal(t, nodeproto.CheckpointErrInvalidPath, outside.Error.Code)

	// Diff succeeds inside WorktreeRoot.
	diffRes := d.checkpoint(t.Context(), nodeproto.CheckpointRequest{
		Worktree: wt,
		Action:   nodeproto.CheckpointActionDiff,
		FromRef:  preRef,
		ToRef:    postRef,
	})
	require.Nil(t, diffRes.Error)
	require.Len(t, diffRes.Files, 1)
	assert.Equal(t, "f.txt", diffRes.Files[0].Path)
	assert.Contains(t, diffRes.Patch, "+two")

	// Missing ref maps to CheckpointErrNotFound.
	missingRes := d.checkpoint(t.Context(), nodeproto.CheckpointRequest{
		Worktree: wt,
		Action:   nodeproto.CheckpointActionDiff,
		FromRef:  worktree.CheckpointRef("tsk_1", "dsp_1", "missing"),
		ToRef:    postRef,
	})
	require.NotNil(t, missingRes.Error)
	assert.Equal(t, nodeproto.CheckpointErrNotFound, missingRes.Error.Code)

	// Restore rewinds f.txt back to "one\n" and records pre-rewind ref.
	preRewindRef := worktree.CheckpointRef("tsk_1", "rwd_1", "pre-rewind")
	restoreRes := d.checkpoint(t.Context(), nodeproto.CheckpointRequest{
		Worktree:     wt,
		Action:       nodeproto.CheckpointActionRestore,
		TargetRef:    preRef,
		PreRewindRef: preRewindRef,
	})
	require.Nil(t, restoreRes.Error)
	assert.Equal(t, preRewindRef, restoreRes.PreRewindRef)
	assert.NotEmpty(t, restoreRes.PreRewindOID)

	got, err := os.ReadFile(filepath.Join(wt, "f.txt")) //nolint:gosec // test file in TempDir
	require.NoError(t, err)
	assert.Equal(t, "one\n", string(got))
}
