package orchestration

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeCheckpointRPC struct {
	diffFn    func(ctx context.Context, nodeID, worktree, fromRef, toRef string, maxBytes int) (CheckpointDiff, error)
	restoreFn func(ctx context.Context, nodeID, worktree, targetRef, preRewindRef string) (RestoreCheckpointResult, error)

	lastDiff struct {
		nodeID, worktree, fromRef, toRef string
		maxBytes                         int
	}
	lastRestore struct {
		nodeID, worktree, targetRef, preRewindRef string
	}
}

func (f *fakeCheckpointRPC) DiffCheckpoints(
	ctx context.Context, nodeID, worktree, fromRef, toRef string, maxBytes int,
) (CheckpointDiff, error) {
	f.lastDiff.nodeID = nodeID
	f.lastDiff.worktree = worktree
	f.lastDiff.fromRef = fromRef
	f.lastDiff.toRef = toRef
	f.lastDiff.maxBytes = maxBytes
	if f.diffFn != nil {
		return f.diffFn(ctx, nodeID, worktree, fromRef, toRef, maxBytes)
	}
	return CheckpointDiff{}, nil
}

func (f *fakeCheckpointRPC) RestoreCheckpoint(
	ctx context.Context, nodeID, worktree, targetRef, preRewindRef string,
) (RestoreCheckpointResult, error) {
	f.lastRestore.nodeID = nodeID
	f.lastRestore.worktree = worktree
	f.lastRestore.targetRef = targetRef
	f.lastRestore.preRewindRef = preRewindRef
	if f.restoreFn != nil {
		return f.restoreFn(ctx, nodeID, worktree, targetRef, preRewindRef)
	}
	return RestoreCheckpointResult{
		TargetCommitOID: "aaaa1111bbbb2222cccc3333dddd4444eeee5555",
		PreRewindRef:    preRewindRef,
		PreRewindOID:    "9999888877776666555544443333222211110000",
	}, nil
}

func newRepoTask(t *testing.T, w *world) (Run, Task) {
	t.Helper()
	run, err := w.s.CreateRun(t.Context(), NewRun{
		Objective: "checkpoint test", Repo: "owner/repo", CreatedBy: "owner",
	})
	require.NoError(t, err)
	w.run = run
	task := w.tasks(NewTask{Ref: "impl", Profile: "implementer", Spec: "implement"})[0]
	return run, task
}

func TestListTaskCheckpointsAndReportPersistence(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	_, task := newRepoTask(t, w)

	d := w.dispatch(task.ID)
	call := w.accept(d)

	startCall := w.again(call)
	startCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePre,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", task.ID, d.ID),
		CommitOID: "1111111111111111111111111111111111111111",
		HeadOID:   "0000000000000000000000000000000000000001",
	}
	require.NoError(t, w.s.ReportStarted(ctx, startCall, "pid:1", "sess_1"))
	// Replaying the same request ID is idempotent and does not duplicate rows.
	require.NoError(t, w.s.ReportStarted(ctx, startCall, "pid:1", "sess_1"))

	finCall := w.again(call)
	finCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePost,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", task.ID, d.ID),
		CommitOID: "2222222222222222222222222222222222222222",
		HeadOID:   "0000000000000000000000000000000000000002",
	}
	require.NoError(t, w.s.ReportFinished(ctx, finCall, Outcome{
		Result: Result{Summary: "done"},
	}))

	cps, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, cps, 2)

	assert.Equal(t, CheckpointPhasePre, cps[0].Phase)
	assert.Equal(t, d.ID, cps[0].DispatchID)
	assert.Equal(t, "1111111111111111111111111111111111111111", cps[0].CommitOID)
	assert.Equal(t, "0000000000000000000000000000000000000001", cps[0].HeadOID)
	assert.Equal(t, CheckpointStatusReady, cps[0].Status)

	assert.Equal(t, CheckpointPhasePost, cps[1].Phase)
	assert.Equal(t, "2222222222222222222222222222222222222222", cps[1].CommitOID)
	assert.Equal(t, "0000000000000000000000000000000000000002", cps[1].HeadOID)
	assert.Equal(t, CheckpointStatusReady, cps[1].Status)
	assert.Less(t, cps[0].ID, cps[1].ID)
}

func TestRewindTaskRefusesActiveDispatch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	rpc := &fakeCheckpointRPC{}
	w.s.WithCheckpointRPC(rpc)

	_, task := newRepoTask(t, w)
	d := w.dispatch(task.ID)
	call := w.accept(d)

	startCall := w.again(call)
	startCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePre,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", task.ID, d.ID),
		CommitOID: "1111111111111111111111111111111111111111",
		HeadOID:   "0000000000000000000000000000000000000001",
	}
	require.NoError(t, w.s.ReportStarted(ctx, startCall, "pid:1", "sess_1"))

	cps, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, cps, 1)

	// Running dispatch must block rewind.
	_, err = w.s.RewindTask(ctx, task.ID, cps[0].ID)
	require.ErrorIs(t, err, ErrConflict)
	assert.Empty(t, rpc.lastRestore.targetRef, "RPC must not be called while a dispatch is active")

	// Stopping dispatch must also block rewind.
	require.NoError(t, w.s.CancelTask(ctx, task.ID))
	_, err = w.s.RewindTask(ctx, task.ID, cps[0].ID)
	require.ErrorIs(t, err, ErrConflict)

	// Once stopped (settled), rewind succeeds.
	stopCall := w.again(call)
	stopCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePost,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", task.ID, d.ID),
		CommitOID: "2222222222222222222222222222222222222222",
		HeadOID:   "0000000000000000000000000000000000000001",
	}
	require.NoError(t, w.s.ReportStopped(ctx, stopCall))

	res, err := w.s.RewindTask(ctx, task.ID, cps[0].ID)
	require.NoError(t, err)
	assert.Equal(t, cps[0].ID, res.TargetCheckpoint.ID)
	assert.Equal(t, CheckpointPhasePreRewind, res.UndoCheckpoint.Phase)
	assert.Equal(t, CheckpointStatusReady, res.UndoCheckpoint.Status)
}

func TestRewindTaskMarksStaleRecordsUndoAndAppendsNotice(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	rpc := &fakeCheckpointRPC{}
	w.s.WithCheckpointRPC(rpc)

	_, task := newRepoTask(t, w)

	// Dispatch 1: pre + post (succeeds).
	d1 := w.dispatch(task.ID)
	c1 := w.accept(d1)
	s1 := w.again(c1)
	s1.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePre,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", task.ID, d1.ID),
		CommitOID: "aaaa000000000000000000000000000000000001",
		HeadOID:   "0000000000000000000000000000000000000001",
	}
	require.NoError(t, w.s.ReportStarted(ctx, s1, "pid:1", "sess_1"))
	f1 := w.again(c1)
	f1.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePost,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", task.ID, d1.ID),
		CommitOID: "aaaa000000000000000000000000000000000002",
		HeadOID:   "0000000000000000000000000000000000000002",
	}
	require.NoError(t, w.s.ReportFinished(ctx, f1, Outcome{Result: Result{Summary: "turn 1"}}))

	// Follow-up -> Dispatch 2: pre + post (succeeds).
	_, err := w.s.FollowUpTask(ctx, task.ID, "owner", "turn 2")
	require.NoError(t, err)
	d2, err := w.s.CreateDispatch(ctx, task.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	c2 := w.accept(d2)
	s2 := w.again(c2)
	s2.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePre,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", task.ID, d2.ID),
		CommitOID: "bbbb000000000000000000000000000000000003",
		HeadOID:   "0000000000000000000000000000000000000002",
	}
	require.NoError(t, w.s.ReportStarted(ctx, s2, "pid:2", "sess_1"))
	f2 := w.again(c2)
	f2.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePost,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", task.ID, d2.ID),
		CommitOID: "bbbb000000000000000000000000000000000004",
		HeadOID:   "0000000000000000000000000000000000000003",
	}
	require.NoError(t, w.s.ReportFinished(ctx, f2, Outcome{Result: Result{Summary: "turn 2"}}))

	before, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, before, 4)

	// Rewind to checkpoint #2 (d1 post).
	res, err := w.s.RewindTask(ctx, task.ID, before[1].ID)
	require.NoError(t, err)
	assert.False(t, res.AlreadyPushed)
	assert.Equal(t, before[1].ID, res.TargetCheckpoint.ID)
	assert.Equal(t, CheckpointPhasePreRewind, res.UndoCheckpoint.Phase)
	assert.Equal(t, CheckpointStatusReady, res.UndoCheckpoint.Status)
	assert.True(t, strings.HasPrefix(rpc.lastRestore.preRewindRef, "refs/hypomnema/checkpoints/"+task.ID+"/"))
	assert.True(t, strings.HasSuffix(rpc.lastRestore.preRewindRef, "/pre-rewind"))

	after, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, after, 5)
	assert.Equal(t, CheckpointStatusReady, after[0].Status)
	assert.Equal(t, CheckpointStatusReady, after[1].Status)
	assert.Equal(t, CheckpointStatusStale, after[2].Status)
	assert.Equal(t, CheckpointStatusStale, after[3].Status)
	assert.Equal(t, CheckpointPhasePreRewind, after[4].Phase)
	assert.Equal(t, CheckpointStatusReady, after[4].Status)

	page, err := w.s.ListItems(ctx, d2.ID, 0, 0, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	assert.Equal(t, ItemNotice, page.Items[0].Kind)
	assert.Contains(t, page.Items[0].Text, fmt.Sprintf("#%d", before[1].ID))
	assert.Contains(t, page.Items[0].Text, fmt.Sprintf("#%d", res.UndoCheckpoint.ID))
}

func TestRewindTaskAlreadyPushedFlag(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	rpc := &fakeCheckpointRPC{}
	w.s.WithCheckpointRPC(rpc)

	_, task := newRepoTask(t, w)
	d := w.dispatch(task.ID)
	call := w.accept(d)

	const (
		sha0 = "0000000000000000000000000000000000000000"
		sha1 = "1234567890abcdef1234567890abcdef12345678"
	)

	sCall := w.again(call)
	sCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePre,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", task.ID, d.ID),
		CommitOID: "aaaa111111111111111111111111111111111111",
		HeadOID:   sha0,
	}
	require.NoError(t, w.s.ReportStarted(ctx, sCall, "pid:1", "sess_1"))

	require.NoError(t, w.s.RecordPublishedHead(ctx, w.again(call), PublishedHead{
		Branch: "hyp/" + task.ID,
		SHA:    sha1,
	}))

	fCall := w.again(call)
	fCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePost,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", task.ID, d.ID),
		CommitOID: "bbbb222222222222222222222222222222222222",
		HeadOID:   sha1,
	}
	require.NoError(t, w.s.ReportFinished(ctx, fCall, Outcome{Result: Result{Summary: "pushed"}}))

	cps, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, cps, 2)

	// Rewinding to pre (before pushed commit sha1) reports already_pushed = true.
	resPre, err := w.s.RewindTask(ctx, task.ID, cps[0].ID)
	require.NoError(t, err)
	assert.True(t, resPre.AlreadyPushed)

	// Rewinding to post (at pushed commit sha1, captured after push) reports already_pushed = false.
	resPost, err := w.s.RewindTask(ctx, task.ID, cps[1].ID)
	require.NoError(t, err)
	assert.False(t, resPost.AlreadyPushed)
}

func TestDiffTaskCheckpointsAndMissingStatus(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	rpc := &fakeCheckpointRPC{
		diffFn: func(_ context.Context, _, _, _, _ string, _ int) (CheckpointDiff, error) {
			return CheckpointDiff{
				Patch: "diff --git a/a.txt b/a.txt\n+hello\n",
				Files: []CheckpointFile{{Path: "a.txt", Additions: 1}},
			}, nil
		},
	}
	w.s.WithCheckpointRPC(rpc)

	_, task := newRepoTask(t, w)
	d := w.dispatch(task.ID)
	call := w.accept(d)
	sCall := w.again(call)
	sCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePre,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", task.ID, d.ID),
		CommitOID: "1111111111111111111111111111111111111111",
	}
	require.NoError(t, w.s.ReportStarted(ctx, sCall, "pid:1", "sess_1"))
	fCall := w.again(call)
	fCall.Checkpoint = &ReportedCheckpoint{
		Phase:     CheckpointPhasePost,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", task.ID, d.ID),
		CommitOID: "2222222222222222222222222222222222222222",
	}
	require.NoError(t, w.s.ReportFinished(ctx, fCall, Outcome{Result: Result{Summary: "done"}}))

	cps, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, cps, 2)

	diff, err := w.s.DiffTaskCheckpoints(ctx, task.ID, cps[0].ID, cps[1].ID, 8192)
	require.NoError(t, err)
	assert.Equal(t, cps[0].RefName, rpc.lastDiff.fromRef)
	assert.Equal(t, cps[1].RefName, rpc.lastDiff.toRef)
	assert.Equal(t, 8192, rpc.lastDiff.maxBytes)
	assert.Len(t, diff.Files, 1)
	assert.Contains(t, diff.Patch, "+hello")

	// If the node says the ref is missing, RewindTask marks the checkpoint missing and returns ErrNotFound.
	rpc.restoreFn = func(_ context.Context, _, _, _, _ string) (RestoreCheckpointResult, error) {
		return RestoreCheckpointResult{}, fmt.Errorf("%w: gone", ErrNotFound)
	}
	_, err = w.s.RewindTask(ctx, task.ID, cps[0].ID)
	require.ErrorIs(t, err, ErrNotFound)

	updated, err := w.s.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	assert.Equal(t, CheckpointStatusMissing, updated[0].Status)
}
