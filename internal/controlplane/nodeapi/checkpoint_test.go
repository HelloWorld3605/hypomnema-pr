package nodeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestCheckpointReportsAndRPC(t *testing.T) {
	t.Parallel()

	p := newPlane(t)
	ctx := t.Context()

	conn := p.connect()

	// Offline node returns ErrUnavailable.
	_, err := p.api.DiffCheckpoints(ctx, "node_offline", "/srv/wt/r/t", "refs/hypomnema/checkpoints/t/d/pre",
		"refs/hypomnema/checkpoints/t/d/post", 0)
	require.ErrorIs(t, err, orchestration.ErrUnavailable)

	// Start a repo-backed Task and report pre/post checkpoints via Started and Finished reports.
	run, err := p.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "checkpoint rpc", Repo: "owner/repo", CreatedBy: "owner",
	})
	require.NoError(t, err)
	tasks, err := p.svc.CreateTasks(ctx, run.ID, []orchestration.NewTask{
		{Ref: "impl", Profile: "implementer", Spec: "do work"},
	})
	require.NoError(t, err)
	task := tasks[0]

	d, err := p.svc.CreateDispatch(ctx, task.ID, orchestration.DispatchSpec{
		NodeID:     p.node.ID,
		Worktree:   "/srv/wt/" + run.ID + "/" + task.ID,
		Runtime:    "claude",
		AccountRef: "gateway",
	})
	require.NoError(t, err)

	offerMsg := p.next(conn, nodeproto.TypeOffer)
	var offer nodeproto.Offer
	require.NoError(t, json.Unmarshal(offerMsg.Payload, &offer))
	require.Equal(t, d.ID, offer.DispatchID)

	ack := p.report(conn, nodeproto.Report{Kind: nodeproto.ReportAccept, DispatchID: d.ID})
	require.Equal(t, nodeproto.AckCommitted, ack.Status)
	var acc nodeproto.Accepted
	require.NoError(t, json.Unmarshal(ack.Response, &acc))

	preRef := "refs/hypomnema/checkpoints/" + task.ID + "/" + d.ID + "/pre"
	postRef := "refs/hypomnema/checkpoints/" + task.ID + "/" + d.ID + "/post"

	ack = p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportStarted, DispatchID: d.ID, Epoch: acc.Epoch,
		Payload: payload(t, nodeproto.Started{
			ProcessRef:    "shim:100",
			CLISessionRef: "ses_1",
			Checkpoint: &nodeproto.Checkpoint{
				Phase:     "pre",
				Ref:       preRef,
				CommitOID: "1111111111111111111111111111111111111111",
				HeadOID:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			},
		}),
	})
	require.Equal(t, nodeproto.AckCommitted, ack.Status)

	ack = p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportFinished, DispatchID: d.ID, Epoch: acc.Epoch,
		Payload: payload(t, nodeproto.Finished{
			Summary: "done",
			Exit:    nodeproto.Exit{Kind: "exited"},
			Checkpoint: &nodeproto.Checkpoint{
				Phase:     "post",
				Ref:       postRef,
				CommitOID: "2222222222222222222222222222222222222222",
				HeadOID:   "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			},
		}),
	})
	require.Equal(t, nodeproto.AckCommitted, ack.Status)

	cps, err := p.svc.ListTaskCheckpoints(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, cps, 2)
	assert.Equal(t, orchestration.CheckpointPhasePre, cps[0].Phase)
	assert.Equal(t, preRef, cps[0].RefName)
	assert.Equal(t, orchestration.CheckpointPhasePost, cps[1].Phase)
	assert.Equal(t, postRef, cps[1].RefName)

	// DiffCheckpoints RPC round-trip over WebSocket + PathCheckpoint.
	diffDone := make(chan struct{})
	var (
		gotDiff orchestration.CheckpointDiff
		diffErr error
	)
	go func() {
		defer close(diffDone)
		gotDiff, diffErr = p.api.DiffCheckpoints(ctx, p.node.ID, offer.Worktree, preRef, postRef, 4096)
	}()

	reqMsg := p.next(conn, nodeproto.TypeCheckpointRequest)
	var cpReq nodeproto.CheckpointRequest
	require.NoError(t, json.Unmarshal(reqMsg.Payload, &cpReq))
	assert.Equal(t, nodeproto.CheckpointActionDiff, cpReq.Action)
	assert.Equal(t, preRef, cpReq.FromRef)
	assert.Equal(t, postRef, cpReq.ToRef)
	assert.Equal(t, 4096, cpReq.MaxBytes)

	postCheckpointAnswer(t, p, cpReq.RequestID, nodeproto.CheckpointResult{
		Patch: "diff --git a/foo.go b/foo.go\n+ok\n",
		Files: []nodeproto.CheckpointFile{{Path: "foo.go", Additions: 1}},
	})
	<-diffDone
	require.NoError(t, diffErr)
	assert.Equal(t, "diff --git a/foo.go b/foo.go\n+ok\n", gotDiff.Patch)
	require.Len(t, gotDiff.Files, 1)
	assert.Equal(t, "foo.go", gotDiff.Files[0].Path)

	// RestoreCheckpoint RPC round-trip + error mapping.
	restoreDone := make(chan struct{})
	var (
		gotRestore orchestration.RestoreCheckpointResult
		restoreErr error
	)
	preRewindRef := "refs/hypomnema/checkpoints/" + task.ID + "/rwd_1/pre-rewind"
	go func() {
		defer close(restoreDone)
		gotRestore, restoreErr = p.api.RestoreCheckpoint(ctx, p.node.ID, offer.Worktree, preRef, preRewindRef)
	}()

	reqMsg = p.next(conn, nodeproto.TypeCheckpointRequest)
	cpReq = nodeproto.CheckpointRequest{}
	require.NoError(t, json.Unmarshal(reqMsg.Payload, &cpReq))
	assert.Equal(t, nodeproto.CheckpointActionRestore, cpReq.Action)
	assert.Equal(t, preRef, cpReq.TargetRef)
	assert.Equal(t, preRewindRef, cpReq.PreRewindRef)

	postCheckpointAnswer(t, p, cpReq.RequestID, nodeproto.CheckpointResult{
		TargetCommitOID: "1111111111111111111111111111111111111111",
		PreRewindRef:    preRewindRef,
		PreRewindOID:    "9999999999999999999999999999999999999999",
	})
	<-restoreDone
	require.NoError(t, restoreErr)
	assert.Equal(t, preRewindRef, gotRestore.PreRewindRef)
	assert.Equal(t, "9999999999999999999999999999999999999999", gotRestore.PreRewindOID)

	// Error mapping: CheckpointErrNotFound -> orchestration.ErrNotFound.
	errDone := make(chan error, 1)
	go func() {
		_, err := p.api.RestoreCheckpoint(ctx, p.node.ID, offer.Worktree, preRef, preRewindRef)
		errDone <- err
	}()
	reqMsg = p.next(conn, nodeproto.TypeCheckpointRequest)
	cpReq = nodeproto.CheckpointRequest{}
	require.NoError(t, json.Unmarshal(reqMsg.Payload, &cpReq))
	postCheckpointAnswer(t, p, cpReq.RequestID, nodeproto.CheckpointResult{
		Error: &nodeproto.CheckpointError{Code: nodeproto.CheckpointErrNotFound, Message: "missing ref"},
	})
	require.ErrorIs(t, <-errDone, orchestration.ErrNotFound)
}

func postCheckpointAnswer(t *testing.T, p *plane, requestID string, res nodeproto.CheckpointResult) {
	t.Helper()

	body, err := json.Marshal(res)
	require.NoError(t, err)

	target := p.srv.URL + nodeproto.PathCheckpoint + "?request=" + url.QueryEscape(requestID)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}
