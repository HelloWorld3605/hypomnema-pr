package clientcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

func TestTasksSend(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.login(t, bearertoken.Coordinator)

	var run openapi.Run
	w.jsonCmd(t, &run, "", "runs", "create", "--repo", "acme/app", "live messaging")

	var tasks openapi.TaskList
	w.jsonCmd(t, &tasks, "", "tasks", "create", run.Id, "--spec", "implement feature")
	require.Len(t, tasks.Data, 1)
	taskID := tasks.Data[0].Id

	wk := startWorker(t, w)

	// Empty message fails with ErrUsage.
	_, err := w.cmd(t, "tasks", "send", taskID)
	require.ErrorIs(t, err, ErrUsage)

	// Inline message with --mode steer, --client-msg-id, and --json.
	var first openapi.TaskMessage
	w.jsonCmd(t, &first, "", "tasks", "send", taskID, "--mode", "steer", "--client-msg-id", "msg-key-1",
		"please", "check", "edge", "cases")
	assert.Equal(t, taskID, first.TaskId)
	assert.Equal(t, "please check edge cases", first.Body)
	assert.Equal(t, openapi.TaskMessageModeSteer, first.Mode)
	assert.Equal(t, openapi.TaskMessagePending, first.Status)
	assert.Equal(t, openapi.TaskMessageSenderCoordinator, first.SenderKind)
	assert.Equal(t, "msg-key-1", val(first.ClientMsgId))

	// Replaying with the same --client-msg-id returns the same message.
	var replay openapi.TaskMessage
	w.jsonCmd(t, &replay, "", "tasks", "send", taskID, "--mode", "steer", "--client-msg-id", "msg-key-1",
		"please check edge cases")
	assert.Equal(t, first.Id, replay.Id)

	// Reading message from stdin with "-".
	var fromDash openapi.TaskMessage
	w.jsonCmd(t, &fromDash, "message from dash stdin\n", "tasks", "send", taskID, "-")
	assert.Equal(t, "message from dash stdin", fromDash.Body)
	assert.Equal(t, openapi.TaskMessageModeAuto, fromDash.Mode)

	// Reading message from stdin with "--message-file -".
	var fromFile openapi.TaskMessage
	w.jsonCmd(t, &fromFile, "message from flag stdin\n", "tasks", "send", taskID, "--message-file", "-",
		"--mode", "follow_up")
	assert.Equal(t, "message from flag stdin", fromFile.Body)
	assert.Equal(t, openapi.TaskMessageModeFollowUp, fromFile.Mode)

	// Human-readable output for a running task.
	out, err := w.cmd(t, "tasks", "send", taskID, "plain text steer")
	require.NoError(t, err)
	assert.Contains(t, out, "sent to task "+taskID)
	assert.Contains(t, out, "pending, mode auto")

	// Ack all pending messages and finish the worker, then verify promoted_followup output.
	msgs, err := w.svc.ListTaskMessages(t.Context(), taskID)
	require.NoError(t, err)
	for _, m := range msgs {
		require.NoError(t, w.svc.AckMessage(t.Context(), wk.next(), m.ID, false, ""))
	}

	wk.succeed(t, w)

	out, err = w.cmd(t, "tasks", "send", taskID, "one more tweak")
	require.NoError(t, err)
	assert.Contains(t, out, "sent to task "+taskID)
	assert.Contains(t, out, "promoted_followup, follow-up ")
}
