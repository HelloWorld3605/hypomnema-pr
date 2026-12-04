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

// pendingCheckpoint is a checkpoint diff or restore RPC a node has been sent (issue #1980).
type pendingCheckpoint struct {
	nodeID  string
	arrived chan nodeproto.CheckpointResult
}

// DiffCheckpoints asks a node for the file summary and unified patch between two hidden checkpoint refs.
func (s *Server) DiffCheckpoints(
	ctx context.Context, nodeID, worktree, fromRef, toRef string, maxBytes int,
) (orchestration.CheckpointDiff, error) {
	res, err := s.checkpoint(ctx, nodeID, nodeproto.CheckpointRequest{
		Worktree: worktree,
		Action:   nodeproto.CheckpointActionDiff,
		FromRef:  fromRef,
		ToRef:    toRef,
		MaxBytes: maxBytes,
	})
	if err != nil {
		return orchestration.CheckpointDiff{}, err
	}
	if res.Error != nil {
		return orchestration.CheckpointDiff{}, checkpointError(res.Error)
	}

	files := make([]orchestration.CheckpointFile, 0, len(res.Files))
	for _, f := range res.Files {
		files = append(files, orchestration.CheckpointFile{
			Path:      f.Path,
			Additions: f.Additions,
			Deletions: f.Deletions,
			Binary:    f.Binary,
		})
	}

	return orchestration.CheckpointDiff{
		Patch:     res.Patch,
		Truncated: res.Truncated,
		Files:     files,
	}, nil
}

// RestoreCheckpoint asks a node to rewind a worktree to targetRef after capturing preRewindRef.
func (s *Server) RestoreCheckpoint(
	ctx context.Context, nodeID, worktree, targetRef, preRewindRef string,
) (orchestration.RestoreCheckpointResult, error) {
	res, err := s.checkpoint(ctx, nodeID, nodeproto.CheckpointRequest{
		Worktree:     worktree,
		Action:       nodeproto.CheckpointActionRestore,
		TargetRef:    targetRef,
		PreRewindRef: preRewindRef,
	})
	if err != nil {
		return orchestration.RestoreCheckpointResult{}, err
	}
	if res.Error != nil {
		return orchestration.RestoreCheckpointResult{}, checkpointError(res.Error)
	}

	return orchestration.RestoreCheckpointResult{
		TargetCommitOID: res.TargetCommitOID,
		PreRewindRef:    res.PreRewindRef,
		PreRewindOID:    res.PreRewindOID,
	}, nil
}

func (s *Server) checkpoint(
	ctx context.Context, nodeID string, ask nodeproto.CheckpointRequest,
) (nodeproto.CheckpointResult, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nodeproto.CheckpointResult{}, fmt.Errorf("naming a checkpoint request: %w", err)
	}

	id := hex.EncodeToString(raw)
	ask.RequestID = id
	pending := &pendingCheckpoint{nodeID: nodeID, arrived: make(chan nodeproto.CheckpointResult, 1)}

	s.mu.Lock()
	sess := s.sessions[nodeID]
	if sess != nil {
		s.checkpoints[id] = pending
	}
	s.mu.Unlock()

	if sess == nil {
		return nodeproto.CheckpointResult{}, fmt.Errorf("%w: the machine is offline", orchestration.ErrUnavailable)
	}

	defer func() {
		s.mu.Lock()
		delete(s.checkpoints, id)
		s.mu.Unlock()
	}()

	if err := sess.send(ctx, nodeproto.TypeCheckpointRequest, ask); err != nil {
		return nodeproto.CheckpointResult{}, err
	}

	timer := time.NewTimer(nodeproto.CheckpointAnswerWithin)
	defer timer.Stop()

	select {
	case res, ok := <-pending.arrived:
		if !ok {
			return nodeproto.CheckpointResult{}, fmt.Errorf(
				"%w: the machine disconnected before answering", orchestration.ErrUnavailable,
			)
		}
		return res, nil
	case <-timer.C:
		return nodeproto.CheckpointResult{}, fmt.Errorf(
			"%w: the machine did not answer within %s; it may run a version that does not support checkpoints",
			orchestration.ErrUnavailable, nodeproto.CheckpointAnswerWithin,
		)
	case <-ctx.Done():
		return nodeproto.CheckpointResult{}, ctx.Err()
	}
}

// checkpointAnswer receives a node's answer to a checkpoint_request it was sent.
func (s *Server) checkpointAnswer(w http.ResponseWriter, r *http.Request) {
	n, _, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	id := r.URL.Query().Get("request")

	s.mu.Lock()
	pending := s.checkpoints[id]
	if pending != nil && pending.nodeID == n.ID {
		delete(s.checkpoints, id)
	} else {
		pending = nil
	}
	s.mu.Unlock()

	if pending == nil {
		http.Error(w, "unknown checkpoint request", http.StatusNotFound)
		return
	}

	var res nodeproto.CheckpointResult
	body := http.MaxBytesReader(w, r.Body, nodeproto.MaxCheckpointAnswerBytes)
	if err := json.NewDecoder(body).Decode(&res); err != nil {
		res = nodeproto.CheckpointResult{Error: &nodeproto.CheckpointError{
			Code:    nodeproto.CheckpointErrFailed,
			Message: "the machine's checkpoint answer could not be read: " + err.Error(),
		}}
	}

	pending.arrived <- res
	w.WriteHeader(http.StatusNoContent)
}

// loseCheckpoints wakes pending checkpoint RPCs for a disconnected session. s.mu is held.
func (s *Server) loseCheckpoints(sess *session) {
	for id, pending := range s.checkpoints {
		if pending.nodeID == sess.nodeID {
			delete(s.checkpoints, id)
			close(pending.arrived)
		}
	}
}

func checkpointError(e *nodeproto.CheckpointError) error {
	switch e.Code {
	case nodeproto.CheckpointErrNotFound, nodeproto.CheckpointErrGone:
		return fmt.Errorf("%w: %s", orchestration.ErrNotFound, e.Message)
	case nodeproto.CheckpointErrInvalidPath:
		return fmt.Errorf("%w: %s", orchestration.ErrInvalid, e.Message)
	default:
		return errors.New(e.Message)
	}
}
