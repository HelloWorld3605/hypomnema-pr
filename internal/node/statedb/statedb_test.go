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

	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 1, CLISessionRef: "sess_1"}, false)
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
	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 1}, false)
	require.NoError(t, err)
	require.NoError(t, db.Done(ctx, "rep_accept"))
	require.NoError(t, db.Enqueue(ctx, nodeproto.Report{
		ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: "dsp_1", Epoch: 1,
	}))

	final, err := db.End(ctx, "dsp_1", nodeproto.Report{ReportID: "rep_final", Kind: nodeproto.ReportFinished,
		DispatchID: "dsp_1", Epoch: 7})
	require.NoError(t, err)
	assert.Equal(t, 1, final.Epoch, "a final report carries the epoch held as the worker ends")

	again, err := db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, false)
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
	repeat, err := db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, false)
	require.NoError(t, err)
	assert.Empty(t, repeat)
}

// heldAtOne holds dsp_1 accepted at epoch 1, with an empty outbox.
func heldAtOne(t *testing.T, db *DB) {
	t.Helper()

	ctx := t.Context()
	_, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: "dsp_1"},
		nodeproto.Report{ReportID: "rep_accept", Kind: nodeproto.ReportAccept, DispatchID: "dsp_1"})
	require.NoError(t, err)
	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 1}, false)
	require.NoError(t, err)
	require.NoError(t, db.Done(ctx, "rep_accept"))
}

// Scenario (issue #1553, Q1 and Q6): questions and answer-acks wait in the outbox at epoch 1, some queued before the
// reattach and some after it. The reattach's answer, from a control plane that said asks_across_epochs, moves every
// one of them to epoch 2 in the same transaction: the same report ids, in the same order, and nothing else moved.
// From a control plane that did not say it, nothing moves, and the node replays as before.
func TestAReattachMovesTheQueuedQuestionsToItsEpoch(t *testing.T) {
	t.Parallel()

	queue := func(t *testing.T, db *DB) []nodeproto.Report {
		t.Helper()

		reports := []nodeproto.Report{
			{ReportID: "rep_q1", Kind: nodeproto.ReportQuestion, DispatchID: "dsp_1", Epoch: 1, Payload: []byte(`{"text":"a"}`)},
			{ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: "dsp_1", Epoch: 1},
			{ReportID: "rep_effect", Kind: nodeproto.ReportEffect, DispatchID: "dsp_1", Epoch: 1},
			{ReportID: "rep_ack", Kind: nodeproto.ReportAnswerAck, DispatchID: "dsp_1", Epoch: 1},
			{ReportID: "rep_other", Kind: nodeproto.ReportQuestion, DispatchID: "dsp_2", Epoch: 1},
			{ReportID: "rep_q2", Kind: nodeproto.ReportQuestion, DispatchID: "dsp_1", Epoch: 1, Payload: []byte(`{"text":"b"}`)},
		}
		for _, r := range reports {
			require.NoError(t, db.Enqueue(t.Context(), r))
		}

		return reports
	}

	t.Run("asks across epochs", func(t *testing.T) {
		t.Parallel()

		db := openDB(t)
		heldAtOne(t, db)
		queued := queue(t, db)

		moved, err := db.Accept(t.Context(), "dsp_1", nodeproto.Accepted{Epoch: 2}, true)
		require.NoError(t, err)

		at := func(r nodeproto.Report, epoch int) nodeproto.Report {
			r.Epoch = epoch

			return r
		}
		assert.Equal(t, []nodeproto.Report{at(queued[0], 2), at(queued[3], 2), at(queued[5], 2)}, moved,
			"the questions and answer-acks of the Dispatch, in queue order, with their ids")

		pending, err := db.Pending(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []nodeproto.Report{
			at(queued[0], 2), queued[1], queued[2], at(queued[3], 2), queued[4], at(queued[5], 2),
		}, pending, "each keeps its place; the reattach, an effect and another Dispatch's question are untouched")

		again, err := db.Accept(t.Context(), "dsp_1", nodeproto.Accepted{Epoch: 2}, true)
		require.NoError(t, err)
		assert.Empty(t, again, "the same answer again moves nothing more")
	})

	t.Run("a control plane that does not say it", func(t *testing.T) {
		t.Parallel()

		db := openDB(t)
		heldAtOne(t, db)
		queued := queue(t, db)

		moved, err := db.Accept(t.Context(), "dsp_1", nodeproto.Accepted{Epoch: 2}, false)
		require.NoError(t, err)
		assert.Empty(t, moved)

		pending, err := db.Pending(t.Context())
		require.NoError(t, err)
		assert.Equal(t, queued, pending)
	})
}

// Scenario (issue #1553, Q1 and Q5): a question is queued at the epoch the node holds, read as it is queued; queued
// again under its id, after a reattach moved the Dispatch on, it stays the report it was, once.
func TestAQuestionIsQueuedAtTheEpochHeldAndOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openDB(t)
	heldAtOne(t, db)

	q := nodeproto.Report{ReportID: "rep_dsp_1_q7", Kind: nodeproto.ReportQuestion, DispatchID: "dsp_1", Epoch: 9}
	queued, err := db.EnqueueHeld(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, 1, queued.Epoch, "the epoch held, not the one given")

	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, false)
	require.NoError(t, err)

	again, err := db.EnqueueHeld(ctx, q)
	require.NoError(t, err)
	assert.Equal(t, queued, again, "the report as queued first")

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	assert.Equal(t, []nodeproto.Report{queued}, pending)

	_, err = db.EnqueueHeld(ctx, nodeproto.Report{ReportID: "rep_x", Kind: nodeproto.ReportQuestion, DispatchID: "dsp_9"})
	require.ErrorIs(t, err, ErrNotFound, "a Dispatch the node does not hold")
}

// Scenario (issue #1553, Q2): a reattach waits for its answer while it is not older than the epoch held; once the
// answer moved the epoch, the reattach left in the outbox no longer holds anything back.
func TestAReattachIsPendingUntilItsAnswerMovesTheEpoch(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openDB(t)
	heldAtOne(t, db)

	pending, err := db.ReattachPending(ctx, "dsp_1")
	require.NoError(t, err)
	assert.False(t, pending, "no reattach queued")

	require.NoError(t, db.Enqueue(ctx, nodeproto.Report{
		ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: "dsp_1", Epoch: 1,
	}))

	pending, err = db.ReattachPending(ctx, "dsp_1")
	require.NoError(t, err)
	assert.True(t, pending)

	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, true)
	require.NoError(t, err)

	pending, err = db.ReattachPending(ctx, "dsp_1")
	require.NoError(t, err)
	assert.False(t, pending, "answered: the one left in the outbox is stale")
}

// Scenario (issue #1553, Q4): a withdrawn question is taken out of the outbox, and only that Dispatch's question.
func TestAWithdrawnQuestionIsTakenOutOfTheOutbox(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openDB(t)
	heldAtOne(t, db)

	q := nodeproto.Report{ReportID: "rep_q", Kind: nodeproto.ReportQuestion, DispatchID: "dsp_1", Epoch: 1}
	ack := nodeproto.Report{ReportID: "rep_ack", Kind: nodeproto.ReportAnswerAck, DispatchID: "dsp_1", Epoch: 1}
	require.NoError(t, db.Enqueue(ctx, q))
	require.NoError(t, db.Enqueue(ctx, ack))

	asks, err := db.QueuedQuestions(ctx, "dsp_1")
	require.NoError(t, err)
	assert.Equal(t, []nodeproto.Report{q}, asks)

	require.NoError(t, db.DropQuestion(ctx, "dsp_2", "rep_q"))
	require.NoError(t, db.DropQuestion(ctx, "dsp_1", "rep_ack"))

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	assert.Equal(t, []nodeproto.Report{q, ack}, pending, "another Dispatch's, or another kind, is not taken")

	require.NoError(t, db.DropQuestion(ctx, "dsp_1", "rep_q"))
	pending, err = db.Pending(ctx)
	require.NoError(t, err)
	assert.Equal(t, []nodeproto.Report{ack}, pending)
}
