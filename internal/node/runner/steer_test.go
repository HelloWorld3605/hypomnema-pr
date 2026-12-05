package runner

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

type steerTestTurn struct {
	mu       sync.Mutex
	received []string
	accept   bool
	reason   string
}

func (t *steerTestTurn) Line(context.Context, *Worker, []byte)     {}
func (t *steerTestTurn) Interrupt() []byte                         { return nil }
func (t *steerTestTurn) Result() Result                            { return Result{} }
func (t *steerTestTurn) Outcome(nodeproto.Exit) nodeproto.Finished { return nodeproto.Finished{} }
func (t *steerTestTurn) State() []byte                             { return nil }
func (t *steerTestTurn) Steer(_ context.Context, _ *Worker, m nodeproto.SteerMessage) (bool, string) {
	t.mu.Lock()
	t.received = append(t.received, m.ID+":"+m.Body)
	accept, reason := t.accept, t.reason
	t.mu.Unlock()
	return accept, reason
}

type steerTestReporter struct {
	mu   sync.Mutex
	acks []nodeproto.MessageAck
	ch   chan nodeproto.MessageAck
}

func (r *steerTestReporter) ID() string { return "dsp_1" }
func (r *steerTestReporter) Started(context.Context, string, string, *nodeproto.Checkpoint) error {
	return nil
}
func (r *steerTestReporter) Ask(context.Context, int, nodeproto.Ask) (string, error) { return "", nil }
func (r *steerTestReporter) QueuedAsks(context.Context) ([]nodeproto.Report, error)  { return nil, nil }
func (r *steerTestReporter) Withdraw(context.Context, string) error                  { return nil }
func (r *steerTestReporter) AnswerReceived(context.Context, string) error            { return nil }
func (r *steerTestReporter) PublishedHead(context.Context, nodeproto.PublishedHead) error {
	return nil
}
func (r *steerTestReporter) TurnUsage(context.Context, nodeproto.TurnUsage) error { return nil }
func (r *steerTestReporter) Finished(context.Context, nodeproto.Finished) error   { return nil }
func (r *steerTestReporter) Exited(context.Context, *nodeproto.Checkpoint) error  { return nil }
func (r *steerTestReporter) Stopped(context.Context, *nodeproto.Checkpoint) error { return nil }
func (r *steerTestReporter) MessageAcked(_ context.Context, ack nodeproto.MessageAck) error {
	r.mu.Lock()
	r.acks = append(r.acks, ack)
	r.mu.Unlock()
	r.ch <- ack
	return nil
}

func TestSupervisorSteerFIFODedupAndFallback(t *testing.T) {
	t.Parallel()

	turn := &steerTestTurn{accept: true}
	rep := &steerTestReporter{ch: make(chan nodeproto.MessageAck, 8)}
	w := &Worker{id: "dsp_1", r: rep, turn: turn}
	sup := newTestSupervisor(t, &Supervisor{jobs: map[string]*Worker{"dsp_1": w}})

	sup.Steer("dsp_1", nodeproto.SteerMessage{ID: "m1", Seq: 1, DispatchID: "dsp_1", Body: "first"})
	sup.Steer("dsp_1", nodeproto.SteerMessage{ID: "m1", Seq: 1, DispatchID: "dsp_1", Body: "first"}) // duplicate
	sup.Steer("dsp_1", nodeproto.SteerMessage{ID: "m2", Seq: 2, DispatchID: "dsp_1", Body: "second"})

	var got []nodeproto.MessageAck
	for range 2 {
		select {
		case a := <-rep.ch:
			got = append(got, a)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for steer acks")
		}
	}

	require.Len(t, got, 2)
	assert.Equal(t, "m1", got[0].MessageID)
	assert.False(t, got[0].Fallback)
	assert.Equal(t, "m2", got[1].MessageID)
	assert.False(t, got[1].Fallback)

	turn.mu.Lock()
	assert.Equal(t, []string{"m1:first", "m2:second"}, turn.received)
	turn.mu.Unlock()

	// Fallback ack when TurnSteerer rejects.
	turn.mu.Lock()
	turn.accept, turn.reason = false, "stdin closed"
	turn.mu.Unlock()

	sup.Steer("dsp_1", nodeproto.SteerMessage{ID: "m3", Seq: 3, DispatchID: "dsp_1", Body: "third"})
	select {
	case a := <-rep.ch:
		assert.Equal(t, "m3", a.MessageID)
		assert.True(t, a.Fallback)
		assert.Equal(t, "stdin closed", a.Reason)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fallback ack")
	}
}
