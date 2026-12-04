package clientcli

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

type cliFakeCheckpointRPC struct{}

func (cliFakeCheckpointRPC) DiffCheckpoints(
	_ context.Context, _, _, _, _ string, _ int,
) (orchestration.CheckpointDiff, error) {
	return orchestration.CheckpointDiff{}, nil
}

func (cliFakeCheckpointRPC) RestoreCheckpoint(
	_ context.Context, _, _, _, preRewindRef string,
) (orchestration.RestoreCheckpointResult, error) {
	return orchestration.RestoreCheckpointResult{
		TargetCommitOID: "1111111111111111111111111111111111111111",
		PreRewindRef:    preRewindRef,
		PreRewindOID:    "9999999999999999999999999999999999999999",
	}, nil
}

func TestTasksCheckpointsAndRewind(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.svc.WithCheckpointRPC(cliFakeCheckpointRPC{})
	w.login(t, bearertoken.Coordinator)

	var run openapi.Run
	w.jsonCmd(t, &run, "", "runs", "create", "--repo", "acme/app", "checkpoints cli")

	var tasks openapi.TaskList
	w.jsonCmd(t, &tasks, "", "tasks", "create", run.Id, "--spec", "implement checkpoints")
	require.Len(t, tasks.Data, 1)
	taskID := tasks.Data[0].Id

	// Schedule and run a dispatch that reports pre and post checkpoints.
	node, _, err := w.svc.AddNode(t.Context(), "box", 0)
	require.NoError(t, err)
	require.NoError(t, w.svc.NodeHello(t.Context(), node.ID, orchestration.Hello{
		WorktreeRoot: "/srv/wt",
		Runtimes:     []orchestration.RuntimeInfo{{Runtime: "claude"}},
		System:       orchestration.SystemInfo{CPUs: 8, MemoryBytes: 16 << 30},
	}))
	_, err = w.svc.AddTokenAccount(t.Context(), "claude", "personal", func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	scheduled, err := w.svc.Schedule(t.Context())
	require.NoError(t, err)
	require.Len(t, scheduled.Created, 1)
	dispatchID := scheduled.Created[0]

	call := orchestration.NodeCall{NodeID: node.ID, DispatchID: dispatchID, RequestID: "req-acc"}
	accepted, err := w.svc.AcceptDispatch(t.Context(), call)
	require.NoError(t, err)
	call.Epoch = accepted.Epoch

	startCall := call
	startCall.RequestID = "req-start"
	startCall.Checkpoint = &orchestration.ReportedCheckpoint{
		Phase:     orchestration.CheckpointPhasePre,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/pre", taskID, dispatchID),
		CommitOID: "1111111111111111111111111111111111111111",
		HeadOID:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	require.NoError(t, w.svc.ReportStarted(t.Context(), startCall, "pid:1@1", "sess_1"))

	finCall := call
	finCall.RequestID = "req-fin"
	finCall.Checkpoint = &orchestration.ReportedCheckpoint{
		Phase:     orchestration.CheckpointPhasePost,
		RefName:   fmt.Sprintf("refs/hypomnema/checkpoints/%s/%s/post", taskID, dispatchID),
		CommitOID: "2222222222222222222222222222222222222222",
		HeadOID:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	require.NoError(t, w.svc.ReportFinished(t.Context(), finCall, orchestration.Outcome{
		Result: orchestration.Result{Summary: "done"},
	}))

	// JSON list.
	var list openapi.TaskCheckpointList
	w.jsonCmd(t, &list, "", "tasks", "checkpoints", taskID)
	require.Len(t, list.Data, 2)
	assert.Equal(t, openapi.TaskCheckpointPhasePre, list.Data[0].Phase)
	assert.Equal(t, openapi.TaskCheckpointPhasePost, list.Data[1].Phase)

	// Text list.
	textOut, err := w.cmd(t, "tasks", "checkpoints", taskID)
	require.NoError(t, err)
	assert.Contains(t, textOut, "\tpre\tready\t11111111\t")
	assert.Contains(t, textOut, "\tpost\tready\t22222222\t")

	// Invalid checkpoint_id -> ErrUsage.
	_, err = w.cmd(t, "tasks", "rewind", taskID, "not-a-number")
	require.ErrorIs(t, err, ErrUsage)

	// Rewind with --json.
	preID := strconv.FormatInt(list.Data[0].Id, 10)
	var rewound openapi.TaskRewindResult
	w.jsonCmd(t, &rewound, "", "tasks", "rewind", taskID, preID)
	assert.Equal(t, taskID, rewound.TaskId)
	assert.Equal(t, list.Data[0].Id, rewound.TargetCheckpoint.Id)
	assert.Equal(t, openapi.TaskCheckpointPhasePreRewind, rewound.UndoCheckpoint.Phase)

	// Human-readable rewind (undo by rewinding to pre_rewind checkpoint).
	undoID := strconv.FormatInt(rewound.UndoCheckpoint.Id, 10)
	rewindOut, err := w.cmd(t, "tasks", "rewind", taskID, undoID)
	require.NoError(t, err)
	assert.Contains(t, rewindOut, "rewound task "+taskID)
	assert.Contains(t, rewindOut, "undo checkpoint #")
}
