package runner

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// checkpointCaptureTimeout bounds each pre/post-turn hidden Git checkpoint capture (issue #1980).
// From t3code (CheckpointCaptureService.ts:82-85, 140-160).
const checkpointCaptureTimeout = 5 * time.Second

// captureTurnCheckpoint snapshots a repo-backed Dispatch's managed worktree to a hidden Git ref.
// Best-effort: failures are logged as warnings and return nil so checkpointing never blocks or fails a worker turn.
func (s *Supervisor) captureTurnCheckpoint(
	ctx context.Context, dispatchID string, o nodeproto.Offer, phase string,
) *nodeproto.Checkpoint {
	if o.Repo == "" || o.Worktree == "" || !filepath.IsAbs(o.Worktree) || o.TaskID == "" || dispatchID == "" {
		return nil
	}

	ref := worktree.CheckpointRef(o.TaskID, dispatchID, phase)
	captureCtx, cancel := context.WithTimeout(ctx, checkpointCaptureTimeout)
	defer cancel()

	cp, err := s.Worktrees.CaptureCheckpoint(captureCtx, o.Worktree, ref)
	if err != nil {
		if s.Logger != nil {
			s.Logger.WarnContext(ctx, "capturing turn checkpoint failed",
				slog.String("event", "node.checkpoint_capture_failed"),
				slog.String("dispatch_id", dispatchID),
				slog.String("phase", phase),
				slog.String("error", err.Error()))
		}
		return nil
	}

	return &nodeproto.Checkpoint{
		Phase:     phase,
		Ref:       cp.Ref,
		CommitOID: cp.CommitOID,
		HeadOID:   cp.HeadSHA,
	}
}
