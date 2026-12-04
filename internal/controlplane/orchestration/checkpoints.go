package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// CheckpointPhase names when a hidden Git worktree snapshot was captured (issue #1980).
type CheckpointPhase string

// Checkpoint phases.
const (
	CheckpointPhasePre       CheckpointPhase = "pre"
	CheckpointPhasePost      CheckpointPhase = "post"
	CheckpointPhasePreRewind CheckpointPhase = "pre_rewind"
)

// CheckpointStatus is whether a checkpoint ref is active, superseded by a rewind, or missing on the node.
type CheckpointStatus string

// Checkpoint statuses.
const (
	CheckpointStatusReady   CheckpointStatus = "ready"
	CheckpointStatusStale   CheckpointStatus = "stale"
	CheckpointStatusMissing CheckpointStatus = "missing"
)

// ReportedCheckpoint is turn checkpoint metadata reported by a node alongside a Dispatch lifecycle report.
type ReportedCheckpoint struct {
	Phase     CheckpointPhase
	RefName   string
	CommitOID string
	HeadOID   string
}

// Checkpoint is a stored hidden Git snapshot of a Task's worktree.
type Checkpoint struct {
	ID         int64
	TaskID     string
	DispatchID string
	Phase      CheckpointPhase
	RefName    string
	CommitOID  string
	HeadOID    string
	Status     CheckpointStatus
	CreatedAt  time.Time
}

// CheckpointFile summarizes one changed path in a checkpoint diff.
type CheckpointFile struct {
	Path      string
	Additions int
	Deletions int
	Binary    bool
}

// CheckpointDiff is the per-file numstat summary and unified patch between two checkpoints.
type CheckpointDiff struct {
	Patch     string
	Truncated bool
	Files     []CheckpointFile
}

// RestoreCheckpointResult is returned by a node after restoring a worktree to a checkpoint ref.
type RestoreCheckpointResult struct {
	TargetCommitOID string
	PreRewindRef    string
	PreRewindOID    string
}

// RewindResult describes a completed RewindTask operation.
type RewindResult struct {
	TaskID           string
	TargetCheckpoint Checkpoint
	UndoCheckpoint   Checkpoint
	AlreadyPushed    bool
}

// CheckpointRPC asks a connected node to diff or restore hidden Git checkpoints in a worktree (issue #1980).
type CheckpointRPC interface {
	DiffCheckpoints(ctx context.Context, nodeID, worktree, fromRef, toRef string, maxBytes int) (CheckpointDiff, error)
	RestoreCheckpoint(
		ctx context.Context, nodeID, worktree, targetRef, preRewindRef string,
	) (RestoreCheckpointResult, error)
}

// WithCheckpointRPC wires the node RPC client used by DiffTaskCheckpoints and RewindTask.
func (s *Service) WithCheckpointRPC(rpc CheckpointRPC) *Service {
	s.checkpointRPC = rpc

	return s
}

func checkpointFromRow(r store.DispatchCheckpoint) Checkpoint {
	return Checkpoint{
		ID:         r.ID,
		TaskID:     r.TaskID,
		DispatchID: r.DispatchID,
		Phase:      CheckpointPhase(r.Phase),
		RefName:    r.RefName,
		CommitOID:  r.CommitOid,
		HeadOID:    r.HeadOid,
		Status:     CheckpointStatus(r.Status),
		CreatedAt:  millis(r.CreatedAt),
	}
}

func recordReportedCheckpoint(
	ctx context.Context, q *store.Queries, now int64, taskID, dispatchID string, cp *ReportedCheckpoint,
) error {
	if cp == nil {
		return nil
	}
	if (cp.Phase != CheckpointPhasePre && cp.Phase != CheckpointPhasePost) ||
		cp.RefName == "" || cp.CommitOID == "" {
		return nil
	}

	_, err := q.InsertDispatchCheckpoint(ctx, store.InsertDispatchCheckpointParams{
		TaskID:     taskID,
		DispatchID: dispatchID,
		Phase:      string(cp.Phase),
		RefName:    cp.RefName,
		CommitOid:  cp.CommitOID,
		HeadOid:    cp.HeadOID,
		Status:     string(CheckpointStatusReady),
		Now:        now,
	})
	if err != nil {
		return fmt.Errorf("recording %s checkpoint for dispatch %s: %w", cp.Phase, dispatchID, err)
	}

	return nil
}

// ListTaskCheckpoints returns all recorded checkpoints for taskID, oldest first.
func (s *Service) ListTaskCheckpoints(ctx context.Context, taskID string) ([]Checkpoint, error) {
	q := s.read()
	if _, err := q.GetTask(ctx, taskID); err != nil {
		return nil, notFound(err, "task", taskID)
	}

	rows, err := q.ListTaskCheckpoints(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("listing checkpoints for task %s: %w", taskID, err)
	}

	out := make([]Checkpoint, 0, len(rows))
	for _, r := range rows {
		out = append(out, checkpointFromRow(r))
	}

	return out, nil
}

// DiffTaskCheckpoints asks the Task's node for the file summary and unified patch between two checkpoints.
func (s *Service) DiffTaskCheckpoints(
	ctx context.Context, taskID string, fromID, toID int64, maxBytes int,
) (CheckpointDiff, error) {
	if s.checkpointRPC == nil {
		return CheckpointDiff{}, fmt.Errorf("%w: checkpoint RPC is not configured", ErrUnavailable)
	}

	q := s.read()
	_, _, conv, err := loadCheckpointWorktree(ctx, q, taskID)
	if err != nil {
		return CheckpointDiff{}, err
	}

	fromRow, err := q.GetDispatchCheckpoint(ctx, fromID)
	if err != nil || fromRow.TaskID != taskID {
		return CheckpointDiff{}, fmt.Errorf("%w: checkpoint %d", ErrNotFound, fromID)
	}
	toRow, err := q.GetDispatchCheckpoint(ctx, toID)
	if err != nil || toRow.TaskID != taskID {
		return CheckpointDiff{}, fmt.Errorf("%w: checkpoint %d", ErrNotFound, toID)
	}

	return s.checkpointRPC.DiffCheckpoints(ctx, conv.NodeID, conv.Worktree, fromRow.RefName, toRow.RefName, maxBytes)
}

// RewindTask safely restores a repo-backed Task's managed worktree to checkpointID without rewriting HEAD or branch
// history (issue #1980). It refuses while any Dispatch of the Task is non-settled, captures a pre_rewind undo
// checkpoint before mutating the worktree, marks later checkpoints stale, and appends a transcript ItemNotice.
// From t3code (CheckpointRestoreSafety.ts:17,23-58; CheckpointRollbackService.ts:497-556) and OpenCode
// (packages/core/src/session/revert.ts:33,45-73).
func (s *Service) RewindTask(ctx context.Context, taskID string, checkpointID int64) (RewindResult, error) {
	if s.checkpointRPC == nil {
		return RewindResult{}, fmt.Errorf("%w: checkpoint RPC is not configured", ErrUnavailable)
	}

	q := s.read()
	task, _, conv, err := loadCheckpointWorktree(ctx, q, taskID)
	if err != nil {
		return RewindResult{}, err
	}

	if active, err := q.ActiveDispatchOfTask(ctx, taskID); err == nil {
		return RewindResult{}, fmt.Errorf(
			"%w: task %s has an active dispatch %s (%s)", ErrConflict, taskID, active.ID, active.Status,
		)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return RewindResult{}, fmt.Errorf("checking active dispatches of %s: %w", taskID, err)
	}

	targetRow, err := q.GetDispatchCheckpoint(ctx, checkpointID)
	if err != nil || targetRow.TaskID != taskID {
		return RewindResult{}, fmt.Errorf("%w: checkpoint %d", ErrNotFound, checkpointID)
	}

	lastDispatch, err := q.LastDispatchOfTask(ctx, taskID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return RewindResult{}, fmt.Errorf("reading last dispatch of %s: %w", taskID, err)
	}
	noticeDispatchID := lastDispatch.ID
	if noticeDispatchID == "" {
		noticeDispatchID = targetRow.DispatchID
	}

	published, err := q.ListTaskPublishedHeads(ctx, taskID)
	if err != nil {
		return RewindResult{}, fmt.Errorf("reading published heads of %s: %w", taskID, err)
	}
	branch := pushBranchOf(task)
	alreadyPushed := false
	for _, p := range published {
		if p.Branch == branch && (p.Sha != targetRow.HeadOid || p.CreatedAt > targetRow.CreatedAt) {
			alreadyPushed = true
			break
		}
	}

	rewindID := s.newID("rwd")
	preRewindRef := "refs/hypomnema/checkpoints/" + taskID + "/" + rewindID + "/pre-rewind"

	restored, err := s.checkpointRPC.RestoreCheckpoint(ctx, conv.NodeID, conv.Worktree, targetRow.RefName, preRewindRef)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			_ = s.write(ctx, func(wq *store.Queries, _ int64) error {
				_, updateErr := wq.UpdateDispatchCheckpointStatus(ctx, store.UpdateDispatchCheckpointStatusParams{
					Status: string(CheckpointStatusMissing),
					ID:     targetRow.ID,
				})
				return updateErr
			})
		}
		return RewindResult{}, err
	}

	var undoRow store.DispatchCheckpoint
	if err := s.write(ctx, func(wq *store.Queries, now int64) error {
		if _, err := wq.MarkCheckpointsStaleAfter(ctx, store.MarkCheckpointsStaleAfterParams{
			TaskID:  taskID,
			AfterID: targetRow.ID,
		}); err != nil {
			return fmt.Errorf("marking checkpoints stale after %d: %w", targetRow.ID, err)
		}

		undoRow, err = wq.InsertDispatchCheckpoint(ctx, store.InsertDispatchCheckpointParams{
			TaskID:     taskID,
			DispatchID: noticeDispatchID,
			Phase:      string(CheckpointPhasePreRewind),
			RefName:    restored.PreRewindRef,
			CommitOid:  restored.PreRewindOID,
			HeadOid:    targetRow.HeadOid,
			Status:     string(CheckpointStatusReady),
			Now:        now,
		})
		if err != nil {
			return fmt.Errorf("recording pre-rewind checkpoint for %s: %w", taskID, err)
		}

		lastSeq, err := wq.LastDispatchItemSeq(ctx, noticeDispatchID)
		if err != nil {
			return fmt.Errorf("reading last transcript seq of %s: %w", noticeDispatchID, err)
		}

		noticeText := fmt.Sprintf(
			"Rewound worktree to checkpoint #%d (%s, %s); undo checkpoint #%d saved.",
			targetRow.ID, targetRow.Phase, shortCheckpointOID(targetRow.CommitOid), undoRow.ID,
		)
		data, err := json.Marshal(Item{Kind: ItemNotice, Text: noticeText})
		if err != nil {
			return fmt.Errorf("encoding rewind notice: %w", err)
		}

		if _, err := wq.InsertDispatchItem(ctx, store.InsertDispatchItemParams{
			DispatchID: noticeDispatchID,
			Seq:        lastSeq + 1,
			Kind:       string(ItemNotice),
			Data:       string(data),
			Now:        now,
		}); err != nil {
			return fmt.Errorf("appending rewind notice to %s: %w", noticeDispatchID, err)
		}

		return nil
	}); err != nil {
		return RewindResult{}, err
	}

	return RewindResult{
		TaskID:           taskID,
		TargetCheckpoint: checkpointFromRow(targetRow),
		UndoCheckpoint:   checkpointFromRow(undoRow),
		AlreadyPushed:    alreadyPushed,
	}, nil
}

func loadCheckpointWorktree(
	ctx context.Context, q *store.Queries, taskID string,
) (store.Task, store.Run, store.Conversation, error) {
	task, err := q.GetTask(ctx, taskID)
	if err != nil {
		return store.Task{}, store.Run{}, store.Conversation{}, notFound(err, "task", taskID)
	}
	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return store.Task{}, store.Run{}, store.Conversation{}, notFound(err, "run", task.RunID)
	}
	if run.Repo.String == "" {
		return store.Task{}, store.Run{}, store.Conversation{}, fmt.Errorf(
			"%w: task %s is not backed by a repository", ErrConflict, taskID,
		)
	}
	conv, err := q.LatestConversationOfTask(ctx, taskID)
	if errors.Is(err, sql.ErrNoRows) || conv.Worktree == "" || conv.NodeID == "" {
		return store.Task{}, store.Run{}, store.Conversation{}, fmt.Errorf(
			"%w: task %s has no managed worktree", ErrConflict, taskID,
		)
	}
	if err != nil {
		return store.Task{}, store.Run{}, store.Conversation{}, fmt.Errorf(
			"reading conversation of task %s: %w", taskID, err,
		)
	}
	if node, nodeErr := q.GetNode(ctx, conv.NodeID); nodeErr == nil && node.WorktreeRoot.Valid {
		if err := checkManagedWorktree(node.WorktreeRoot.String, conv.Worktree, run.ID, task.ID); err != nil {
			return store.Task{}, store.Run{}, store.Conversation{}, fmt.Errorf(
				"%w: task %s does not use a managed worktree: %w", ErrConflict, taskID, err,
			)
		}
	}

	return task, run, conv, nil
}

func shortCheckpointOID(oid string) string {
	if len(oid) > 8 {
		return oid[:8]
	}
	return oid
}
