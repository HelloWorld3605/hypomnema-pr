package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

func TestSendTaskMessage(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newWorld(t)

	owner, ownerTok := w.token("owner", bearertoken.Owner)
	coord, coordTok := w.token("laptop", bearertoken.Coordinator)
	w.srv.WithRunCoordinator(coordTok.Name)
	other, _ := w.token("other", bearertoken.Coordinator)

	run := w.createRun(coord, "live messaging")

	node, _, err := w.svc.AddNode(ctx, "box", 0)
	require.NoError(t, err)
	require.NoError(t, w.svc.NodeHello(ctx, node.ID, orchestration.Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []orchestration.RuntimeInfo{{Runtime: "claude"}},
		System: orchestration.SystemInfo{CPUs: 8, MemoryBytes: 16 << 30},
	}))
	_, err = w.svc.AddTokenAccount(ctx, "claude", "personal", func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	tasks, err := coord.CreateTasksWithResponse(ctx, run.Id, nil, openapi.NewTasks{Tasks: []openapi.NewTask{
		{Ref: "a", Spec: "implement feature"},
		{Ref: "b", Spec: "wait on a", DependsOn: &[]string{"a"}},
	}})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, tasks.StatusCode(), string(tasks.Body))

	runningTaskID := tasks.JSON201.Data[0].Id
	queuedTaskID := tasks.JSON201.Data[1].Id

	scheduled, err := w.svc.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, scheduled.Created, 1)

	wk := &worker{call: orchestration.NodeCall{NodeID: node.ID, DispatchID: scheduled.Created[0]}}
	accepted, err := w.svc.AcceptDispatch(ctx, wk.next())
	require.NoError(t, err)

	wk.call.Epoch = accepted.Epoch
	require.NoError(t, w.svc.ReportStarted(ctx, wk.next(), "pid:1@1", "sess_1"))

	// Unrelated coordinator is forbidden.
	denied, err := other.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body: "stranger steer",
	})
	require.NoError(t, err)
	assert.Equal(t, openapi.Forbidden, errorCode(t, denied.Body, denied.StatusCode(), http.StatusForbidden))

	// Missing task -> 404.
	missing, err := owner.SendTaskMessageWithResponse(ctx, "task_missing", openapi.SendTaskMessageRequest{
		Body: "hello",
	})
	require.NoError(t, err)
	assert.Equal(t, openapi.NotFound, errorCode(t, missing.Body, missing.StatusCode(), http.StatusNotFound))

	// Empty body -> 400.
	empty, err := owner.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body: "   ",
	})
	require.NoError(t, err)
	assert.Equal(t, openapi.InvalidRequest, errorCode(t, empty.Body, empty.StatusCode(), http.StatusBadRequest))

	// Unknown mode -> 400 (OpenAPI schema validation).
	badMode := openapi.TaskMessageMode("bogus")
	invalid, err := owner.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body: "hello",
		Mode: &badMode,
	})
	require.NoError(t, err)
	assert.Equal(t, openapi.ValidationFailed, errorCode(t, invalid.Body, invalid.StatusCode(), http.StatusBadRequest))

	// Queued (not running) task -> 409.
	conflict, err := owner.SendTaskMessageWithResponse(ctx, queuedTaskID, openapi.SendTaskMessageRequest{
		Body: "too early",
	})
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, conflict.Body, conflict.StatusCode(), http.StatusConflict))

	// Owner sends a live steer with client_msg_id.
	steerMode := openapi.TaskMessageModeSteer
	clientID := "cli-msg-1"
	sent, err := owner.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body:        "check edge cases",
		Mode:        &steerMode,
		ClientMsgId: &clientID,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, sent.StatusCode(), string(sent.Body))
	require.NotNil(t, sent.JSON201)
	assert.Equal(t, runningTaskID, sent.JSON201.TaskId)
	assert.Equal(t, scheduled.Created[0], val(sent.JSON201.DispatchId))
	assert.Equal(t, openapi.TaskMessageSenderOwner, sent.JSON201.SenderKind)
	assert.Equal(t, ownerTok.ID, val(sent.JSON201.SenderId))
	assert.Equal(t, "check edge cases", sent.JSON201.Body)
	assert.Equal(t, openapi.TaskMessageModeSteer, sent.JSON201.Mode)
	assert.Equal(t, openapi.TaskMessagePending, sent.JSON201.Status)
	assert.Equal(t, clientID, val(sent.JSON201.ClientMsgId))

	// Idempotent replay with the same client_msg_id returns the exact same message.
	replay, err := owner.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body:        "check edge cases",
		Mode:        &steerMode,
		ClientMsgId: &clientID,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, replay.StatusCode(), string(replay.Body))
	require.NotNil(t, replay.JSON201)
	assert.Equal(t, sent.JSON201.Id, replay.JSON201.Id)
	assert.Equal(t, sent.JSON201.Seq, replay.JSON201.Seq)

	// Run's coordinator can also message the running task.
	coordSent, err := coord.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body: "add a regression test",
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, coordSent.StatusCode(), string(coordSent.Body))
	require.NotNil(t, coordSent.JSON201)
	assert.Equal(t, openapi.TaskMessageSenderCoordinator, coordSent.JSON201.SenderKind)
	assert.Equal(t, coordTok.ID, val(coordSent.JSON201.SenderId))
	assert.Equal(t, openapi.TaskMessageModeAuto, coordSent.JSON201.Mode)
	assert.Equal(t, openapi.TaskMessagePending, coordSent.JSON201.Status)

	// Ack both messages and finish the dispatch so the task succeeds.
	require.NoError(t, w.svc.AckMessage(ctx, wk.next(), sent.JSON201.Id, false, ""))
	require.NoError(t, w.svc.AckMessage(ctx, wk.next(), coordSent.JSON201.Id, false, ""))
	require.NoError(t, w.svc.ReportFinished(ctx, wk.next(), orchestration.Outcome{
		Result: orchestration.Result{Summary: "done"},
	}))

	// Explicit steer on a succeeded task -> 409.
	steerDone, err := coord.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body: "too late for steer",
		Mode: &steerMode,
	})
	require.NoError(t, err)
	assert.Equal(t, openapi.Conflict, errorCode(t, steerDone.Body, steerDone.StatusCode(), http.StatusConflict))

	// Default auto on a succeeded task promotes immediately to a follow-up.
	promoted, err := coord.SendTaskMessageWithResponse(ctx, runningTaskID, openapi.SendTaskMessageRequest{
		Body: "also update the changelog",
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, promoted.StatusCode(), string(promoted.Body))
	require.NotNil(t, promoted.JSON201)
	assert.Equal(t, openapi.TaskMessagePromotedFollowUp, promoted.JSON201.Status)
	assert.NotEmpty(t, val(promoted.JSON201.FollowUpId))
}
