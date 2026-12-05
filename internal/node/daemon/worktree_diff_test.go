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

func TestDaemonWorktreeDiffAndConfinement(t *testing.T) {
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
	gitCmd("checkout", "-q", "-b", "hyp/tsk_1")
	require.NoError(t, os.WriteFile(filepath.Join(wt, "f.txt"), []byte("one\ntwo\n"), 0o600))
	gitCmd("add", "f.txt")
	gitCmd("commit", "-q", "-m", "branch edit")

	d := &Daemon{
		cfg:    Config{WorktreeRoot: wtRoot, WorktreeDiff: worktree.Maker{Root: root}},
		logger: slog.New(slog.DiscardHandler),
	}

	// Reject paths outside WorktreeRoot.
	outside := d.worktreeDiff(t.Context(), nodeproto.WorktreeDiffRequest{
		Worktree: t.TempDir(),
		BaseRef:  "main",
	})
	require.NotNil(t, outside.Error)
	assert.Equal(t, nodeproto.WorktreeDiffErrInvalidPath, outside.Error.Code)

	// Missing worktree maps to WorktreeDiffErrGone.
	gone := d.worktreeDiff(t.Context(), nodeproto.WorktreeDiffRequest{
		Worktree: filepath.Join(wtRoot, "run_1", "missing"),
		BaseRef:  "main",
	})
	require.NotNil(t, gone.Error)
	assert.Equal(t, nodeproto.WorktreeDiffErrGone, gone.Error.Code)

	// Traversal relative path maps to WorktreeDiffErrInvalidPath.
	badPath := d.worktreeDiff(t.Context(), nodeproto.WorktreeDiffRequest{
		Worktree: wt,
		BaseRef:  "main",
		Path:     "../escape",
	})
	require.NotNil(t, badPath.Error)
	assert.Equal(t, nodeproto.WorktreeDiffErrInvalidPath, badPath.Error.Code)

	// Branch diff succeeds inside WorktreeRoot.
	res := d.worktreeDiff(t.Context(), nodeproto.WorktreeDiffRequest{
		Worktree: wt,
		BaseRef:  "main",
		Scope:    nodeproto.WorktreeDiffScopeBranch,
	})
	require.Nil(t, res.Error)
	assert.Equal(t, "main", res.BaseRef)
	assert.Equal(t, "hyp/tsk_1", res.HeadRef)
	assert.NotEmpty(t, res.MergeBase)
	require.Len(t, res.Files, 1)
	assert.Equal(t, "f.txt", res.Files[0].Path)
	assert.Equal(t, worktree.WorktreeDiffChangeModified, res.Files[0].ChangeType)
	assert.Contains(t, res.Patch, "+two")
}
