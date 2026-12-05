package orchestration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeWorktreeDiffRPC struct {
	lastNodeID   string
	lastWorktree string
	lastBaseRef  string
	lastOpts     WorktreeDiffOptions
	res          WorktreeDiff
	err          error
}

func (f *fakeWorktreeDiffRPC) DiffWorktree(
	_ context.Context, nodeID, worktree, baseRef string, opts WorktreeDiffOptions,
) (WorktreeDiff, error) {
	f.lastNodeID = nodeID
	f.lastWorktree = worktree
	f.lastBaseRef = baseRef
	f.lastOpts = opts
	if f.err != nil {
		return WorktreeDiff{}, f.err
	}
	return f.res, nil
}

func TestDiffTaskWorktree(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	// Unconfigured RPC returns ErrUnavailable.
	_, err := w.s.DiffTaskWorktree(ctx, "tsk_any", WorktreeDiffOptions{})
	require.ErrorIs(t, err, ErrUnavailable)

	rpc := &fakeWorktreeDiffRPC{
		res: WorktreeDiff{
			BaseRef:   "main",
			HeadRef:   "hyp/tsk_1",
			MergeBase: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Patch:     "diff --git a/a.go b/a.go\n+hi\n",
			Files: []WorktreeDiffFile{
				{Path: "a.go", ChangeType: WorktreeDiffChangeModified, Additions: 1},
			},
		},
	}
	w.s.WithWorktreeDiffRPC(rpc)

	// Invalid scope returns ErrInvalid.
	_, err = w.s.DiffTaskWorktree(ctx, "tsk_any", WorktreeDiffOptions{Scope: "bogus"})
	require.ErrorIs(t, err, ErrInvalid)

	// Non-repo Run returns ErrConflict.
	plainRun, err := w.s.CreateRun(ctx, NewRun{Objective: "no repo", CreatedBy: "owner"})
	require.NoError(t, err)
	plainTasks, err := w.s.CreateTasks(ctx, plainRun.ID, []NewTask{{Ref: "a", Profile: "implementer", Spec: "work"}})
	require.NoError(t, err)
	_, err = w.s.DiffTaskWorktree(ctx, plainTasks[0].ID, WorktreeDiffOptions{})
	require.ErrorIs(t, err, ErrConflict)

	// Repo-backed Task with a managed worktree forwards nodeID, worktree, run base, and options.
	run, err := w.s.CreateRun(ctx, NewRun{
		Objective: "diff task",
		Repo:      "owner/repo",
		Base:      "develop",
		CreatedBy: "owner",
	})
	require.NoError(t, err)
	tasks, err := w.s.CreateTasks(ctx, run.ID, []NewTask{{Ref: "impl", Profile: "implementer", Spec: "code"}})
	require.NoError(t, err)
	task := tasks[0]
	d := w.dispatch(task.ID)

	got, err := w.s.DiffTaskWorktree(ctx, task.ID, WorktreeDiffOptions{
		Path:         "a.go",
		MetadataOnly: true,
		MaxBytes:     2048,
	})
	require.NoError(t, err)
	assert.Equal(t, d.NodeID, rpc.lastNodeID)
	assert.NotEmpty(t, rpc.lastWorktree)
	assert.Equal(t, "develop", rpc.lastBaseRef)
	assert.Equal(t, WorktreeDiffScopeBranch, rpc.lastOpts.Scope)
	assert.Equal(t, "a.go", rpc.lastOpts.Path)
	assert.True(t, rpc.lastOpts.MetadataOnly)
	assert.Equal(t, 2048, rpc.lastOpts.MaxBytes)
	assert.Equal(t, rpc.res, got)
}
