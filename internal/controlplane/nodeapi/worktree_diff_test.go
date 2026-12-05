package nodeapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestWorktreeDiffRPC(t *testing.T) {
	t.Parallel()

	p := newPlane(t)
	ctx := t.Context()

	conn := p.connect()
	// The session registers after the upgrade; an RPC started before that
	// returns ErrUnavailable without writing a request, and the read below
	// would only end on its deadline.
	require.Eventually(t, func() bool { return p.api.Online(p.node.ID) }, 30*time.Second, 10*time.Millisecond)

	// Offline node returns ErrUnavailable.
	_, err := p.api.DiffWorktree(ctx, "node_offline", "/srv/wt/r/t", "main", orchestration.WorktreeDiffOptions{})
	require.ErrorIs(t, err, orchestration.ErrUnavailable)

	// Happy-path round-trip over WebSocket + PathWorktreeDiff.
	done := make(chan struct{})
	var (
		got    orchestration.WorktreeDiff
		rpcErr error
	)
	go func() {
		defer close(done)
		got, rpcErr = p.api.DiffWorktree(ctx, p.node.ID, "/srv/wt/run_1/tsk_1", "main", orchestration.WorktreeDiffOptions{
			Scope:        orchestration.WorktreeDiffScopeBranch,
			Path:         "foo.go",
			MetadataOnly: false,
			MaxBytes:     4096,
		})
	}()

	reqMsg := p.next(conn, nodeproto.TypeWorktreeDiffRequest)
	var req nodeproto.WorktreeDiffRequest
	require.NoError(t, json.Unmarshal(reqMsg.Payload, &req))
	assert.Equal(t, "/srv/wt/run_1/tsk_1", req.Worktree)
	assert.Equal(t, "main", req.BaseRef)
	assert.Equal(t, nodeproto.WorktreeDiffScopeBranch, req.Scope)
	assert.Equal(t, "foo.go", req.Path)
	assert.Equal(t, 4096, req.MaxBytes)

	postWorktreeDiffAnswer(t, p, req.RequestID, nodeproto.WorktreeDiffResult{
		BaseRef:   "main",
		HeadRef:   "hyp/tsk_1",
		MergeBase: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Patch:     "diff --git a/foo.go b/foo.go\n+ok\n",
		Files: []nodeproto.WorktreeDiffFile{
			{Path: "foo.go", ChangeType: "change", Additions: 1, Deletions: 0},
		},
	})

	<-done
	require.NoError(t, rpcErr)
	assert.Equal(t, "main", got.BaseRef)
	assert.Equal(t, "hyp/tsk_1", got.HeadRef)
	assert.Equal(t, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", got.MergeBase)
	assert.Contains(t, got.Patch, "+ok")
	require.Len(t, got.Files, 1)
	assert.Equal(t, orchestration.WorktreeDiffChangeModified, got.Files[0].ChangeType)

	// Node-side gone error maps to orchestration.ErrNotFound.
	doneErr := make(chan struct{})
	go func() {
		defer close(doneErr)
		_, rpcErr = p.api.DiffWorktree(ctx, p.node.ID, "/srv/wt/run_1/gone", "main", orchestration.WorktreeDiffOptions{})
	}()

	reqMsg = p.next(conn, nodeproto.TypeWorktreeDiffRequest)
	require.NoError(t, json.Unmarshal(reqMsg.Payload, &req))
	postWorktreeDiffAnswer(t, p, req.RequestID, nodeproto.WorktreeDiffResult{
		Error: &nodeproto.WorktreeDiffError{Code: nodeproto.WorktreeDiffErrGone, Message: "gone"},
	})
	<-doneErr
	require.ErrorIs(t, rpcErr, orchestration.ErrNotFound)

	// Disconnect wakes pending worktree diff RPC with ErrUnavailable.
	doneDrop := make(chan struct{})
	go func() {
		defer close(doneDrop)
		_, rpcErr = p.api.DiffWorktree(ctx, p.node.ID, "/srv/wt/run_1/tsk_1", "main", orchestration.WorktreeDiffOptions{})
	}()

	_ = p.next(conn, nodeproto.TypeWorktreeDiffRequest)
	require.NoError(t, conn.CloseNow())
	<-doneDrop
	require.ErrorIs(t, rpcErr, orchestration.ErrUnavailable)
}

func postWorktreeDiffAnswer(t *testing.T, p *plane, requestID string, res nodeproto.WorktreeDiffResult) {
	t.Helper()

	body, err := json.Marshal(res)
	require.NoError(t, err)
	target := p.srv.URL + nodeproto.PathWorktreeDiff + "?request=" + url.QueryEscape(requestID)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}
