package daemon

import (
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Questions queued around a reattach (issue #1553, Q1, Q2, Q4, Q5 and Q6 of the joint design for issues #1546, #1548
// and #1553), on the daemon and its state file, with a fake runner.

// withdrawRunner is an askRunner whose worker withdrew the questions named in withdrawn.
type withdrawRunner struct {
	*askRunner

	mu        sync.Mutex
	withdrawn map[string]bool
}

func newWithdrawRunner() *withdrawRunner {
	return &withdrawRunner{
		askRunner: &askRunner{asked: map[string]string{}, refused: map[string]string{}}, withdrawn: map[string]bool{},
	}
}

func (r *withdrawRunner) Steer(string, nodeproto.SteerMessage) {}

func (r *withdrawRunner) Withdrawn(_, reportID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.withdrawn[reportID]
}

func (r *withdrawRunner) withdraw(reportID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.withdrawn[reportID] = true
}

// drain returns the reports sent on out so far.
func drain(t *testing.T, out chan nodeproto.Message) []nodeproto.Report {
	t.Helper()

	var sent []nodeproto.Report

	for len(out) > 0 {
		var r nodeproto.Report
		require.NoError(t, json.Unmarshal((<-out).Payload, &r))
		sent = append(sent, r)
	}

	return sent
}

// idsAt returns the report ids of reports, and fails unless each is at epoch.
func idsAt(t *testing.T, reports []nodeproto.Report, epoch int) []string {
	t.Helper()

	ids := make([]string, 0, len(reports))

	for _, r := range reports {
		assert.Equal(t, epoch, r.Epoch, "report %s", r.ReportID)
		ids = append(ids, r.ReportID)
	}

	return ids
}

// runningAtOne holds dsp_1 accepted at epoch 1 with its start settled, as a worker that runs; across says what the
// control plane said of asks_across_epochs at the last hello.
func runningAtOne(t *testing.T, db *statedb.DB, runner Runner, across bool) *Daemon {
	t.Helper()

	ctx := t.Context()
	accept := nodeproto.Report{ReportID: "rep_accept", Kind: nodeproto.ReportAccept, DispatchID: "dsp_1"}
	added, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: "dsp_1"}, accept)
	require.NoError(t, err)
	require.True(t, added)
	_, err = db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 1}, false)
	require.NoError(t, err)
	require.NoError(t, db.Done(ctx, accept.ReportID))
	require.NoError(t, db.Start(ctx, "shim:42", nodeproto.Report{
		ReportID: "rep_started", Kind: nodeproto.ReportStarted, DispatchID: "dsp_1", Epoch: 1,
	}))
	require.NoError(t, db.Done(ctx, "rep_started"))

	return daemonFor(db, runner, across)
}

// daemonFor is a new daemon process on db, after a hello that said across.
func daemonFor(db *statedb.DB, runner Runner, across bool) *Daemon {
	d := New(Config{}, db, runner, slog.New(slog.DiscardHandler))
	d.asksAcrossEpochs = across

	return d
}

func reattachAt(epoch int) nodeproto.Report {
	return nodeproto.Report{
		ReportID: "rep_reattach", Kind: nodeproto.ReportReattach, DispatchID: "dsp_1", Epoch: epoch,
		Payload: json.RawMessage(`{"process_ref":"shim:42"}`),
	}
}

func questionAt(seq, epoch int) nodeproto.Report {
	return nodeproto.Report{
		ReportID: QuestionReportID("dsp_1", seq), Kind: nodeproto.ReportQuestion, DispatchID: "dsp_1", Epoch: epoch,
		Payload: json.RawMessage(`{"text":"which?","to":"owner"}`),
	}
}

// Scenario (issue #1553, Q1 and Q2): a reattach waits for its answer. A question queued before it, one the worker
// asks after it and an answer-ack all wait behind it in the outbox; the reattach's answer moves them to epoch 2 with
// their report ids, and they go then, in queue order. A reconnect sends them again at epoch 2, and nothing goes at
// epoch 1.
func TestAQuestionWaitsBehindItsReattachAndGoesAtTheNewEpoch(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	d := runningAtOne(t, db, newWithdrawRunner(), true)
	require.NoError(t, db.Enqueue(ctx, questionAt(1, 1)))
	require.NoError(t, db.Enqueue(ctx, reattachAt(1)))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"rep_reattach"}, idsAt(t, drain(t, out), 1), "only the reattach goes")

	worker := d.worker("dsp_1")
	asked, err := worker.Ask(ctx, 2, nodeproto.Ask{Text: "and this?", To: "owner"})
	require.NoError(t, err)
	require.NoError(t, worker.AnswerReceived(ctx, "q_0"))
	assert.Empty(t, drain(t, out), "a question and an answer-ack wait behind the reattach")

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: "rep_reattach", Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"epoch":2}`),
	}))

	sent := drain(t, out)
	require.Len(t, sent, 3)
	assert.Equal(t, []string{QuestionReportID("dsp_1", 1), asked}, idsAt(t, sent[:2], 2),
		"the questions go at epoch 2, with their ids, in queue order")
	assert.Equal(t, nodeproto.ReportAnswerAck, sent[2].Kind)
	assert.Equal(t, 2, sent[2].Epoch)

	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, idsAt(t, sent, 2), idsAt(t, drain(t, out), 2), "a reconnect sends them at epoch 2")
}

// Scenario (issue #1553, Q6): a control plane that did not say asks_across_epochs gets the node's earlier replay. A
// question goes at the epoch it was queued at, beside the reattach, and the reattach's answer moves nothing.
func TestAControlPlaneThatDoesNotAskAcrossEpochsGetsTheEarlierReplay(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	d := runningAtOne(t, db, newWithdrawRunner(), false)
	require.NoError(t, db.Enqueue(ctx, questionAt(1, 1)))
	require.NoError(t, db.Enqueue(ctx, reattachAt(1)))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{QuestionReportID("dsp_1", 1), "rep_reattach"}, idsAt(t, drain(t, out), 1))

	asked, err := d.worker("dsp_1").Ask(ctx, 2, nodeproto.Ask{Text: "and this?", To: "owner"})
	require.NoError(t, err)
	assert.Equal(t, []string{asked}, idsAt(t, drain(t, out), 1), "sent at once")

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: "rep_reattach", Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"epoch":2}`),
	}))
	assert.Empty(t, drain(t, out), "nothing moves")

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{QuestionReportID("dsp_1", 1), asked}, idsAt(t, pending, 1))
}

// Scenario (issue #1553, Q1 and Q2, each crash point): the daemon stops before the reattach's answer is applied, or
// after it was applied and before the reattach left the outbox. The next daemon holds the questions behind the
// reattach in the first case; in the second, the answer moved them in its transaction, the reattach left behind is
// stale, and they go at epoch 2. Either way none goes at epoch 1.
func TestQuestionsAroundAReattachSurviveARestart(t *testing.T) {
	t.Parallel()

	t.Run("before the answer was applied", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db := openState(t)
		runningAtOne(t, db, newWithdrawRunner(), true)
		require.NoError(t, db.Enqueue(ctx, reattachAt(1)))
		require.NoError(t, db.Enqueue(ctx, questionAt(1, 1)))

		out, err := daemonFor(db, newWithdrawRunner(), true).openOut(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{"rep_reattach"}, idsAt(t, drain(t, out), 1))
	})

	t.Run("after the answer was applied", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		db := openState(t)
		runningAtOne(t, db, newWithdrawRunner(), true)
		require.NoError(t, db.Enqueue(ctx, questionAt(1, 1)))
		require.NoError(t, db.Enqueue(ctx, reattachAt(1)))
		require.NoError(t, db.Enqueue(ctx, questionAt(2, 1)))

		// The answer's transaction committed; the daemon stopped before it removed the reattach.
		_, err := db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, true)
		require.NoError(t, err)

		out, err := daemonFor(db, newWithdrawRunner(), true).openOut(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{QuestionReportID("dsp_1", 1), QuestionReportID("dsp_1", 2)},
			idsAt(t, drain(t, out), 2))

		pending, err := db.Pending(ctx)
		require.NoError(t, err)
		assert.Len(t, pending, 2, "the stale reattach is gone")
	})
}

// Scenario (issue #1553, Q4): the worker withdrew its ask. A question waiting in the outbox is never sent and is
// taken out, at a reconnect's replay; one the relay queued just as the ask was withdrawn is checked again just before
// it is sent, and is not sent either. A question not withdrawn goes.
func TestAWithdrawnQuestionIsNotSent(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	runner := newWithdrawRunner()
	d := runningAtOne(t, db, runner, true)

	queued := questionAt(1, 1)
	require.NoError(t, db.Enqueue(ctx, queued))
	runner.withdraw(queued.ReportID)

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	assert.Empty(t, drain(t, out), "the replay skips it")

	_, err = db.Report(ctx, queued.ReportID)
	require.ErrorIs(t, err, statedb.ErrNotFound, "and takes it out of the outbox")

	runner.withdraw(QuestionReportID("dsp_1", 2))
	withdrawn, err := d.worker("dsp_1").Ask(ctx, 2, nodeproto.Ask{Text: "withdrawn meanwhile", To: "owner"})
	require.NoError(t, err)
	assert.Empty(t, drain(t, out), "checked just before the send")

	_, err = db.Report(ctx, withdrawn)
	require.ErrorIs(t, err, statedb.ErrNotFound)

	kept, err := d.worker("dsp_1").Ask(ctx, 3, nodeproto.Ask{Text: "still asked", To: "owner"})
	require.NoError(t, err)
	assert.Equal(t, []string{kept}, idsAt(t, drain(t, out), 1))
}

// Scenario (issue #1553, Q5): the relay asks a bridge question again after a restart that came before its mark. The
// report id is derived from the bridge question, so it is the same report, queued once.
func TestABridgeQuestionAskedTwiceIsOneReport(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	d := runningAtOne(t, db, newWithdrawRunner(), true)
	worker := d.worker("dsp_1")

	first, err := worker.Ask(ctx, 7, nodeproto.Ask{Text: "which?", To: "owner"})
	require.NoError(t, err)

	again, err := daemonFor(db, newWithdrawRunner(), true).worker("dsp_1").Ask(ctx, 7,
		nodeproto.Ask{Text: "which?", To: "owner"})
	require.NoError(t, err)
	assert.Equal(t, first, again)
	assert.Equal(t, "rep_dsp_1_q7", first)

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{first}, idsAt(t, pending, 1), "queued once")

	seq, ok := QuestionSeq("dsp_1", first)
	assert.True(t, ok)
	assert.Equal(t, 7, seq)

	for _, other := range []string{"rep_dsp_2_q7", "rep_dsp_1_q07", "rep_dsp_1_q", "rep_dsp_1_q-1", "rep_abc"} {
		_, ok := QuestionSeq("dsp_1", other)
		assert.False(t, ok, other)
	}
}

// Scenario (review round 1 of PR #1722, finding 1): the relay queues a question, and the worker an answer-ack, while
// the Dispatch's reattach waits; the reattach's answer moves both rows to epoch 2 before their own sends read whether
// a reattach is pending. The copies they hold, at epoch 1, are not sent: only the moved rows go, at epoch 2, once
// each. The control plane's answer to the question then reaches the worker, and nothing is left queued or refused.
func TestACopyQueuedBeforeAReattachsAnswerIsNotSentAtTheOldEpoch(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	runner := newWithdrawRunner()
	d := runningAtOne(t, db, runner, true)
	require.NoError(t, db.Enqueue(ctx, reattachAt(1)))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"rep_reattach"}, idsAt(t, drain(t, out), 1))

	question, err := db.EnqueueHeld(ctx, questionAt(5, 9))
	require.NoError(t, err)
	ack, err := db.EnqueueHeld(ctx, nodeproto.Report{
		ReportID: "rep_ack", Kind: nodeproto.ReportAnswerAck, DispatchID: "dsp_1",
		Payload: json.RawMessage(`{"question_id":"qst_0"}`),
	})
	require.NoError(t, err)
	require.Equal(t, 1, question.Epoch)
	require.Equal(t, 1, ack.Epoch)

	// The reattach's answer commits first; the sends of the relay and of the answer-ack come after it, then applied's.
	moved, err := db.Accept(ctx, "dsp_1", nodeproto.Accepted{Epoch: 2}, true)
	require.NoError(t, err)
	require.Len(t, moved, 2)

	d.sendDurable(ctx, question)
	d.sendDurable(ctx, ack)
	for _, r := range moved {
		d.sendDurable(ctx, r)
	}

	assert.Equal(t, []string{question.ReportID, "rep_ack"}, idsAt(t, drain(t, out), 2),
		"only the moved rows go, at epoch 2, once each")

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: question.ReportID, Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"question_id":"qst_1"}`),
	}))
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: "rep_ack", Status: nodeproto.AckCommitted}))

	asked, refused := runner.state()
	assert.Equal(t, map[string]string{question.ReportID: "qst_1"}, asked, "the worker learns its question's id")
	assert.Empty(t, refused)

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	assert.Len(t, pending, 1, "only the answered reattach is left, for its own acknowledgement")
}

// Scenario (issue #2118): a turn's usage goes as the turn ends, in the outbox under the id its Dispatch and turn
// make, so the same turn reported again, as after a restart, is the same report and the control plane records it
// once.
func TestATurnsUsageIsOneReportPerTurn(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)
	d := runningAtOne(t, db, newWithdrawRunner(), true)

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	drain(t, out)

	worker := d.worker("dsp_1")
	turn := nodeproto.TurnUsage{Turn: 1, Usage: nodeproto.Usage{Input: 10, Output: 2}}
	require.NoError(t, worker.TurnUsage(ctx, turn))
	require.NoError(t, worker.TurnUsage(ctx, turn))
	require.NoError(t, worker.TurnUsage(ctx, nodeproto.TurnUsage{Turn: 2, Usage: nodeproto.Usage{Output: 1}}))

	sent := drain(t, out)
	require.NotEmpty(t, sent)

	ids := map[string]bool{}
	for _, r := range sent {
		assert.Equal(t, nodeproto.ReportTurnUsage, r.Kind)
		ids[r.ReportID] = true
	}

	assert.Equal(t, map[string]bool{TurnUsageReportID("dsp_1", 1): true, TurnUsageReportID("dsp_1", 2): true}, ids)
}
