package clientapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

type fakeCheckpointRPC struct {
	diffFn func(
		ctx context.Context, nodeID, worktree, fromRef, toRef string, maxBytes int,
	) (orchestration.CheckpointDiff, error)
	restoreFn func(
		ctx context.Context, nodeID, worktree, targetRef, preRewindRef string,
	) (orchestration.RestoreCheckpointResult, error)

	lastDiff struct {
		fromRef, toRef string
		maxBytes       int
	}
	lastRestore struct {
		targetRef, preRewindRef string
	}
}

func (f *fakeCheckpointRPC) DiffCheckpoints(
	ctx context.Context, nodeID, worktree, fromRef, toRef string, maxBytes int,
) (orchestration.CheckpointDiff, error) {
	f.lastDiff.fromRef = fromRef
	f.lastDiff.toRef = toRef
	f.lastDiff.maxBytes = maxBytes
	if f.diffFn != nil {
		return f.diffFn(ctx, nodeID, worktree, fromRef, toRef, maxBytes)
	}
	return orchestration.CheckpointDiff{
		Patch:     "diff --git a/main.go b/main.go\n+fmt.Println(\"hi\")\n",
		Truncated: false,
		Files: []orchestration.CheckpointFile{
			{Path: "main.go", Additions: 1, Deletions: 0, Binary: false},
		},
	}, nil
}

func (f *fakeCheckpointRPC) RestoreCheckpoint(
	ctx context.Context, nodeID, worktree, targetRef, preRewindRef string,
) (orchestration.RestoreCheckpointResult, error) {
	f.lastRestore.targetRef = targetRef
	f.lastRestore.preRewindRef = preRewindRef
	if f.restoreFn != nil {
		return f.restoreFn(ctx, nodeID, worktree, targetRef, preRewindRef)
	}
	return orchestration.RestoreCheckpointResult{
		TargetCommitOID: "1111111111111111111111111111111111111111",
		PreRewindRef:    preRewindRef,
		PreRewindOID:    "9999999999999999999999999999999999999999",
	}, nil
}

func TestTaskCheckpointsAndRewind(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	rpc := &fakeCheckpointRPC{}
	w.svc.WithCheckpointRPC(rpc)

	owner, _ := w.token("owner", bearertoken.Owner)
	coord, coordTok := w.token("laptop", bearertoken.Coordinator)
	w.srv.WithRunCoordinator(coordTok.Name)
	other, _ := w.token("other", bearertoken.Coordinator)

	repo := "acme/app"
	createdRun, err := coord.CreateRunWithResponse(ctx, nil, openapi.NewRun{
		Objective: "checkpoint api test",
		Repo:      &repo,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, createdRun.StatusCode(), string(createdRun.Body))
	run := createdRun.JSON201

	node, _, err := w.svc.AddNode(ctx, "box", 0)
	require.NoError(t, err)
	require.NoError(t, w.svc.NodeHello(ctx, node.ID, orchestration.Hello{
		WorktreeRoot: "/srv/wt",
		Runtimes:     []orchestration.RuntimeInfo{{Runtime: "claude"}},
		System:       orchestration.SystemInfo{CPUs: 8, MemoryBytes: 16 << 30},
	}))
	_, err = w.svc.AddTokenAccount(ctx, "claude", "personal", func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	tasksResp, err := coord.CreateTasksWithResponse(ctx, run.Id, nil, openapi.NewTasks{
		Tasks: []openapi.NewTask{{Ref: "a", Spec: "implement checkpoints"}},
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, tasksResp.StatusCode(), string(tasksResp.Body))
	taskID := tasksResp.JSON201.Data[0].Id

	scheduled, err := w.svc.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, scheduled.Created, 1)
	dispatchID := scheduled.Created[0]

	wk := &worker{call: orchestration.NodeCall{NodeID: node.ID, DispatchID: dispatchID}}
	accepted, err := w.svc.AcceptDispatch(ctx, wk.next())
	require.NoError(t, err)
	wk.call.Epoch = accepted.Epoch

	preRef := fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", taskID, dispatchID)
	startCall := wk.next()
	startCall.Checkpoint = &orchestration.ReportedCheckpoint{
		Phase:     orchestration.CheckpointPhasePre,
		RefName:   preRef,
		CommitOID: "1111111111111111111111111111111111111111",
		HeadOID:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	require.NoError(t, w.svc.ReportStarted(ctx, startCall, "pid:1@1", "sess_1"))

	// Unrelated coordinator is forbidden on all 3 endpoints.
	deniedList, err := other.ListTaskCheckpointsWithResponse(ctx, taskID)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, deniedList.Body, deniedList.StatusCode(), http.StatusForbidden))

	deniedDiff, err := other.DiffTaskCheckpointWithResponse(ctx, taskID, 1, nil)
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, deniedDiff.Body, deniedDiff.StatusCode(), http.StatusForbidden))

	deniedRewind, err := other.RewindTaskWithResponse(ctx, taskID, openapi.RewindTaskRequest{CheckpointId: 1})
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, deniedRewind.Body, deniedRewind.StatusCode(), http.StatusForbidden))

	// Missing task -> 404.
	missingList, err := owner.ListTaskCheckpointsWithResponse(ctx, "task_missing")
	require.NoError(t, err)
	assert.Equal(t, openapi.NotFound, errorCode(t, missingList.Body, missingList.StatusCode(), http.StatusNotFound))

	// List while running returns the pre checkpoint.
	listed, err := owner.ListTaskCheckpointsWithResponse(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	require.Len(t, listed.JSON200.Data, 1)
	preCP := listed.JSON200.Data[0]
	assert.Equal(t, openapi.TaskCheckpointPhasePre, preCP.Phase)
	assert.Equal(t, openapi.TaskCheckpointStatusReady, preCP.Status)

	// Rewind while dispatch is active -> 409 conflict.
	activeConflict, err := owner.RewindTaskWithResponse(ctx, taskID, openapi.RewindTaskRequest{
		CheckpointId: preCP.Id,
	})
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, activeConflict.Body, activeConflict.StatusCode(), http.StatusConflict))

	// Finish the dispatch with a post checkpoint.
	postRef := fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", taskID, dispatchID)
	finCall := wk.next()
	finCall.Checkpoint = &orchestration.ReportedCheckpoint{
		Phase:     orchestration.CheckpointPhasePost,
		RefName:   postRef,
		CommitOID: "2222222222222222222222222222222222222222",
		HeadOID:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	require.NoError(t, w.svc.ReportFinished(ctx, finCall, orchestration.Outcome{
		Result: orchestration.Result{Summary: "done"},
	}))

	// List now returns pre and post checkpoints.
	listed, err = coord.ListTaskCheckpointsWithResponse(ctx, taskID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	require.Len(t, listed.JSON200.Data, 2)
	postCP := listed.JSON200.Data[1]
	assert.Equal(t, openapi.TaskCheckpointPhasePost, postCP.Phase)

	// Diff post checkpoint without explicit `from` defaults to its matching pre checkpoint.
	maxBytes := 65536
	diffResp, err := owner.DiffTaskCheckpointWithResponse(ctx, taskID, postCP.Id, &openapi.DiffTaskCheckpointParams{
		MaxBytes: &maxBytes,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, diffResp.StatusCode(), string(diffResp.Body))
	require.NotNil(t, diffResp.JSON200)
	assert.Equal(t, preCP.Id, diffResp.JSON200.FromCheckpointId)
	assert.Equal(t, postCP.Id, diffResp.JSON200.ToCheckpointId)
	assert.Equal(t, preRef, rpc.lastDiff.fromRef)
	assert.Equal(t, postRef, rpc.lastDiff.toRef)
	assert.Equal(t, maxBytes, rpc.lastDiff.maxBytes)
	require.Len(t, diffResp.JSON200.Files, 1)
	assert.Equal(t, "main.go", diffResp.JSON200.Files[0].Path)
	assert.Contains(t, diffResp.JSON200.Patch, "+fmt.Println")

	// Missing checkpoint diff -> 404.
	missingDiff, err := owner.DiffTaskCheckpointWithResponse(ctx, taskID, 999999, nil)
	require.NoError(t, err)
	assert.Equal(t, openapi.NotFound, errorCode(t, missingDiff.Body, missingDiff.StatusCode(), http.StatusNotFound))

	// Rewind to pre checkpoint succeeds and creates a ready pre_rewind undo checkpoint.
	rewindResp, err := owner.RewindTaskWithResponse(ctx, taskID, openapi.RewindTaskRequest{
		CheckpointId: preCP.Id,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rewindResp.StatusCode(), string(rewindResp.Body))
	require.NotNil(t, rewindResp.JSON200)
	assert.Equal(t, taskID, rewindResp.JSON200.TaskId)
	assert.Equal(t, preCP.Id, rewindResp.JSON200.TargetCheckpoint.Id)
	assert.Equal(t, openapi.TaskCheckpointPhasePreRewind, rewindResp.JSON200.UndoCheckpoint.Phase)
	assert.Equal(t, openapi.TaskCheckpointStatusReady, rewindResp.JSON200.UndoCheckpoint.Status)
	assert.False(t, rewindResp.JSON200.AlreadyPushed)
	assert.Equal(t, preRef, rpc.lastRestore.targetRef)

	// Missing checkpoint rewind -> 404.
	missingRewind, err := owner.RewindTaskWithResponse(ctx, taskID, openapi.RewindTaskRequest{CheckpointId: 999999})
	require.NoError(t, err)
	assert.Equal(t, openapi.NotFound, errorCode(t, missingRewind.Body, missingRewind.StatusCode(), http.StatusNotFound))
}

func TestTaskCheckpointsNonRepoConflict(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)
	w.svc.WithCheckpointRPC(&fakeCheckpointRPC{})

	owner, _ := w.token("owner", bearertoken.Owner)
	run := w.createRun(owner, "no repo run")

	tasksResp, err := owner.CreateTasksWithResponse(ctx, run.Id, nil, openapi.NewTasks{
		Tasks: []openapi.NewTask{{Ref: "a", Spec: "non-repo task"}},
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, tasksResp.StatusCode(), string(tasksResp.Body))
	taskID := tasksResp.JSON201.Data[0].Id

	rewindResp, err := owner.RewindTaskWithResponse(ctx, taskID, openapi.RewindTaskRequest{CheckpointId: 1})
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, rewindResp.Body, rewindResp.StatusCode(), http.StatusConflict))
}
