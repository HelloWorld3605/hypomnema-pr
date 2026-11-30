package statedb

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func openDB(t *testing.T) *DB {
	t.Helper()

	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	return db
}

// Scenario: an offer seen twice is recorded once with one accept; the accept
// the start and the final report wait in the outbox in order until acknowledged.
func TestOfferAcceptAndEndGoThroughTheOutbox(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openDB(t)
	offer := nodeproto.Offer{DispatchID: "dsp_1", Spec: "x", Worktree: "/srv/wt/r/t"}
	accept := nodeproto.Report{ReportID: "rep_1", Kind: nodeproto.ReportAccept, DispatchID: "dsp_1"}

	added, err := db.AddOffer(ctx, offer, accept)
	require.NoError(t, err)
	assert.True(t, added)

	added, err = db.AddOffer(ctx, offer, nodeproto.Report{ReportID: "rep_2", Kind: nodeproto.ReportAccept})
	require.NoError(t, err)
	assert.False(t, added, "an offer seen again queues nothing")

	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 1, CLISessionRef: "sess_1"})
	require.NoError(t, err)
	require.NoError(t, db.Start(ctx, "pid:42@1", nodeproto.Report{ReportID: "rep_started", Kind: nodeproto.ReportStarted,
		DispatchID: "dsp_1", Epoch: 1}))
	_, err = db.End(ctx, "dsp_1", nodeproto.Report{ReportID: "rep_3", Kind: nodeproto.ReportFinished,
		DispatchID: "dsp_1", Epoch: 1})
	require.NoError(t, err)

	d, err := db.Get(ctx, "dsp_1")
	require.NoError(t, err)
	assert.Equal(t, StateEnded, d.State)
	assert.Equal(t, 1, d.Epoch)
	assert.Equal(t, "pid:42@1", d.ProcessRef)
	assert.True(t, d.StartQueued)
	assert.Equal(t, offer, d.Offer)
	require.NotNil(t, d.Accepted)
	assert.Equal(t, "sess_1", d.Accepted.CLISessionRef)

	starting, err := db.StartPending(ctx, "dsp_1")
	require.NoError(t, err)
	assert.True(t, starting)

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 3)
	assert.Equal(t, []string{"rep_1", "rep_started", "rep_3"},
		[]string{pending[0].ReportID, pending[1].ReportID, pending[2].ReportID})

	require.NoError(t, db.Done(ctx, "rep_1"))
	require.NoError(t, db.Done(ctx, "rep_started"))
	starting, err = db.StartPending(ctx, "dsp_1")
	require.NoError(t, err)
	assert.False(t, starting, "an acknowledged start no longer holds the Dispatch's reports")
	require.NoError(t, db.Remove(ctx, "dsp_1"))

	_, err = db.Get(ctx, "dsp_1")
	require.ErrorIs(t, err, ErrNotFound)

	_, err = db.Report(ctx, "rep_1")
	require.ErrorIs(t, err, ErrNotFound)

	r, err := db.Report(ctx, "rep_3")
	require.NoError(t, err)
	assert.Equal(t, nodeproto.ReportFinished, r.Kind)
}

// Scenario: review round 1 of PR #1467. A node before issue #1444 recorded the process reference alone, before it
// queued the start: such a row reads with no start queued.
func TestAnOlderNodesProcessRefIsNoQueuedStart(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openDB(t)
	_, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: "dsp_1"},
		nodeproto.Report{ReportID: "rep_1", Kind: nodeproto.ReportAccept, DispatchID: "dsp_1"})
	require.NoError(t, err)
	require.NoError(t, db.update(ctx, `UPDATE dispatches SET process_ref = ? WHERE id = ?`, "shim:42", "dsp_1"))

	d, err := db.Get(ctx, "dsp_1")
	require.NoError(t, err)
	assert.Equal(t, "shim:42", d.ProcessRef)
	assert.False(t, d.StartQueued)
}

// Scenario: review of draft PR #1499 (issue #1497). The worker ends while a reattach's answer is being applied: its
// final report is queued at epoch 1 before the answer is written. The answer keeps the Dispatch ended, never
// accepted again, and moves the final report to epoch 2 under a new id; the report sent at epoch 1 is gone.
func TestAReattachAnsweredAfterTheWorkerEndedMovesItsFinalReport(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openDB(t)
	_, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: "dsp_1"},
		nodeproto.Report{ReportID: "rep_accept", Kind: nodeproto.ReportAccept, DispatchID: "dsp_1"})
	require.NoError(t, err)
	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 1})
	require.NoError(t, err)
	require.NoError(t, db.Done(ctx, "rep_accept"))
	require.NoError(t, db.Enqueue(ctx, nodeproto.Report{
		ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: "dsp_1", Epoch: 1,
	}))

	final, err := db.End(ctx, "dsp_1", nodeproto.Report{ReportID: "rep_final", Kind: nodeproto.ReportFinished,
		DispatchID: "dsp_1", Epoch: 7})
	require.NoError(t, err)
	assert.Equal(t, 1, final.Epoch, "a final report carries the epoch held as the worker ends")

	again, err := db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2})
	require.NoError(t, err)

	d, err := db.Get(ctx, "dsp_1")
	require.NoError(t, err)
	assert.Equal(t, StateEnded, d.State, "an ended Dispatch is never accepted again")
	assert.Equal(t, 2, d.Epoch)

	require.Len(t, again, 1)
	assert.Equal(t, nodeproto.ReportFinished, again[0].Kind)
	assert.Equal(t, 2, again[0].Epoch)
	assert.NotEqual(t, "rep_final", again[0].ReportID)

	_, err = db.Report(ctx, "rep_final")
	require.ErrorIs(t, err, ErrNotFound, "the answer to the copy sent at epoch 1 finds nothing to act on")

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	assert.Equal(t, []nodeproto.Report{
		{ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: "dsp_1", Epoch: 1}, again[0],
	}, pending)

	// The same answer again (a replayed reattach) moves nothing more.
	repeat, err := db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2})
	require.NoError(t, err)
	assert.Empty(t, repeat)
}
