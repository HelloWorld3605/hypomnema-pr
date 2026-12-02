package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Review round 1 of PR #1709 for the joint design of issues #1546 and #1548: a hello's release never asks the
// runner for a stop, which would retry the kill of an unconfirmed worker and kill its scope (N4); and the hello's
// confirms_exits never covers an exited report an earlier release queued from an exit it could not confirm (N2).

// callRunner records what the daemon asks of the runner. Its Start waits until the start is canceled, then
// returns nil, as a start whose failure after the shim launched was handed to its reader (C8).
type callRunner struct {
	mu       sync.Mutex
	calls    []string
	starting chan struct{}
}

func (r *callRunner) note(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls = append(r.calls, call)
}

func (r *callRunner) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return slices.Clone(r.calls)
}

func (r *callRunner) Start(ctx context.Context, _ statedb.Dispatch, _ Reporter) error {
	r.note("start")
	close(r.starting)
	<-ctx.Done()

	return nil
}

func (r *callRunner) Adopt(context.Context, statedb.Dispatch, Reporter) error { return nil }
func (r *callRunner) Stop(string)                                             { r.note("stop") }
func (r *callRunner) Release(string)                                          { r.note("release") }
func (r *callRunner) Answer(string, nodeproto.Question)                       {}
func (r *callRunner) Withdrawn(string, string) bool                           { return false }
func (r *callRunner) ItemsAcked(nodeproto.ItemsAck)                           {}
func (r *callRunner) Asked(string, string, string)                            {}
func (r *callRunner) Refused(string, string, string)                          {}

func openState(t *testing.T) *statedb.DB {
	t.Helper()

	db, err := statedb.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	return db
}

// Scenario: the control plane answers a claim with release (a claim one epoch behind, with a control plane of an
// earlier release) while the worker's start still runs. The start is canceled and the worker released; the runner is
// never asked to stop it, before or after the start returns.
func TestAHelloReleaseNeverAsksTheRunnerToStop(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	runner := &callRunner{starting: make(chan struct{})}
	d := New(Config{}, openState(t), runner, slog.New(slog.DiscardHandler))
	d.base = ctx
	h := statedb.Dispatch{ID: "dsp_1", State: statedb.StateAccepted, Epoch: 1}

	d.start(h)
	select {
	case <-runner.starting:
	case <-time.After(10 * time.Second):
		t.Fatal("the start did not begin")
	}

	require.NoError(t, d.dispose(ctx, []statedb.Dispatch{h},
		[]nodeproto.Disposition{{DispatchID: h.ID, Kind: nodeproto.DispositionRelease}}))
	d.starting.Wait()

	assert.Contains(t, runner.seen(), "release")
	assert.NotContains(t, runner.seen(), "stop", "a release is no stop: it must not retry a kill")
}

// Scenario: an earlier release queued an exited report from an exit it made up when its shim died, while a
// process of the worker may live. After the update, the hello does not say the node confirms its exits while that
// report waits in the outbox; once it is settled, it says so again. An exited report this release queues carries
// its confirmation itself.
func TestALegacyQueuedExitDoesNotGainTheConfirmation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openState(t)

	var mu sync.Mutex
	var said []json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]json.RawMessage
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&raw))
		mu.Lock()
		said = append(said, raw["confirms_exits"])
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(nodeproto.HelloResponse{NodeID: "nod_1"})
	}))
	defer srv.Close()

	d := New(Config{URL: srv.URL, Token: "t"}, db, &callRunner{}, slog.New(slog.DiscardHandler))
	hello := func() json.RawMessage {
		t.Helper()
		_, err := d.hello(ctx, []nodeproto.Claim{}, []string{"dsp_old"})
		require.NoError(t, err)
		mu.Lock()
		defer mu.Unlock()

		return said[len(said)-1]
	}

	legacy := nodeproto.Report{ReportID: "rep_old", Kind: nodeproto.ReportExited, DispatchID: "dsp_old", Epoch: 1}
	require.NoError(t, db.Enqueue(ctx, legacy))

	assert.Nil(t, hello(), "an exited report of an earlier release waits")

	offer := nodeproto.Offer{DispatchID: "dsp_new"}
	accept := nodeproto.Report{ReportID: "rep_accept", Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID}
	_, err := db.AddOffer(ctx, offer, accept)
	require.NoError(t, err)
	require.NoError(t, db.Done(ctx, accept.ReportID))
	require.NoError(t, d.worker(offer.DispatchID).Exited(ctx))

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 2)
	assert.JSONEq(t, `{"confirmed":true}`, string(pending[1].Payload), "this release's exit says it is confirmed")
	assert.Nil(t, hello(), "the earlier release's report still waits")

	require.NoError(t, db.Done(ctx, legacy.ReportID))
	assert.JSONEq(t, "true", string(hello()))
}
