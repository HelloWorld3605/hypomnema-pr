package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestSupervisorCaptureTurnCheckpoint(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	root := t.TempDir()
	wt := filepath.Join(root, "wt")
	require.NoError(t, os.MkdirAll(wt, 0o700))
	gitRun(t, wt, "init", "-q", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(wt, "app.txt"), []byte("v1\n"), 0o600))
	gitRun(t, wt, "add", "app.txt")
	gitRun(t, wt, "commit", "-q", "-m", "initial")
	headSHA := gitRun(t, wt, "rev-parse", "HEAD")

	sup := newTestSupervisor(t, &Supervisor{
		Home:      root,
		Worktrees: worktree.Maker{Root: root},
	})

	offer := nodeproto.Offer{
		DispatchID: "dsp_1",
		TaskID:     "tsk_1",
		Repo:       "owner/repo",
		Worktree:   wt,
	}

	pre := sup.captureTurnCheckpoint(t.Context(), "dsp_1", offer, "pre")
	require.NotNil(t, pre)
	assert.Equal(t, "pre", pre.Phase)
	assert.Equal(t, worktree.CheckpointRef("tsk_1", "dsp_1", "pre"), pre.Ref)
	assert.NotEmpty(t, pre.CommitOID)
	assert.Equal(t, headSHA, pre.HeadOID)

	// Simulate worker edits and untracked file during the turn.
	require.NoError(t, os.WriteFile(filepath.Join(wt, "app.txt"), []byte("v1\nv2\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(wt, "new.txt"), []byte("hello\n"), 0o600))

	post := sup.captureTurnCheckpoint(t.Context(), "dsp_1", offer, "post")
	require.NotNil(t, post)
	assert.Equal(t, "post", post.Phase)
	assert.Equal(t, worktree.CheckpointRef("tsk_1", "dsp_1", "post"), post.Ref)
	assert.NotEqual(t, pre.CommitOID, post.CommitOID)
	assert.Equal(t, headSHA, post.HeadOID)

	// HEAD must never be moved by checkpoint capture.
	assert.Equal(t, headSHA, gitRun(t, wt, "rev-parse", "HEAD"))

	diff, err := sup.Worktrees.DiffCheckpoints(t.Context(), wt, pre.Ref, post.Ref, 0)
	require.NoError(t, err)
	assert.Len(t, diff.Files, 2)
	assert.Contains(t, diff.Patch, "+v2")
	assert.Contains(t, diff.Patch, "+hello")

	// Best-effort: non-repo offer returns nil without error.
	noRepo := offer
	noRepo.Repo = ""
	assert.Nil(t, sup.captureTurnCheckpoint(t.Context(), "dsp_1", noRepo, "pre"))

	// Best-effort: non-git directory returns nil without failing.
	notGit := offer
	notGit.Worktree = t.TempDir()
	assert.Nil(t, sup.captureTurnCheckpoint(t.Context(), "dsp_1", notGit, "pre"))
}
