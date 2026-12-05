package daemon

import (
	"context"
	"encoding/json"
	"fmt"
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

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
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
	// cause is why the start was canceled (issue #1705, D2c).
	cause error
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

	r.mu.Lock()
	r.cause = context.Cause(ctx)
	r.mu.Unlock()

	return nil
}

func (r *callRunner) canceledBy() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.cause
}

func (r *callRunner) Adopt(context.Context, statedb.Dispatch, Reporter) error { return nil }
func (r *callRunner) Stop(string)                                             { r.note("stop") }
func (r *callRunner) Release(string)                                          { r.note("release") }
func (r *callRunner) Answer(string, nodeproto.Question)                       {}
func (r *callRunner) Withdrawn(string, string) bool                           { return false }
func (r *callRunner) Steer(string, nodeproto.SteerMessage)                    {}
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
	assert.ErrorIs(t, runner.canceledBy(), ErrReleased, "the start knows a release canceled it, and kills no scope")
}

// Scenario (issue #1705, D2c and I2): the runner learns why its start was canceled. Only a stop the control plane
// asked lets it roll the launch back in the Dispatch's scope; a release, above, and the daemon's shutdown do not.
func TestAStartKnowsWhatCanceledIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		cancel func(d *Daemon, shutdown context.CancelFunc)
		stop   bool
	}{
		{name: "a stop", cancel: func(d *Daemon, _ context.CancelFunc) { d.stop("dsp_1") }, stop: true},
		{name: "the daemon's shutdown", cancel: func(_ *Daemon, shutdown context.CancelFunc) { shutdown() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			base, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			runner := &callRunner{starting: make(chan struct{})}
			d := New(Config{}, openState(t), runner, slog.New(slog.DiscardHandler))
			d.base = base

			d.start(statedb.Dispatch{ID: "dsp_1", State: statedb.StateAccepted, Epoch: 1})
			select {
			case <-runner.starting:
			case <-time.After(10 * time.Second):
				t.Fatal("the start did not begin")
			}

			tc.cancel(d, shutdown)
			d.starting.Wait()

			if tc.stop {
				assert.ErrorIs(t, runner.canceledBy(), ErrStopAsked)
			} else {
				require.Error(t, runner.canceledBy())
				require.NotErrorIs(t, runner.canceledBy(), ErrStopAsked)
				require.NotErrorIs(t, runner.canceledBy(), ErrReleased)
			}
		})
	}
}

// Scenario (issue #1705, the design's P2 note): a Dispatch's temp directory kept because its stop is not proven is
// kept with that reason, not as one in use.
func TestATempWhoseStopIsNotProvenIsKeptWithThatReason(t *testing.T) {
	t.Parallel()

	d := &Daemon{logger: slog.New(slog.DiscardHandler)}
	var r CleanupReport
	err := fmt.Errorf("%w: a process of the shim's session still runs", diskguard.ErrStopUnproven)

	d.outcome(t.Context(), &r, ClassDispatchTemp, "dsp_1", "/run/dsp_1/tmp", 0, err)

	assert.Equal(t, []ReportItem{{
		Class: ClassDispatchTemp, ID: "dsp_1", Reason: KeepStopUnproven + ": a process of the shim's session still runs",
	}}, r.Kept)
	assert.Empty(t, r.Failed)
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
	require.NoError(t, d.worker(offer.DispatchID).Exited(ctx, nil))

	pending, err := db.Pending(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 2)
	assert.JSONEq(t, `{"confirmed":true}`, string(pending[1].Payload), "this release's exit says it is confirmed")
	assert.Nil(t, hello(), "the earlier release's report still waits")

	require.NoError(t, db.Done(ctx, legacy.ReportID))
	assert.JSONEq(t, "true", string(hello()))
}
