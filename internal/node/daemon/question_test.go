package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// askRunner records what the daemon tells the worker of its questions.
type askRunner struct {
	mu      sync.Mutex
	asked   map[string]string // report id → question id
	refused map[string]string // report id → reason
}

func (r *askRunner) Start(context.Context, statedb.Dispatch, Reporter) error { return nil }
func (r *askRunner) Adopt(context.Context, statedb.Dispatch, Reporter) error { return nil }
func (r *askRunner) Stop(string)                                             {}
func (r *askRunner) Release(string)                                          {}
func (r *askRunner) Answer(string, nodeproto.Question)                       {}
func (r *askRunner) Withdrawn(string, string) bool                           { return false }
func (r *askRunner) Steer(string, nodeproto.SteerMessage)                    {}
func (r *askRunner) ItemsAcked(nodeproto.ItemsAck)                           {}

func (r *askRunner) Asked(_, reportID, questionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.asked[reportID] = questionID
}

func (r *askRunner) Refused(_, reportID, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.refused[reportID] = reason
}

func (r *askRunner) state() (asked, refused map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	asked, refused = map[string]string{}, map[string]string{}
	for k, v := range r.asked {
		asked[k] = v
	}

	for k, v := range r.refused {
		refused[k] = v
	}

	return asked, refused
}

// Scenario: issue #1518. A worker's question is sent, the connection is lost
// and the control plane cannot apply it for now: neither is an answer to the
// ask, and the question goes again after the reconnect, the same report. The
// control plane then refuses it for good, and that refusal, with its reason,
// is passed to the ask that waits for it, once; the report is settled and not
// sent again. A question it keeps is passed its id, never a refusal (Coder
// retries only a connection error or a 5xx, cli/ssh.go:76-120 at 6993824;
// Omnara settles a permanent rejection and fails the waiting call,
// client_socket.go:1322-1366 at 2ef7f95).
func TestOnlyARefusalForGoodFailsTheAsk(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	runner := &askRunner{asked: map[string]string{}, refused: map[string]string{}}
	d := New(Config{}, db, runner, slog.New(slog.DiscardHandler))
	offer := nodeproto.Offer{DispatchID: "dsp_1", QuestionParts: true}
	accept := nodeproto.Report{ReportID: "rep_accept", Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID}
	added, err := db.AddOffer(ctx, offer, accept)
	require.NoError(t, err)
	require.True(t, added)
	require.NoError(t, db.Done(ctx, accept.ReportID))

	out, err := d.openOut(ctx)
	require.NoError(t, err)
	worker := d.worker(offer.DispatchID)
	require.NoError(t, worker.Started(ctx, "shim:42", "ses_1", nil))
	sent := func() []string {
		var ids []string
		for len(out) > 0 {
			var r nodeproto.Report
			require.NoError(t, json.Unmarshal((<-out).Payload, &r))
			ids = append(ids, r.ReportID)
		}

		return ids
	}
	started := sent()
	require.Len(t, started, 1)
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: started[0], Status: nodeproto.AckCommitted}))

	long, err := worker.Ask(ctx, 1, nodeproto.Ask{Text: "too long", To: "owner"})
	require.NoError(t, err)
	assert.Equal(t, []string{long}, sent())

	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{long}, sent(), "a lost connection sends the question again")

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: long, Status: nodeproto.AckTransient, Error: "database is locked",
	}))
	asked, refused := runner.state()
	assert.Empty(t, refused, "a failure that may pass is not an answer to the ask")
	assert.Empty(t, asked)

	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{long}, sent(), "the question is still to send")

	reason := "invalid request: a question needs a text of at most 4000 characters"
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: long, Status: nodeproto.AckRejected, Error: reason}))
	asked, refused = runner.state()
	assert.Equal(t, map[string]string{long: reason}, refused, "the ask learns the refusal and its reason")
	assert.Empty(t, asked)

	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: long, Status: nodeproto.AckRejected, Error: reason}))
	d.closeOut()
	out, err = d.openOut(ctx)
	require.NoError(t, err)
	assert.Empty(t, sent(), "a refused question is settled, not sent again")

	short, err := worker.Ask(ctx, 2, nodeproto.Ask{Text: "short", To: "owner"})
	require.NoError(t, err)
	assert.Equal(t, []string{short}, sent())
	require.NoError(t, d.acked(ctx, nodeproto.ReportAck{
		ReportID: short, Status: nodeproto.AckCommitted, Response: json.RawMessage(`{"question_id":"q_1"}`),
	}))
	asked, refused = runner.state()
	assert.Equal(t, map[string]string{short: "q_1"}, asked)
	assert.Equal(t, map[string]string{long: reason}, refused, "a kept question is not refused")
}
