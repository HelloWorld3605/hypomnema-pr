package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Live worker messaging and steering (issue #688).
//
// References:
//   - Orca: `orchestration send --to dispatch:<id> [--interrupt]` works in any state; durable SQLite mailbox custody,
//     commit-before-acting (skill-guides/orchestration.md:89-100, structured-agent-session-mutation-plans.ts:255).
//   - t3code: `t3_thread_send` (`auto`/`steer`/`queue`/`restart`), queuing during `preparing`/`starting` to avoid
//     start-window races, and `active_steering` vs `interrupt_restart` by runtime capability
//     (CommandPolicy.ts:206-244,320-341).
//   - OpenClaw: durable ingress admission (`sessions_send(mode="steer")`), steering at safe boundaries without
//     canceling in-flight tools (docs/concepts/queue-steering.md:11-61).
//   - Issue #55: `sender_kind` includes `task` so worker-to-worker messages share this same durable table.

// MessageMode controls how a message is delivered to a Task's worker.
type MessageMode string

const (
	MessageModeAuto     MessageMode = "auto"
	MessageModeSteer    MessageMode = "steer"
	MessageModeFollowUp MessageMode = "follow_up"
	MessageModeRestart  MessageMode = "restart"
)

// MessageStatus is the delivery lifecycle state of a dispatch_messages row.
type MessageStatus string

const (
	MessagePending          MessageStatus = "pending"
	MessageSent             MessageStatus = "sent"
	MessageAcked            MessageStatus = "acked"
	MessagePromotedFollowUp MessageStatus = "promoted_followup"
	MessageSuperseded       MessageStatus = "superseded"
)

// MessageSenderKind identifies who sent a message to a worker.
type MessageSenderKind string

const (
	SenderOwner       MessageSenderKind = "owner"
	SenderCoordinator MessageSenderKind = "coordinator"
	SenderTask        MessageSenderKind = "task"
)

// StopReasonSteeredRestart marks a Dispatch stop requested for an interrupt-and-resume steer (codex exec, older ACP,
// or explicit mode=restart). It is excluded from breaker failure counting and keeps the Conversation open.
const StopReasonSteeredRestart = "steered_restart"

// SendMessageInput is a caller's request to message a Task's worker.
type SendMessageInput struct {
	SenderKind  MessageSenderKind
	SenderID    string
	Body        string
	Mode        MessageMode
	ClientMsgID string
}

// DispatchMessage is one durable message addressed to a Task's worker.
type DispatchMessage struct {
	Seq         int64             `json:"seq"`
	ID          string            `json:"id"`
	TaskID      string            `json:"task_id,omitempty"`
	DispatchID  string            `json:"dispatch_id"`
	SenderKind  MessageSenderKind `json:"sender_kind"`
	SenderID    string            `json:"sender_id,omitempty"`
	Body        string            `json:"body"`
	Mode        MessageMode       `json:"mode,omitempty"`
	Status      MessageStatus     `json:"status,omitempty"`
	ClientMsgID string            `json:"client_msg_id,omitempty"`
	FollowUpID  string            `json:"follow_up_id,omitempty"`
	CreatedAt   time.Time         `json:"created_at,omitzero"`
	AckedAt     *time.Time        `json:"acked_at,omitempty"`
}

func validMessageMode(m MessageMode) bool {
	switch m {
	case MessageModeAuto, MessageModeSteer, MessageModeFollowUp, MessageModeRestart:
		return true
	default:
		return false
	}
}

func validSenderKind(k MessageSenderKind) bool {
	switch k {
	case SenderOwner, SenderCoordinator, SenderTask:
		return true
	default:
		return false
	}
}

func addresseeOf(k MessageSenderKind) Addressee {
	if k == SenderOwner {
		return AddressOwner
	}

	return AddressCoordinator
}

// runtimeSupportsActiveSteering reports whether the runtime can accept mid-turn input over live stdin.
// Claude Code keeps stream-json stdin open (t3code ClaudeAdapterV2.ts:15362-15375); omp and opencode implement
// ACP `_session/steering` (falling back to steered restart via AckMessage(fallback=true) if an older CLI lacks it).
// Codex (`codex exec`) closes stdin after the prompt and always uses interrupt-restart.
func runtimeSupportsActiveSteering(runtime string) bool {
	switch runtime {
	case "claude", "omp", "opencode":
		return true
	default:
		return false
	}
}

func dispatchMessageFromRow(r store.DispatchMessage) DispatchMessage {
	return DispatchMessage{
		Seq:         r.ID,
		ID:          r.MsgID,
		TaskID:      r.TaskID,
		DispatchID:  r.DispatchID.String,
		SenderKind:  MessageSenderKind(r.SenderKind),
		SenderID:    r.SenderID,
		Body:        r.Body,
		Mode:        MessageMode(r.Mode),
		Status:      MessageStatus(r.Status),
		ClientMsgID: r.ClientMsgID.String,
		FollowUpID:  r.FollowUpID.String,
		CreatedAt:   millis(r.CreatedAt),
		AckedAt:     optionalTime(r.AckedAt),
	}
}

// SendTaskMessage durably records a message for a Task's worker and schedules its delivery:
//   - succeeded / blocked(gate) Task + auto/follow_up → delegates to followUpIn (promotes immediately);
//   - running Task + active-steering runtime (claude, omp, opencode) + auto/steer → queued for live stdin delivery
//     (waits in pending while Dispatch is queued/starting, pushed once running);
//   - running Task + interrupt-restart runtime (codex) or mode=restart → requests a steered_restart stop (not counted
//     as a breaker failure) and promotes to follow-up on exit;
//   - running Task + mode=follow_up → stays pending and atomically promotes to follow-up when the Dispatch finishes.
func (s *Service) SendTaskMessage(ctx context.Context, taskID string, in SendMessageInput) (DispatchMessage, error) {
	if !validSenderKind(in.SenderKind) {
		return DispatchMessage{}, fmt.Errorf("%w: sender kind must be owner, coordinator or task", ErrInvalid)
	}

	mode := in.Mode
	if mode == "" {
		mode = MessageModeAuto
	}

	if !validMessageMode(mode) {
		return DispatchMessage{}, fmt.Errorf("%w: unknown message mode %q", ErrInvalid, mode)
	}

	body := strings.TrimSpace(in.Body)

	switch {
	case body == "":
		return DispatchMessage{}, fmt.Errorf("%w: a message needs a body", ErrInvalid)
	case utf8.RuneCountInString(body) > MaxFollowUpText:
		return DispatchMessage{}, fmt.Errorf("%w: a message is at most %d characters", ErrInvalid, MaxFollowUpText)
	}

	clientMsgID := strings.TrimSpace(in.ClientMsgID)
	msgID := s.newID("msg")

	var out DispatchMessage

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		if clientMsgID != "" {
			existing, err := q.GetDispatchMessageByClientID(ctx, store.GetDispatchMessageByClientIDParams{
				TaskID: taskID, ClientMsgID: nullString(clientMsgID),
			})
			if err == nil {
				out = dispatchMessageFromRow(existing)
				return nil
			}

			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("checking message idempotency for task %s: %w", taskID, err)
			}
		}

		task, err := q.GetTask(ctx, taskID)
		if err != nil {
			return notFound(err, "task", taskID)
		}

		run, err := q.GetRun(ctx, task.RunID)
		if err != nil {
			return notFound(err, "run", task.RunID)
		}

		if RunStatus(run.Status) != RunOpen {
			return fmt.Errorf("%w: run %s is %s", ErrConflict, run.ID, run.Status)
		}

		gated := TaskStatus(task.Status) == TaskBlocked && BlockedReason(task.BlockedReason.String) == BlockedGate

		switch {
		case TaskStatus(task.Status) == TaskSucceeded || gated:
			if mode == MessageModeSteer || mode == MessageModeRestart {
				return fmt.Errorf("%w: task %s is %s; cannot %s a task that is not running",
					ErrConflict, taskID, task.Status, mode)
			}

			fid := s.newID("fup")
			if err := s.followUpIn(ctx, q, now, taskID, addresseeOf(in.SenderKind), fid, body); err != nil {
				return err
			}

			row, err := q.InsertDispatchMessage(ctx, store.InsertDispatchMessageParams{
				MsgID: msgID, TaskID: taskID, DispatchID: sql.NullString{}, SenderKind: string(in.SenderKind),
				SenderID: in.SenderID, Body: body, Mode: string(mode), Status: string(MessagePromotedFollowUp),
				ClientMsgID: nullString(clientMsgID), FollowUpID: nullString(fid), Now: now,
			})
			if err != nil {
				return fmt.Errorf("inserting promoted message for task %s: %w", taskID, err)
			}

			out = dispatchMessageFromRow(row)

			return emit(ctx, q, now, event{
				kind: EventTaskMessage, run: run.ID, task: taskID,
				payload: map[string]any{
					"message_id": msgID, "sender_kind": string(in.SenderKind), "mode": string(mode),
					"delivery": "followup", "follow_up_id": fid,
				},
			})

		case TaskStatus(task.Status) == TaskRunning:
			d, err := q.ActiveDispatchOfTask(ctx, taskID)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: task %s has no active dispatch", ErrConflict, taskID)
			}

			if err != nil {
				return fmt.Errorf("reading active dispatch of task %s: %w", taskID, err)
			}

			conv, err := q.GetConversation(ctx, d.ConversationID)
			if err != nil {
				return notFound(err, "conversation", d.ConversationID)
			}

			storedMode := mode
			delivery := "steered"
			wantRestart := false

			switch {
			case mode == MessageModeFollowUp:
				delivery = "queued_followup"
			case mode == MessageModeRestart:
				wantRestart = true
				delivery = "restarted"
			case !runtimeSupportsActiveSteering(conv.Runtime):
				storedMode = MessageModeRestart
				wantRestart = true
				delivery = "restarted"
			}

			row, err := q.InsertDispatchMessage(ctx, store.InsertDispatchMessageParams{
				MsgID: msgID, TaskID: taskID, DispatchID: nullString(d.ID), SenderKind: string(in.SenderKind),
				SenderID: in.SenderID, Body: body, Mode: string(storedMode), Status: string(MessagePending),
				ClientMsgID: nullString(clientMsgID), FollowUpID: sql.NullString{}, Now: now,
			})
			if err != nil {
				return fmt.Errorf("inserting message for dispatch %s: %w", d.ID, err)
			}

			if wantRestart && (DispatchStatus(d.Status) == DispatchStarting || DispatchStatus(d.Status) == DispatchRunning) {
				if err := requestSteeredStop(ctx, q, now, d, ""); err != nil {
					return err
				}
			}

			out = dispatchMessageFromRow(row)

			return emit(ctx, q, now, event{
				kind: EventTaskMessage, run: run.ID, task: taskID, dispatch: d.ID, node: d.NodeID,
				payload: map[string]any{
					"message_id": msgID, "sender_kind": string(in.SenderKind), "mode": string(storedMode),
					"delivery": delivery,
				},
			})

		default:
			return fmt.Errorf("%w: task %s is %s and cannot take a message", ErrConflict, taskID, task.Status)
		}
	})
	if err != nil {
		return DispatchMessage{}, err
	}

	return out, nil
}

// requestSteeredStop moves a starting or running Dispatch into stopping with stop_reason=steered_restart.
// The stop is excluded from breaker failure counting and keeps the Conversation open for immediate resume.
func requestSteeredStop(
	ctx context.Context, q *store.Queries, now int64, d store.Dispatch, fallbackReason string,
) error {
	n, err := q.RequestSteeredStop(ctx, store.RequestSteeredStopParams{
		Now: now, StopReason: nullString(StopReasonSteeredRestart), ID: d.ID,
	})
	if err != nil {
		return fmt.Errorf("requesting steered stop of %s: %w", d.ID, err)
	}

	if n != 1 {
		return nil
	}

	payload := map[string]any{"reason": StopReasonSteeredRestart}
	if fallbackReason != "" {
		payload["fallback_reason"] = fallbackReason
	}

	return emitDispatchStatus(ctx, q, now, d, DispatchStopping, payload)
}

// AckMessage records the node's acknowledgement of a live steer message.
// When fallback is true (e.g. an ACP CLI without `_session/steering`), the message remains pending and the Dispatch
// is asked to perform a steered restart so the message is delivered cleanly on resume.
func (s *Service) AckMessage(ctx context.Context, call NodeCall, msgID string, fallback bool, reason string) error {
	if msgID == "" {
		return fmt.Errorf("%w: message_id is required", ErrInvalid)
	}

	payload := map[string]any{"message_id": msgID, "fallback": fallback, "reason": reason}

	return nodeVoid(ctx, s, call, "message_ack", payload, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		if fallback {
			if DispatchStatus(d.Status) == DispatchStarting || DispatchStatus(d.Status) == DispatchRunning {
				return requestSteeredStop(ctx, q, now, d, reason)
			}

			return nil
		}

		n, err := q.AckDispatchMessage(ctx, store.AckDispatchMessageParams{
			Now: sql.NullInt64{Int64: now, Valid: true}, MsgID: msgID, DispatchID: nullString(d.ID),
		})
		if err != nil {
			return fmt.Errorf("acknowledging message %s on %s: %w", msgID, d.ID, err)
		}

		if n > 0 && DispatchStatus(d.Status) == DispatchRunning {
			if _, err := q.MarkProgress(ctx, store.MarkProgressParams{Now: now, ID: d.ID, Epoch: d.Epoch}); err != nil {
				return fmt.Errorf("marking progress on %s after steer ack: %w", d.ID, err)
			}
		}

		return nil
	})
}

// ListTaskMessages returns all messages sent to a Task, oldest first.
func (s *Service) ListTaskMessages(ctx context.Context, taskID string) ([]DispatchMessage, error) {
	rows, err := s.read().ListDispatchMessagesOfTask(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("listing messages of task %s: %w", taskID, err)
	}

	out := make([]DispatchMessage, 0, len(rows))
	for _, r := range rows {
		out = append(out, dispatchMessageFromRow(r))
	}

	return out, nil
}

// promoteMessagesToFollowUpTx atomically promotes any un-acked dispatch_messages on d into a single FollowUp
// (joining multiple racing messages in FIFO order) and transitions the Task to TaskReady so the next Dispatch
// continues the open Conversation. Returns true if messages were promoted.
func (s *Service) promoteMessagesToFollowUpTx(ctx context.Context, q *store.Queries, now int64, d store.Dispatch,
) (bool, error) {
	rows, err := q.ListUnackedMessagesOfDispatch(ctx, nullString(d.ID))
	if err != nil {
		return false, fmt.Errorf("listing un-acked messages of %s: %w", d.ID, err)
	}

	if len(rows) == 0 {
		return false, nil
	}

	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return false, notFound(err, "task", d.TaskID)
	}

	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return false, notFound(err, "run", task.RunID)
	}

	if RunStatus(run.Status) != RunOpen {
		if err := q.SupersedePendingMessagesOfDispatch(ctx, nullString(d.ID)); err != nil {
			return false, fmt.Errorf("superseding pending messages of %s: %w", d.ID, err)
		}

		return false, nil
	}

	_, open, err := openConversation(ctx, q, d.TaskID)
	if err != nil {
		return false, err
	}

	if !open {
		if err := q.SupersedePendingMessagesOfDispatch(ctx, nullString(d.ID)); err != nil {
			return false, fmt.Errorf("superseding pending messages of %s: %w", d.ID, err)
		}

		return false, nil
	}

	parts := make([]string, 0, len(rows))
	for _, r := range rows {
		parts = append(parts, r.Body)
	}

	note := strings.Join(parts, "\n\n")
	by := addresseeOf(MessageSenderKind(rows[len(rows)-1].SenderKind))
	fid := s.newID("fup")

	if err := q.InsertFollowUp(ctx, store.InsertFollowUpParams{
		ID: fid, TaskID: d.TaskID, Note: note, AskedBy: string(by), Now: now,
	}); err != nil {
		return false, fmt.Errorf("inserting promoted follow-up of task %s: %w", d.TaskID, err)
	}

	for _, r := range rows {
		if err := q.PromoteDispatchMessageToFollowUp(ctx, store.PromoteDispatchMessageToFollowUpParams{
			FollowUpID: nullString(fid), ID: r.ID,
		}); err != nil {
			return false, fmt.Errorf("promoting message %s to follow-up: %w", r.MsgID, err)
		}
	}

	if TaskStatus(task.Status) == TaskBlocked && BlockedReason(task.BlockedReason.String) == BlockedGate {
		if err := supersedeGates(ctx, q, now, d.TaskID, fid); err != nil {
			return false, err
		}
	}

	if err := q.ResetTaskFailures(ctx, store.ResetTaskFailuresParams{Now: now, ID: d.TaskID}); err != nil {
		return false, fmt.Errorf("resetting task %s after promoted follow-up: %w", d.TaskID, err)
	}

	if err := transitionTask(ctx, q, now, d.TaskID, TaskReady, BlockedNone, ""); err != nil {
		return false, err
	}

	if err := s.inbox.CloseRunReviewStallsTx(ctx, q, now, run.ID, "Work resumed on the Run."); err != nil {
		return false, err
	}

	if err := emit(ctx, q, now, event{
		kind: EventTaskMessage, run: run.ID, task: d.TaskID, dispatch: d.ID, node: d.NodeID,
		payload: map[string]any{"promoted": true, "follow_up_id": fid, "count": len(rows)},
	}); err != nil {
		return false, err
	}

	return true, nil
}
