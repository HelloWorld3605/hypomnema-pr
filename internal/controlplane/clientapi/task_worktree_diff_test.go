package clientapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

type fakeWorktreeDiffRPC struct {
	lastBaseRef string
	lastOpts    orchestration.WorktreeDiffOptions
	res         orchestration.WorktreeDiff
	err         error
}

func (f *fakeWorktreeDiffRPC) DiffWorktree(
	_ context.Context, _, _, baseRef string, opts orchestration.WorktreeDiffOptions,
) (orchestration.WorktreeDiff, error) {
	f.lastBaseRef = baseRef
	f.lastOpts = opts
	if f.err != nil {
		return orchestration.WorktreeDiff{}, f.err
	}
	return f.res, nil
}

func TestGetTaskDiff(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	rpc := &fakeWorktreeDiffRPC{
		res: orchestration.WorktreeDiff{
			BaseRef:    "main",
			HeadRef:    "hyp/tsk_1",
			MergeBase:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Patch:      "diff --git a/main.go b/main.go\n+hello\n",
			Truncated:  false,
			Incomplete: false,
			Files: []orchestration.WorktreeDiffFile{
				{
					Path:         "main.go",
					PreviousPath: "old.go",
					ChangeType:   orchestration.WorktreeDiffChangeRenameChanged,
					Additions:    5,
					Deletions:    2,
					Binary:       false,
				},
			},
		},
	}
	w.svc.WithWorktreeDiffRPC(rpc)

	owner, _ := w.token("owner", bearertoken.Owner)
	coord, coordTok := w.token("laptop", bearertoken.Coordinator)
	w.srv.WithRunCoordinator(coordTok.Name)
	other, _ := w.token("other", bearertoken.Coordinator)

	repo := "owner/repo"
	base := "main"
	runResp, err := coord.CreateRunWithResponse(ctx, nil, openapi.NewRun{
		Objective: "review diff",
		Repo:      &repo,
		Base:      &base,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, runResp.StatusCode(), string(runResp.Body))

	node, _, err := w.svc.AddNode(ctx, "box", 0)
	require.NoError(t, err)
	require.NoError(t, w.svc.NodeHello(ctx, node.ID, orchestration.Hello{
		WorktreeRoot: "/srv/wt",
		Runtimes:     []orchestration.RuntimeInfo{{Runtime: "claude"}},
		System:       orchestration.SystemInfo{CPUs: 8, MemoryBytes: 16 << 30},
	}))
	_, err = w.svc.AddTokenAccount(ctx, "claude", "personal", func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	tasksResp, err := coord.CreateTasksWithResponse(ctx, runResp.JSON201.Id, nil, openapi.NewTasks{
		Tasks: []openapi.NewTask{{Ref: "impl", Spec: "implement"}},
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, tasksResp.StatusCode(), string(tasksResp.Body))
	taskID := tasksResp.JSON201.Data[0].Id

	scheduled, err := w.svc.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, scheduled.Created, 1)

	// Unrelated coordinator is denied (scopeTask).
	denied, err := other.GetTaskDiffWithResponse(ctx, taskID, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, denied.StatusCode())

	// Owner succeeds and query params are forwarded.
	scope := openapi.TaskWorktreeDiffScope("working_tree")
	filePath := "main.go"
	metaOnly := true
	maxBytes := 4096
	okResp, err := owner.GetTaskDiffWithResponse(ctx, taskID, &openapi.GetTaskDiffParams{
		Scope:        &scope,
		Path:         &filePath,
		MetadataOnly: &metaOnly,
		MaxBytes:     &maxBytes,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, okResp.StatusCode(), string(okResp.Body))
	require.NotNil(t, okResp.JSON200)
	assert.Equal(t, "main", rpc.lastBaseRef)
	assert.Equal(t, orchestration.WorktreeDiffScopeWorkingTree, rpc.lastOpts.Scope)
	assert.Equal(t, "main.go", rpc.lastOpts.Path)
	assert.True(t, rpc.lastOpts.MetadataOnly)
	assert.Equal(t, 4096, rpc.lastOpts.MaxBytes)
	assert.Equal(t, "main", okResp.JSON200.BaseRef)
	assert.Equal(t, "hyp/tsk_1", okResp.JSON200.HeadRef)
	require.NotNil(t, okResp.JSON200.MergeBase)
	assert.Equal(t, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", *okResp.JSON200.MergeBase)
	require.Len(t, okResp.JSON200.Files, 1)
	assert.Equal(t, "main.go", okResp.JSON200.Files[0].Path)
	require.NotNil(t, okResp.JSON200.Files[0].PreviousPath)
	assert.Equal(t, "old.go", *okResp.JSON200.Files[0].PreviousPath)
	assert.Equal(t, openapi.TaskWorktreeDiffChangeType("rename-changed"), okResp.JSON200.Files[0].ChangeType)

	// Coordinator of the Run can also read the Task diff.
	coordResp, err := coord.GetTaskDiffWithResponse(ctx, taskID, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, coordResp.StatusCode())
}
