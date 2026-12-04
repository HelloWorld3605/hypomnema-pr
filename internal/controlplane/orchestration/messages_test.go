package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSendTaskMessageActiveSteerAndAck(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "build feature"})[0]

	// Create and accept Dispatch (status = starting): message must wait in pending and NOT be sent before running.
	d, err := w.create(task.ID, DispatchSpec{
		NodeID: w.node.ID, Worktree: "/srv/wt/a", Runtime: "claude", AccountRef: "gateway",
	})
	require.NoError(t, err)
	c := w.accept(d)

	msg, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind:  SenderOwner,
		Body:        "Also add a health endpoint.",
		Mode:        MessageModeAuto,
		ClientMsgID: "cli-1",
	})
	require.NoError(t, err)
	assert.Equal(t, MessagePending, msg.Status)
	assert.Equal(t, d.ID, msg.DispatchID)

	// Idempotent retry with same client_msg_id returns the same message without duplicating.
	dup, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind:  SenderOwner,
		Body:        "Also add a health endpoint.",
		Mode:        MessageModeAuto,
		ClientMsgID: "cli-1",
	})
	require.NoError(t, err)
	assert.Equal(t, msg.ID, dup.ID)

	// While Dispatch is still starting, NodePending and Heartbeat do not emit the steer yet (start-window race guard).
	pend, err := w.s.NodePending(t.Context(), w.node.ID)
	require.NoError(t, err)
	assert.Empty(t, pend.Messages)

	beat, err := w.s.Heartbeat(t.Context(), w.again(c))
	require.NoError(t, err)
	assert.Empty(t, beat.Messages)

	// Once ReportStarted moves Dispatch to running, both NodePending and Heartbeat carry the message.
	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c), "pid:10@1", "sess_1"))

	pend, err = w.s.NodePending(t.Context(), w.node.ID)
	require.NoError(t, err)
	require.Len(t, pend.Messages, 1)
	assert.Equal(t, msg.ID, pend.Messages[0].ID)

	beat, err = w.s.Heartbeat(t.Context(), w.again(c))
	require.NoError(t, err)
	require.Len(t, beat.Messages, 1)
	assert.Equal(t, "Also add a health endpoint.", beat.Messages[0].Body)

	// Acking marks it acked and clears it from pending & future heartbeats.
	require.NoError(t, w.s.AckMessage(t.Context(), w.again(c), msg.ID, false, ""))

	pend, err = w.s.NodePending(t.Context(), w.node.ID)
	require.NoError(t, err)
	assert.Empty(t, pend.Messages)

	beat, err = w.s.Heartbeat(t.Context(), w.again(c))
	require.NoError(t, err)
	assert.Empty(t, beat.Messages)

	all, err := w.s.ListTaskMessages(t.Context(), task.ID)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, MessageAcked, all[0].Status)
	assert.NotNil(t, all[0].AckedAt)
}

// Failure mode 1: a message arrives while the worker is finishing (or with mode=follow_up) ->
// atomically promoted to a FollowUp when the Dispatch succeeds so no message is lost.
func TestSendTaskMessageArrivesAfterFinishPromotesToFollowUp(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "build feature"})[0]
	d, c := w.start(task.ID)

	// Queue an un-acked steer message right before the worker finishes.
	msg, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind: SenderCoordinator,
		Body:       "Don't forget the migration down script.",
		Mode:       MessageModeAuto,
	})
	require.NoError(t, err)
	assert.Equal(t, MessagePending, msg.Status)

	// Worker finishes before acking the message -> promoted atomically to FollowUp, Task becomes ready.
	require.NoError(t, w.finish(c, success("PR #12 opened")))
	assert.Equal(t, TaskReady, w.task(task.ID).Status)

	fups, err := w.s.ListFollowUps(t.Context(), task.ID)
	require.NoError(t, err)
	require.Len(t, fups, 1)
	assert.Equal(t, "Don't forget the migration down script.", fups[0].Note)

	msgs, err := w.s.ListTaskMessages(t.Context(), task.ID)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, MessagePromotedFollowUp, msgs[0].Status)
	assert.Equal(t, fups[0].ID, msgs[0].FollowUpID)

	// Next Dispatch continues the same Conversation and receives the follow-up.
	next, err := w.create(task.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	assert.Equal(t, d.ConversationID, next.ConversationID)
	acc, err := w.s.AcceptDispatch(t.Context(), w.call(next, 0))
	require.NoError(t, err)
	assert.Equal(t, "Don't forget the migration down script.", acc.FollowUp)

	// Succeed and send an auto message to the already-succeeded Task -> delegates directly to followUpIn.
	nc := w.call(next, acc.Epoch)
	require.NoError(t, w.s.ReportStarted(t.Context(), nc, "pid:20@2", "sess_1"))
	require.NoError(t, w.finish(nc, success("added down script")))
	assert.Equal(t, TaskSucceeded, w.task(task.ID).Status)

	after, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind: SenderOwner,
		Body:       "Also update the changelog.",
		Mode:       MessageModeAuto,
	})
	require.NoError(t, err)
	assert.Equal(t, MessagePromotedFollowUp, after.Status)
	assert.NotEmpty(t, after.FollowUpID)
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
}

// Failure mode 2: two racing messages arrive on a running Dispatch -> ordered strictly FIFO by Seq,
// and when both remain un-acked at finish/restart they are joined in exact FIFO order.
func TestSendTaskMessageTwoMessagesRaceFIFOAndJoin(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "build feature"})[0]
	_, c := w.start(task.ID)

	m1, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind: SenderOwner, Body: "First instruction.", Mode: MessageModeFollowUp,
	})
	require.NoError(t, err)

	m2, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind: SenderTask, SenderID: "tsk_peer", Body: "Second instruction from peer.", Mode: MessageModeFollowUp,
	})
	require.NoError(t, err)
	assert.Less(t, m1.Seq, m2.Seq)

	// Neither mode=follow_up message is sent as a live steer while running.
	beat, err := w.s.Heartbeat(t.Context(), w.again(c))
	require.NoError(t, err)
	assert.Empty(t, beat.Messages)

	// On finish, both are promoted in exact FIFO order into one FollowUp.
	require.NoError(t, w.finish(c, success("done first pass")))
	assert.Equal(t, TaskReady, w.task(task.ID).Status)

	fups, err := w.s.ListFollowUps(t.Context(), task.ID)
	require.NoError(t, err)
	require.Len(t, fups, 1)
	assert.Equal(t, "First instruction.\n\nSecond instruction from peer.", fups[0].Note)
}

// Failure modes 3 & 5: Codex (or mode=restart / ACP fallback) uses steered_restart:
// stops the Dispatch, does NOT increment breaker FailureCount, keeps Conversation & worktree open,
// and promotes the message to a FollowUp so the next Dispatch resumes the session.
func TestSendTaskMessageSteeredRestartPreservesWorktreeAndSkipsBreaker(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, err := w.s.NodeConnect(t.Context(), w.node.ID, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}, {Runtime: "codex"}},
	}, nil)
	require.NoError(t, err)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "implement parser"})[0]

	d, err := w.create(task.ID, DispatchSpec{
		NodeID: w.node.ID, Worktree: "/srv/wt/codex-a", Runtime: "codex", AccountRef: "gateway",
	})
	require.NoError(t, err)
	c := w.accept(d)
	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c), "pid:30@1", "codex_thread_1"))

	// Codex does not support active steering -> auto resolves to steered_restart.
	msg, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind: SenderOwner,
		Body:       "Switch to streaming parser instead.",
		Mode:       MessageModeAuto,
	})
	require.NoError(t, err)
	assert.Equal(t, MessageModeRestart, msg.Mode)

	// Heartbeat tells the node StopRequested=true.
	beat, err := w.s.Heartbeat(t.Context(), w.again(c))
	require.NoError(t, err)
	assert.True(t, beat.StopRequested)

	// Node confirms stop -> Task returns to TaskReady (NOT canceled!), FailureCount stays 0, Conversation stays open.
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	got := w.task(task.ID)
	assert.Equal(t, TaskReady, got.Status)
	assert.Zero(t, got.FailureCount, "steered_restart must not count toward the breaker")
	assert.Equal(t, ConversationOpen, w.conversation(d.ConversationID).Status)
	assert.Equal(t, "/srv/wt/codex-a", w.conversation(d.ConversationID).Worktree)

	// Next Dispatch resumes the exact same Conversation and CLI session with the steer message as FollowUp.
	next, err := w.create(task.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	assert.Equal(t, d.ConversationID, next.ConversationID)
	acc, err := w.s.AcceptDispatch(t.Context(), w.call(next, 0))
	require.NoError(t, err)
	assert.Equal(t, "codex_thread_1", acc.CLISessionRef)
	assert.Equal(t, "Switch to streaming parser instead.", acc.FollowUp)
}

// Failure mode 4: if a resumed Dispatch (e.g. codex exec resume) fails with ResumeFailed=true,
// the Conversation closes, breaker is NOT tripped, and the next Dispatch runs in the same worktree
// with Handoff=true (carrying handoffSpec + the pending follow-up).
func TestSendTaskMessageResumeFailureFallsBackToHandoff(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, err := w.s.NodeConnect(t.Context(), w.node.ID, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}, {Runtime: "codex"}},
	}, nil)
	require.NoError(t, err)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "implement parser"})[0]

	d1, err := w.create(task.ID, DispatchSpec{
		NodeID: w.node.ID, Worktree: "/srv/wt/codex-b", Runtime: "codex", AccountRef: "gateway",
	})
	require.NoError(t, err)
	c1 := w.accept(d1)
	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c1), "pid:40@1", "codex_thread_2"))

	// Trigger steered restart.
	_, err = w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind: SenderOwner, Body: "Use iterative DFS.", Mode: MessageModeAuto,
	})
	require.NoError(t, err)
	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c1)))

	// Resumed Dispatch starts and fails to resume its CLI session.
	d2, err := w.create(task.ID, DispatchSpec{Continue: true})
	require.NoError(t, err)
	c2 := w.accept(d2)
	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c2), "pid:41@2", "codex_thread_2"))
	require.NoError(t, w.finish(c2, Outcome{
		Class:        FailureWorkerError,
		ResumeFailed: true,
		Result:       Result{Summary: "session not found", Exit: Exit{Kind: "exit"}},
	}))

	// Conversation closed for resume fallback, Task ready with 0 breaker failures.
	assert.Equal(t, ConversationClosed, w.conversation(d1.ConversationID).Status)
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Zero(t, w.task(task.ID).FailureCount)

	// Next Dispatch starts a fresh Conversation in the same worktree with Handoff=true and the FollowUp still attached.
	d3, err := w.create(task.ID, DispatchSpec{
		NodeID: w.node.ID, Worktree: "/srv/wt/codex-b", Runtime: "codex", AccountRef: "gateway",
	})
	require.NoError(t, err)
	assert.True(t, d3.Handoff)
	assert.NotEmpty(t, d3.FollowUpID)
	assert.NotEqual(t, d1.ConversationID, d3.ConversationID)
	assert.Equal(t, "/srv/wt/codex-b", w.conversation(d3.ConversationID).Worktree)
}

func TestAckMessageFallbackTriggersSteeredRestart(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, err := w.s.NodeConnect(t.Context(), w.node.ID, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}, {Runtime: "omp"}},
	}, nil)
	require.NoError(t, err)
	task := w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "acp task"})[0]

	d, err := w.create(task.ID, DispatchSpec{
		NodeID: w.node.ID, Worktree: "/srv/wt/acp-a", Runtime: "omp", AccountRef: "gateway",
	})
	require.NoError(t, err)
	c := w.accept(d)
	require.NoError(t, w.s.ReportStarted(t.Context(), w.again(c), "pid:50@1", "acp_sess_1"))

	msg, err := w.s.SendTaskMessage(t.Context(), task.ID, SendMessageInput{
		SenderKind: SenderCoordinator, Body: "Check edge case X.", Mode: MessageModeAuto,
	})
	require.NoError(t, err)

	// Node reports fallback=true (e.g. older ACP CLI without _session/steering) -> steered_restart stop requested.
	require.NoError(t, w.s.AckMessage(
		t.Context(), w.again(c), msg.ID, true, "acp agent does not advertise _session/steering",
	))

	beat, err := w.s.Heartbeat(t.Context(), w.again(c))
	require.NoError(t, err)
	assert.True(t, beat.StopRequested)

	require.NoError(t, w.s.ReportStopped(t.Context(), w.again(c)))
	assert.Equal(t, TaskReady, w.task(task.ID).Status)
	assert.Zero(t, w.task(task.ID).FailureCount)

	fups, err := w.s.ListFollowUps(t.Context(), task.ID)
	require.NoError(t, err)
	require.Len(t, fups, 1)
	assert.Equal(t, "Check edge case X.", fups[0].Note)
}
