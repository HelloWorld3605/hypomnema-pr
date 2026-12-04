package worktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

func setupCheckpointWorktree(t *testing.T, taskID string) (Maker, string, string) {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	dir := t.TempDir()
	origin(t, dir)
	srcDir := filepath.Join(dir, "kl3inIT", "second-bite")
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "keep.txt"), []byte("v1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "drop.txt"), []byte("drop me\n"), 0o600))
	run(t, srcDir, "add", "keep.txt", "drop.txt")
	run(t, srcDir, "commit", "-q", "-m", "seed files")

	src, err := SourceOf("github.com", "github", "kl3inIT/second-bite", "")
	require.NoError(t, err)
	src.URL = srcDir

	maker := Maker{Root: filepath.Join(dir, "node")}
	wt := filepath.Join(maker.Root, "worktrees", "run_1", taskID)
	require.NoError(t, maker.Ensure(t.Context(), src, "main", taskID, wt))
	// Disable autocrlf so tests run identically on Windows hosts with global core.autocrlf=true.
	run(t, wt, "config", "core.autocrlf", "false")
	run(t, wt, "checkout", "--force", "--", ".")
	return maker, wt, maker.mirrorPath(src.Repo)
}

func TestCheckpointCaptureAndRestoreTrackedStagedUntrackedDeleted(t *testing.T) {
	t.Parallel()

	maker, wt, _ := setupCheckpointWorktree(t, "tsk_1")
	initialHead := run(t, wt, "rev-parse", "HEAD")

	preRef := CheckpointRef("tsk_1", "dsp_1", "pre")
	pre, err := maker.CaptureCheckpoint(t.Context(), wt, preRef)
	require.NoError(t, err)
	assert.Equal(t, preRef, pre.Ref)
	assert.Equal(t, initialHead, pre.HeadSHA)
	assert.NotEmpty(t, pre.CommitOID)
	assert.Equal(t, initialHead, run(t, wt, "rev-parse", "HEAD"), "capture must not move HEAD")
	assert.Empty(t, run(t, wt, "status", "--porcelain"), "capture must not dirty real index or worktree")

	// Simulate turn mutations: tracked edit, staged edit, deleted tracked file, and untracked file.
	require.NoError(t, os.WriteFile(filepath.Join(wt, "README.md"), []byte("modified readme\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "keep.txt"), []byte("staged v2\n"), 0o600))
	run(t, wt, "add", "keep.txt")
	require.NoError(t, os.Remove(filepath.Join(wt, "drop.txt")))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "untracked.txt"), []byte("new file\n"), 0o600))

	postRef := CheckpointRef("tsk_1", "dsp_1", "post")
	post, err := maker.CaptureCheckpoint(t.Context(), wt, postRef)
	require.NoError(t, err)
	assert.NotEqual(t, pre.CommitOID, post.CommitOID)
	// Real index must still have keep.txt staged after capture.
	assert.Contains(t, run(t, wt, "diff", "--cached", "--name-only"), "keep.txt")

	// Rewind to pre checkpoint.
	undoRef := CheckpointRef("tsk_1", "rew_1", "pre-rewind")
	res, err := maker.RestoreCheckpoint(t.Context(), wt, preRef, undoRef)
	require.NoError(t, err)
	assert.Equal(t, pre.CommitOID, res.TargetCommitOID)
	assert.Equal(t, undoRef, res.PreRewindRef)
	assert.NotEmpty(t, res.PreRewindOID)

	assert.Equal(t, initialHead, run(t, wt, "rev-parse", "HEAD"), "restore must not move HEAD")
	assert.Empty(t, run(t, wt, "diff", "--cached"), "restore must leave index clean")
	assert.Empty(t, run(t, wt, "status", "--porcelain"), "worktree must match clean pre checkpoint")
	assert.Equal(t, "second-bite\n", readWorktreeFile(t, wt, "README.md"))
	assert.Equal(t, "v1\n", readWorktreeFile(t, wt, "keep.txt"))
	assert.FileExists(t, filepath.Join(wt, "drop.txt"))
	assert.NoFileExists(t, filepath.Join(wt, "untracked.txt"))

	// Undo the rewind by restoring the pre-rewind snapshot.
	redoRef := CheckpointRef("tsk_1", "rew_2", "pre-rewind")
	_, err = maker.RestoreCheckpoint(t.Context(), wt, undoRef, redoRef)
	require.NoError(t, err)

	assert.Equal(t, "modified readme\n", readWorktreeFile(t, wt, "README.md"))
	assert.Equal(t, "staged v2\n", readWorktreeFile(t, wt, "keep.txt"))
	assert.NoFileExists(t, filepath.Join(wt, "drop.txt"))
	assert.Equal(t, "new file\n", readWorktreeFile(t, wt, "untracked.txt"))
}

func readWorktreeFile(t *testing.T, wt, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(wt, name)) //nolint:gosec // test worktree file
	require.NoError(t, err)
	return string(raw)
}

func TestCheckpointRestorePreservesHeadAfterCommits(t *testing.T) {
	t.Parallel()

	maker, wt, _ := setupCheckpointWorktree(t, "tsk_head")
	preRef := CheckpointRef("tsk_head", "dsp_1", "pre")
	_, err := maker.CaptureCheckpoint(t.Context(), wt, preRef)
	require.NoError(t, err)

	// Worker commits changes (e.g., already pushed to remote branch).
	require.NoError(t, os.WriteFile(filepath.Join(wt, "keep.txt"), []byte("committed v2\n"), 0o600))
	run(t, wt, "add", "keep.txt")
	run(t, wt, "commit", "-q", "-m", "worker commit")
	committedHead := run(t, wt, "rev-parse", "HEAD")

	// Rewinding to pre restores file contents without rewriting HEAD (no force-push needed).
	_, err = maker.RestoreCheckpoint(t.Context(), wt, preRef, CheckpointRef("tsk_head", "rew_1", "pre-rewind"))
	require.NoError(t, err)

	assert.Equal(t, committedHead, run(t, wt, "rev-parse", "HEAD"))
	assert.Empty(t, run(t, wt, "diff", "--cached"))
	assert.Equal(t, "v1\n", readWorktreeFile(t, wt, "keep.txt"))
}

func TestCheckpointRestoreGitignoreUnmasking(t *testing.T) {
	t.Parallel()

	maker, wt, _ := setupCheckpointWorktree(t, "tsk_ignore")
	preRef := CheckpointRef("tsk_ignore", "dsp_1", "pre")
	_, err := maker.CaptureCheckpoint(t.Context(), wt, preRef)
	require.NoError(t, err)

	// Turn adds a .gitignore hiding generated/out.txt; removing .gitignore unmasks generated/out.txt.
	require.NoError(t, os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("generated/\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(wt, "generated"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "generated", "out.txt"), []byte("artifact\n"), 0o600))

	_, err = maker.RestoreCheckpoint(t.Context(), wt, preRef, CheckpointRef("tsk_ignore", "rew_1", "pre-rewind"))
	require.NoError(t, err)

	assert.NoFileExists(t, filepath.Join(wt, ".gitignore"))
	assert.NoFileExists(t, filepath.Join(wt, "generated", "out.txt"))
	assert.Empty(t, run(t, wt, "status", "--porcelain"))
}

func TestCheckpointRestoreTransactionalRollbackOnFailure(t *testing.T) {
	t.Parallel()

	maker, wt, _ := setupCheckpointWorktree(t, "tsk_tx")
	preRef := CheckpointRef("tsk_tx", "dsp_1", "pre")
	_, err := maker.CaptureCheckpoint(t.Context(), wt, preRef)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(wt, "keep.txt"), []byte("in-progress work\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "scratch.txt"), []byte("untracked work\n"), 0o600))

	// Fail once right after `git restore` has overwritten keep.txt; rollback must restore keep.txt and scratch.txt.
	injected := errors.New("injected restore failure")
	failedOnce := false
	maker.testRestoreHook = func(stage string) error {
		if stage == "after-restore" && !failedOnce {
			failedOnce = true
			return injected
		}
		return nil
	}

	_, err = maker.RestoreCheckpoint(t.Context(), wt, preRef, CheckpointRef("tsk_tx", "rew_1", "pre-rewind"))
	require.ErrorIs(t, err, injected)

	assert.Equal(t, "in-progress work\n", readWorktreeFile(t, wt, "keep.txt"))
	assert.Equal(t, "untracked work\n", readWorktreeFile(t, wt, "scratch.txt"))
}

func TestCheckpointDiffAndTruncation(t *testing.T) {
	t.Parallel()

	maker, wt, _ := setupCheckpointWorktree(t, "tsk_diff")
	preRef := CheckpointRef("tsk_diff", "dsp_1", "pre")
	_, err := maker.CaptureCheckpoint(t.Context(), wt, preRef)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(wt, "keep.txt"), []byte("v1\nline2\nline3\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "bin.dat"), []byte{0x00, 0x01, 0x02, 0xff}, 0o600))

	postRef := CheckpointRef("tsk_diff", "dsp_1", "post")
	_, err = maker.CaptureCheckpoint(t.Context(), wt, postRef)
	require.NoError(t, err)

	diff, err := maker.DiffCheckpoints(t.Context(), wt, preRef, postRef, 0)
	require.NoError(t, err)
	assert.False(t, diff.Truncated)
	assert.Contains(t, diff.Patch, "+line2")
	assert.Contains(t, diff.Patch, "+line3")
	assert.ElementsMatch(t, []CheckpointFile{
		{Path: "keep.txt", Additions: 2, Deletions: 0},
		{Path: "bin.dat", Binary: true},
	}, diff.Files)

	// Truncation must cap output without failing git diff.
	small, err := maker.DiffCheckpoints(t.Context(), wt, preRef, postRef, 32)
	require.NoError(t, err)
	assert.True(t, small.Truncated)
	assert.LessOrEqual(t, len(small.Patch), 32)
}

func TestCheckpointDeleteRefsAndTaskPruning(t *testing.T) {
	t.Parallel()

	maker, wt, mirror := setupCheckpointWorktree(t, "tsk_del")
	ref1 := CheckpointRef("tsk_del", "dsp_1", "pre")
	ref2 := CheckpointRef("tsk_del", "dsp_1", "post")
	otherRef := CheckpointRef("tsk_other", "dsp_1", "pre")

	_, err := maker.CaptureCheckpoint(t.Context(), wt, ref1)
	require.NoError(t, err)
	_, err = maker.CaptureCheckpoint(t.Context(), wt, ref2)
	require.NoError(t, err)
	_, err = maker.CaptureCheckpoint(t.Context(), wt, otherRef)
	require.NoError(t, err)

	// DeleteCheckpointRefs removes named refs and ignores absent ones.
	absentRef := CheckpointRef("tsk_del", "dsp_9", "pre")
	require.NoError(t, maker.DeleteCheckpointRefs(t.Context(), wt, []string{ref1, absentRef}))
	assert.Empty(t, run(t, mirror, "for-each-ref", "--format=%(refname)", ref1))
	assert.Equal(t, ref2, run(t, mirror, "for-each-ref", "--format=%(refname)", ref2))

	// DeleteTaskCheckpointRefs prunes remaining refs for tsk_del without touching tsk_other.
	require.NoError(t, maker.DeleteTaskCheckpointRefs(t.Context(), mirror, "tsk_del"))
	assert.Empty(t, run(t, mirror, "for-each-ref", "--format=%(refname)", TaskCheckpointPrefix("tsk_del")))
	assert.Equal(t, otherRef, run(t, mirror, "for-each-ref", "--format=%(refname)", otherRef))
}

func TestCleanPrunesTaskCheckpointRefs(t *testing.T) {
	t.Parallel()

	if !diskguard.ScopeAvailable() {
		t.Skip("git worktree cleanup needs filesystem confinement")
	}

	maker, wt, mirror := setupCheckpointWorktree(t, "tsk_clean")
	ref1 := CheckpointRef("tsk_clean", "dsp_1", "pre")
	ref2 := CheckpointRef("tsk_clean", "dsp_1", "post")
	otherRef := CheckpointRef("tsk_keep", "dsp_1", "pre")

	_, err := maker.CaptureCheckpoint(t.Context(), wt, ref1)
	require.NoError(t, err)
	_, err = maker.CaptureCheckpoint(t.Context(), wt, ref2)
	require.NoError(t, err)
	_, err = maker.CaptureCheckpoint(t.Context(), wt, otherRef)
	require.NoError(t, err)

	require.NoError(t, maker.Clean(t.Context(), wt, true, func() bool { return true }))
	assert.NoDirExists(t, wt)
	assert.Empty(t, run(t, mirror, "for-each-ref", "--format=%(refname)", TaskCheckpointPrefix("tsk_clean")))
	assert.Equal(t, otherRef, run(t, mirror, "for-each-ref", "--format=%(refname)", otherRef))
}

func TestCheckpointValidationErrors(t *testing.T) {
	t.Parallel()

	maker, wt, _ := setupCheckpointWorktree(t, "tsk_val")

	for _, bad := range []string{
		"",
		"refs/heads/hyp/tsk_val",
		CheckpointRefPrefix,
		CheckpointRefPrefix + "tsk_val/../other",
		CheckpointRefPrefix + "tsk_val/dsp.lock",
		CheckpointRefPrefix + "tsk_val/bad ref",
	} {
		_, err := maker.CaptureCheckpoint(t.Context(), wt, bad)
		require.Error(t, err, "expected invalid ref %q to fail", bad)
	}

	missing := CheckpointRef("tsk_val", "dsp_missing", "pre")
	_, err := maker.RestoreCheckpoint(t.Context(), wt, missing, CheckpointRef("tsk_val", "rew_1", "pre-rewind"))
	require.ErrorIs(t, err, ErrCheckpointNotFound)

	same := CheckpointRef("tsk_val", "dsp_1", "pre")
	_, err = maker.RestoreCheckpoint(t.Context(), wt, same, same)
	require.ErrorContains(t, err, "must differ")
}
