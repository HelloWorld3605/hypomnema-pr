package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/workspacefs"
)

// answerCheckpoint handles a checkpoint_request (diff or restore) off the WebSocket reader loop
// and posts the CheckpointResult to PathCheckpoint (issue #1980), matching answerFiles.
func (d *Daemon) answerCheckpoint(payload json.RawMessage) error {
	var req nodeproto.CheckpointRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return fmt.Errorf("decoding a checkpoint request: %w", err)
	}

	if d.base == nil {
		return nil
	}

	go func() {
		ctx, cancel := context.WithTimeout(d.base, nodeproto.CheckpointAnswerWithin)
		defer cancel()

		res := d.checkpoint(ctx, req)
		if err := d.postAnswer(ctx, nodeproto.PathCheckpoint, req.RequestID, res); err != nil && ctx.Err() == nil {
			d.logger.WarnContext(ctx, "checkpoint answer not sent",
				slog.String("event", "node.checkpoint_answer_failed"), slog.String("error", err.Error()))
		}
	}()

	return nil
}

func (d *Daemon) checkpoint(ctx context.Context, req nodeproto.CheckpointRequest) nodeproto.CheckpointResult {
	refuse := func(code, msg string) nodeproto.CheckpointResult {
		return nodeproto.CheckpointResult{Error: &nodeproto.CheckpointError{Code: code, Message: msg}}
	}

	if d.cfg.Checkpoints == nil {
		return refuse(nodeproto.CheckpointErrFailed, "this node does not support checkpoints")
	}
	if d.cfg.WorktreeRoot == "" {
		return refuse(nodeproto.CheckpointErrInvalidPath, "this node keeps no worktrees")
	}

	root, err := filepath.EvalSymlinks(d.cfg.WorktreeRoot)
	if err != nil {
		return refuse(nodeproto.CheckpointErrFailed, "reading the worktree root: "+err.Error())
	}

	place, err := filepath.EvalSymlinks(req.Worktree)
	if errors.Is(err, fs.ErrNotExist) {
		return refuse(nodeproto.CheckpointErrGone, "the worktree "+req.Worktree+" is not there any more")
	}
	if err != nil || !filepath.IsAbs(req.Worktree) || !workspacefs.Inside(root, place) || place == root {
		return refuse(nodeproto.CheckpointErrInvalidPath, req.Worktree+" is not a worktree of this node")
	}

	switch req.Action {
	case nodeproto.CheckpointActionDiff:
		diff, err := d.cfg.Checkpoints.DiffCheckpoints(ctx, place, req.FromRef, req.ToRef, req.MaxBytes)
		if err != nil {
			if errors.Is(err, worktree.ErrCheckpointNotFound) {
				return refuse(nodeproto.CheckpointErrNotFound, err.Error())
			}
			return refuse(nodeproto.CheckpointErrFailed, err.Error())
		}
		files := make([]nodeproto.CheckpointFile, 0, len(diff.Files))
		for _, f := range diff.Files {
			files = append(files, nodeproto.CheckpointFile{
				Path:      f.Path,
				Additions: f.Additions,
				Deletions: f.Deletions,
				Binary:    f.Binary,
			})
		}
		return nodeproto.CheckpointResult{
			Patch:     diff.Patch,
			Truncated: diff.Truncated,
			Files:     files,
		}
	case nodeproto.CheckpointActionRestore:
		restored, err := d.cfg.Checkpoints.RestoreCheckpoint(ctx, place, req.TargetRef, req.PreRewindRef)
		if err != nil {
			if errors.Is(err, worktree.ErrCheckpointNotFound) {
				return refuse(nodeproto.CheckpointErrNotFound, err.Error())
			}
			return refuse(nodeproto.CheckpointErrFailed, err.Error())
		}
		return nodeproto.CheckpointResult{
			TargetCommitOID: restored.TargetCommitOID,
			PreRewindRef:    restored.PreRewindRef,
			PreRewindOID:    restored.PreRewindOID,
		}
	default:
		return refuse(nodeproto.CheckpointErrFailed, fmt.Sprintf("unknown checkpoint action %q", req.Action))
	}
}
