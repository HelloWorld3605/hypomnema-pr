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

// answerWorktreeDiff handles a worktree_diff_request off the WebSocket reader loop
// and posts the WorktreeDiffResult to PathWorktreeDiff (issue #1981), matching answerCheckpoint.
func (d *Daemon) answerWorktreeDiff(payload json.RawMessage) error {
	var req nodeproto.WorktreeDiffRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return fmt.Errorf("decoding a worktree diff request: %w", err)
	}

	if d.base == nil {
		return nil
	}

	go func() {
		ctx, cancel := context.WithTimeout(d.base, nodeproto.WorktreeDiffAnswerWithin)
		defer cancel()

		res := d.worktreeDiff(ctx, req)
		if err := d.postAnswer(ctx, nodeproto.PathWorktreeDiff, req.RequestID, res); err != nil && ctx.Err() == nil {
			d.logger.WarnContext(ctx, "worktree diff answer not sent",
				slog.String("event", "node.worktree_diff_answer_failed"), slog.String("error", err.Error()))
		}
	}()

	return nil
}

func (d *Daemon) worktreeDiff(ctx context.Context, req nodeproto.WorktreeDiffRequest) nodeproto.WorktreeDiffResult {
	refuse := func(code, msg string) nodeproto.WorktreeDiffResult {
		return nodeproto.WorktreeDiffResult{Error: &nodeproto.WorktreeDiffError{Code: code, Message: msg}}
	}

	if d.cfg.WorktreeDiff == nil {
		return refuse(nodeproto.WorktreeDiffErrFailed, "this node does not support worktree diffs")
	}
	if d.cfg.WorktreeRoot == "" {
		return refuse(nodeproto.WorktreeDiffErrInvalidPath, "this node keeps no worktrees")
	}

	root, err := filepath.EvalSymlinks(d.cfg.WorktreeRoot)
	if err != nil {
		return refuse(nodeproto.WorktreeDiffErrFailed, "reading the worktree root: "+err.Error())
	}

	place, err := filepath.EvalSymlinks(req.Worktree)
	if errors.Is(err, fs.ErrNotExist) {
		return refuse(nodeproto.WorktreeDiffErrGone, "the worktree "+req.Worktree+" is not there any more")
	}
	if err != nil || !filepath.IsAbs(req.Worktree) || !workspacefs.Inside(root, place) || place == root {
		return refuse(nodeproto.WorktreeDiffErrInvalidPath, req.Worktree+" is not a worktree of this node")
	}

	diff, err := d.cfg.WorktreeDiff.DiffWorktree(ctx, place, req.BaseRef, worktree.WorktreeDiffOptions{
		Scope:        req.Scope,
		Path:         req.Path,
		MetadataOnly: req.MetadataOnly,
		MaxBytes:     req.MaxBytes,
	})
	if err != nil {
		if errors.Is(err, worktree.ErrInvalidDiffOption) {
			return refuse(nodeproto.WorktreeDiffErrInvalidPath, err.Error())
		}
		return refuse(nodeproto.WorktreeDiffErrFailed, err.Error())
	}

	files := make([]nodeproto.WorktreeDiffFile, 0, len(diff.Files))
	for _, f := range diff.Files {
		files = append(files, nodeproto.WorktreeDiffFile{
			Path:         f.Path,
			PreviousPath: f.PreviousPath,
			ChangeType:   f.ChangeType,
			Additions:    f.Additions,
			Deletions:    f.Deletions,
			Binary:       f.Binary,
		})
	}

	return nodeproto.WorktreeDiffResult{
		BaseRef:    diff.BaseRef,
		HeadRef:    diff.HeadRef,
		MergeBase:  diff.MergeBase,
		Patch:      diff.Patch,
		Truncated:  diff.Truncated,
		Incomplete: diff.Incomplete,
		Files:      files,
	}
}
