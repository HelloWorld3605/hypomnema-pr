package nodeapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// pendingWorktreeDiff is a worktree diff RPC a node has been sent (issue #1981).
type pendingWorktreeDiff struct {
	nodeID  string
	arrived chan nodeproto.WorktreeDiffResult
}

// DiffWorktree asks a node for the changed-file summary and optional unified patch of a worktree.
func (s *Server) DiffWorktree(
	ctx context.Context, nodeID, worktree, baseRef string, opts orchestration.WorktreeDiffOptions,
) (orchestration.WorktreeDiff, error) {
	res, err := s.worktreeDiff(ctx, nodeID, nodeproto.WorktreeDiffRequest{
		Worktree:     worktree,
		BaseRef:      baseRef,
		Scope:        string(opts.Scope),
		Path:         opts.Path,
		MetadataOnly: opts.MetadataOnly,
		MaxBytes:     opts.MaxBytes,
	})
	if err != nil {
		return orchestration.WorktreeDiff{}, err
	}
	if res.Error != nil {
		return orchestration.WorktreeDiff{}, worktreeDiffError(res.Error)
	}

	files := make([]orchestration.WorktreeDiffFile, 0, len(res.Files))
	for _, f := range res.Files {
		files = append(files, orchestration.WorktreeDiffFile{
			Path:         f.Path,
			PreviousPath: f.PreviousPath,
			ChangeType:   orchestration.WorktreeDiffChangeType(f.ChangeType),
			Additions:    f.Additions,
			Deletions:    f.Deletions,
			Binary:       f.Binary,
		})
	}

	return orchestration.WorktreeDiff{
		BaseRef:    res.BaseRef,
		HeadRef:    res.HeadRef,
		MergeBase:  res.MergeBase,
		Patch:      res.Patch,
		Truncated:  res.Truncated,
		Incomplete: res.Incomplete,
		Files:      files,
	}, nil
}

func (s *Server) worktreeDiff(
	ctx context.Context, nodeID string, ask nodeproto.WorktreeDiffRequest,
) (nodeproto.WorktreeDiffResult, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nodeproto.WorktreeDiffResult{}, fmt.Errorf("naming a worktree diff request: %w", err)
	}

	id := hex.EncodeToString(raw)
	ask.RequestID = id
	pending := &pendingWorktreeDiff{nodeID: nodeID, arrived: make(chan nodeproto.WorktreeDiffResult, 1)}

	s.mu.Lock()
	sess := s.sessions[nodeID]
	if sess != nil {
		s.worktreeDiffs[id] = pending
	}
	s.mu.Unlock()

	if sess == nil {
		return nodeproto.WorktreeDiffResult{}, fmt.Errorf("%w: the machine is offline", orchestration.ErrUnavailable)
	}

	defer func() {
		s.mu.Lock()
		delete(s.worktreeDiffs, id)
		s.mu.Unlock()
	}()

	if err := sess.send(ctx, nodeproto.TypeWorktreeDiffRequest, ask); err != nil {
		return nodeproto.WorktreeDiffResult{}, err
	}

	timer := time.NewTimer(nodeproto.WorktreeDiffAnswerWithin)
	defer timer.Stop()

	select {
	case res, ok := <-pending.arrived:
		if !ok {
			return nodeproto.WorktreeDiffResult{}, fmt.Errorf(
				"%w: the machine disconnected before answering", orchestration.ErrUnavailable,
			)
		}
		return res, nil
	case <-timer.C:
		return nodeproto.WorktreeDiffResult{}, fmt.Errorf(
			"%w: the machine did not answer within %s; it may run a version that does not support worktree diffs",
			orchestration.ErrUnavailable, nodeproto.WorktreeDiffAnswerWithin,
		)
	case <-ctx.Done():
		return nodeproto.WorktreeDiffResult{}, ctx.Err()
	}
}

// worktreeDiffAnswer receives a node's answer to a worktree_diff_request it was sent.
func (s *Server) worktreeDiffAnswer(w http.ResponseWriter, r *http.Request) {
	n, _, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	id := r.URL.Query().Get("request")

	s.mu.Lock()
	pending := s.worktreeDiffs[id]
	if pending != nil && pending.nodeID == n.ID {
		delete(s.worktreeDiffs, id)
	} else {
		pending = nil
	}
	s.mu.Unlock()

	if pending == nil {
		http.Error(w, "unknown worktree diff request", http.StatusNotFound)
		return
	}

	var res nodeproto.WorktreeDiffResult
	body := http.MaxBytesReader(w, r.Body, nodeproto.MaxWorktreeDiffAnswerBytes)
	if err := json.NewDecoder(body).Decode(&res); err != nil {
		res = nodeproto.WorktreeDiffResult{Error: &nodeproto.WorktreeDiffError{
			Code:    nodeproto.WorktreeDiffErrFailed,
			Message: "the machine's worktree diff answer could not be read: " + err.Error(),
		}}
	}

	pending.arrived <- res
	w.WriteHeader(http.StatusNoContent)
}

// loseWorktreeDiffs wakes pending worktree diff RPCs for a disconnected session. s.mu is held.
func (s *Server) loseWorktreeDiffs(sess *session) {
	for id, pending := range s.worktreeDiffs {
		if pending.nodeID == sess.nodeID {
			delete(s.worktreeDiffs, id)
			close(pending.arrived)
		}
	}
}

func worktreeDiffError(e *nodeproto.WorktreeDiffError) error {
	switch e.Code {
	case nodeproto.WorktreeDiffErrGone:
		return fmt.Errorf("%w: %s", orchestration.ErrNotFound, e.Message)
	case nodeproto.WorktreeDiffErrInvalidPath:
		return fmt.Errorf("%w: %s", orchestration.ErrInvalid, e.Message)
	default:
		return errors.New(e.Message)
	}
}
