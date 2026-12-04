package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func observePair(g *LoopGuard, callID, tool, rawInput, result string, failed bool) (LoopDecision, LoopDecision) {
	d1 := g.ObserveItem(nodeproto.Item{
		Kind:   nodeproto.ItemToolCall,
		CallID: callID,
		Tool:   tool,
		Input:  json.RawMessage(rawInput),
	})
	d2 := g.ObserveItem(nodeproto.Item{
		Kind:   nodeproto.ItemToolResult,
		CallID: callID,
		Text:   result,
		Failed: failed,
	})
	return d1, d2
}

func TestLoopGuardNormalVariedCallsNeverTrigger(t *testing.T) {
	t.Parallel()

	g := NewLoopGuard(LoopGuardConfig{})

	cases := []struct {
		tool   string
		input  string
		result string
	}{
		{"read_file", `{"path":"a.go"}`, "package a"},
		{"read_file", `{"path":"b.go"}`, "package b"},
		{"search_files", `{"query":"Supervisor"}`, "supervisor.go:134"},
		{"edit", `{"path":"a.go","old":"x","new":"y"}`, "ok"},
		// Re-reading a.go after an edit yields a different result: never a loop.
		{"read_file", `{"path":"a.go"}`, "package a // edited"},
		{"bash", `{"cmd":"go test ./..."}`, "PASS"},
	}

	for i, tc := range cases {
		d1, d2 := observePair(g, fmt.Sprintf("c%d", i), tc.tool, tc.input, tc.result, false)
		assert.Equal(t, LoopActionAllow, d1.Action, "call %d", i)
		assert.Equal(t, LoopActionAllow, d2.Action, "result %d", i)
	}
}

func TestLoopGuardIdenticalStreakWarnsAndHalts(t *testing.T) {
	t.Parallel()

	g := NewLoopGuard(LoopGuardConfig{})

	// Key order in JSON args and JSON result differs on call 2..5; canonicalization still matches.
	inputs := []string{
		`{"path":"main.go","offset":1}`,
		`{"offset": 1, "path": "main.go"}`,
		`{"path":"main.go","offset":1}`,
		`{"offset":1,"path":"main.go"}`,
		`{"path":"main.go","offset":1}`,
	}
	results := []string{
		`{"lines":10,"ok":true}`,
		`{"ok": true, "lines": 10}`,
		`{"lines":10,"ok":true}`,
		`{"ok":true,"lines":10}`,
		`{"lines":10,"ok":true}`,
	}

	for i := range 5 {
		d1, d2 := observePair(g, fmt.Sprintf("c%d", i+1), "read_file", inputs[i], results[i], false)
		assert.Equal(t, LoopActionAllow, d1.Action, "call %d should not double-warn", i+1)

		switch i + 1 {
		case 3:
			assert.Equal(t, LoopActionWarn, d2.Action)
			assert.Equal(t, LoopCodeIdenticalCallStreak, d2.Code)
			assert.Equal(t, 3, d2.Count)
			notice := d2.Notice()
			assert.Equal(t, nodeproto.ItemNotice, notice.Kind)
			assert.Contains(t, notice.Text, "read_file")
		case 5:
			assert.Equal(t, LoopActionHalt, d2.Action)
			assert.Equal(t, LoopCodeIdenticalCallHalt, d2.Code)
			assert.Equal(t, 5, d2.Count)
			notice := d2.Notice()
			assert.Equal(t, nodeproto.ItemNotice, notice.Kind)
			assert.Contains(t, notice.Text, "Stopped worker")
		default:
			assert.Equal(t, LoopActionAllow, d2.Action, "step %d", i+1)
		}
	}

	// Once halted, further items are ignored until Reset.
	_, after := observePair(g, "c6", "read_file", inputs[0], results[0], false)
	assert.Equal(t, LoopActionAllow, after.Action)
}

func TestLoopGuardPingPongAndMultiStepCycles(t *testing.T) {
	t.Parallel()

	t.Run("period-2 ping-pong loop", func(t *testing.T) {
		t.Parallel()

		g := NewLoopGuard(LoopGuardConfig{})
		var warned, halted LoopDecision

		for lap := 1; lap <= 5; lap++ {
			_, dA := observePair(g, fmt.Sprintf("a%d", lap), "read_file", `{"path":"a.go"}`, "same A", false)
			_, dB := observePair(g, fmt.Sprintf("b%d", lap), "search_files", `{"q":"foo"}`, "same B", false)

			if dA.Action == LoopActionWarn || dB.Action == LoopActionWarn {
				if dB.Action == LoopActionWarn {
					warned = dB
				} else {
					warned = dA
				}
			}
			if dA.Action == LoopActionHalt || dB.Action == LoopActionHalt {
				if dB.Action == LoopActionHalt {
					halted = dB
				} else {
					halted = dA
				}
			}
		}

		assert.Equal(t, LoopActionWarn, warned.Action)
		assert.Equal(t, LoopCodeIdenticalCycle, warned.Code)
		assert.Equal(t, 2, warned.Period)
		assert.Equal(t, 3, warned.Count)

		assert.Equal(t, LoopActionHalt, halted.Action)
		assert.Equal(t, LoopCodeIdenticalCycleHalt, halted.Code)
		assert.Equal(t, 2, halted.Period)
		assert.Equal(t, 5, halted.Count)
	})

	t.Run("period-3 batch cycle", func(t *testing.T) {
		t.Parallel()

		g := NewLoopGuard(LoopGuardConfig{})
		var halted LoopDecision

		for lap := 1; lap <= 5; lap++ {
			observePair(g, fmt.Sprintf("a%d", lap), "read_file", `{"p":"1"}`, "r1", false)
			observePair(g, fmt.Sprintf("b%d", lap), "read_file", `{"p":"2"}`, "r2", false)
			_, dC := observePair(g, fmt.Sprintf("c%d", lap), "read_file", `{"p":"3"}`, "r3", false)
			if dC.Action == LoopActionHalt {
				halted = dC
			}
		}

		assert.Equal(t, LoopActionHalt, halted.Action)
		assert.Equal(t, LoopCodeIdenticalCycleHalt, halted.Code)
		assert.Equal(t, 3, halted.Period)
		assert.Equal(t, 5, halted.Count)
	})
}

func TestLoopGuardExactFailureAndProgressReset(t *testing.T) {
	t.Parallel()

	g := NewLoopGuard(LoopGuardConfig{})

	// Failing twice with identical args warns at 2 (even if stderr differs slightly each time).
	_, d1 := observePair(g, "f1", "bash", `{"cmd":"go test ./..."}`, "FAIL at t=1", true)
	assert.Equal(t, LoopActionAllow, d1.Action)

	_, d2 := observePair(g, "f2", "bash", `{"cmd":"go test ./..."}`, "FAIL at t=2", true)
	assert.Equal(t, LoopActionWarn, d2.Action)
	assert.Equal(t, LoopCodeExactFailureWarn, d2.Code)
	assert.Equal(t, 2, d2.Count)

	// A successful mutating tool (edit) marks progress: retrying the test is a fresh experiment.
	_, editRes := observePair(g, "e1", "Edit", `{"path":"x.go"}`, "edited", false)
	assert.Equal(t, LoopActionAllow, editRes.Action)

	// Retrying once after edit starts from failure count 1 (no warning or halt).
	_, retry1 := observePair(g, "f3", "bash", `{"cmd":"go test ./..."}`, "FAIL at t=3", true)
	assert.Equal(t, LoopActionAllow, retry1.Action)

	// Failing 4 more times without intervening progress reaches halt at 5.
	var halted LoopDecision
	for i := 4; i <= 7; i++ {
		_, d := observePair(g, fmt.Sprintf("f%d", i), "bash", `{"cmd":"go test ./..."}`, fmt.Sprintf("FAIL at t=%d", i), true)
		if d.Action == LoopActionHalt {
			halted = d
		}
	}
	assert.Equal(t, LoopActionHalt, halted.Action)
	assert.Equal(t, LoopCodeExactFailureHalt, halted.Code)
	assert.Equal(t, 5, halted.Count)
}

func TestLoopGuardPollerExemption(t *testing.T) {
	t.Parallel()

	g := NewLoopGuard(LoopGuardConfig{})

	// Poller tools are exempt from identical-call streaks and all-poller cycles.
	for i := range 8 {
		d1, d2 := observePair(g, fmt.Sprintf("p%d", i), "process_manage", `{"action":"poll"}`, "running", false)
		assert.Equal(t, LoopActionAllow, d1.Action)
		assert.Equal(t, LoopActionAllow, d2.Action)
	}
	for i := range 6 {
		_, d1 := observePair(g, fmt.Sprintf("g%d", i), "build_get_result", `{"id":"1"}`, "pending", false)
		_, d2 := observePair(g, fmt.Sprintf("q%d", i), "job_poll", `{"id":"1"}`, "pending", false)
		assert.Equal(t, LoopActionAllow, d1.Action)
		assert.Equal(t, LoopActionAllow, d2.Action)
	}
}

func TestLoopGuardArgsOnlyFallback(t *testing.T) {
	t.Parallel()

	g := NewLoopGuard(LoopGuardConfig{})

	// Calls without results: warns at 3 and halts at 20 (OpenClaw tool-repeat-guard.ts).
	for i := 1; i <= DefaultArgsRepeatHaltAfter; i++ {
		d := g.ObserveItem(nodeproto.Item{
			Kind:   nodeproto.ItemToolCall,
			CallID: fmt.Sprintf("c%d", i),
			Tool:   "web_search",
			Input:  json.RawMessage(`{"q":"stuck"}`),
		})
		switch i {
		case DefaultArgsRepeatWarnAfter:
			assert.Equal(t, LoopActionWarn, d.Action)
			assert.Equal(t, LoopCodeArgsRepeatWarn, d.Code)
		case DefaultArgsRepeatHaltAfter:
			assert.Equal(t, LoopActionHalt, d.Action)
			assert.Equal(t, LoopCodeArgsRepeatHalt, d.Code)
		default:
			assert.Equal(t, LoopActionAllow, d.Action, "call %d", i)
		}
	}
}

func TestLoopGuardResetOnNewTurnAndSteeredMessage(t *testing.T) {
	t.Parallel()

	// 1. Direct Reset clears streak before halt threshold.
	g := NewLoopGuard(LoopGuardConfig{})
	for i := 1; i <= 4; i++ {
		observePair(g, fmt.Sprintf("c%d", i), "read_file", `{"path":"a.go"}`, "same", false)
	}
	g.Reset()
	_, afterReset := observePair(g, "c5", "read_file", `{"path":"a.go"}`, "same", false)
	assert.Equal(t, LoopActionAllow, afterReset.Action)

	// 2. Accepted Supervisor.Steer resets the worker's LoopGuard.
	turn := &steerTestTurn{accept: true}
	rep := &steerTestReporter{ch: make(chan nodeproto.MessageAck, 4)}
	w := &Worker{id: "dsp_1", r: rep, turn: turn, loopGuard: NewLoopGuard(LoopGuardConfig{})}
	sup := newTestSupervisor(t, &Supervisor{jobs: map[string]*Worker{"dsp_1": w}})

	// Build up a streak of 4 identical calls (one away from halt).
	for i := 1; i <= 4; i++ {
		w.loopMu.Lock()
		observePair(w.loopGuard, fmt.Sprintf("s%d", i), "read_file", `{"path":"a.go"}`, "same", false)
		w.loopMu.Unlock()
	}

	sup.Steer("dsp_1", nodeproto.SteerMessage{ID: "m1", Seq: 1, DispatchID: "dsp_1", Body: "try another file"})
	select {
	case ack := <-rep.ch:
		require.Equal(t, "m1", ack.MessageID)
		require.False(t, ack.Fallback)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for steer ack")
	}

	// Next identical call is treated as count 1, not 5.
	w.loopMu.Lock()
	_, d := observePair(w.loopGuard, "s5", "read_file", `{"path":"a.go"}`, "same", false)
	w.loopMu.Unlock()
	assert.Equal(t, LoopActionAllow, d.Action)
}

type jsonItemDecoder struct{}

func (jsonItemDecoder) Line(raw []byte) []nodeproto.Item {
	var item nodeproto.Item
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil
	}
	return []nodeproto.Item{item}
}

func (jsonItemDecoder) OpenSince() int          { return -1 }
func (jsonItemDecoder) Flush() []nodeproto.Item { return nil }

type loopReporter struct {
	steerTestReporter
	finished []nodeproto.Finished
}

func (r *loopReporter) Finished(_ context.Context, f nodeproto.Finished) error {
	r.mu.Lock()
	r.finished = append(r.finished, f)
	r.mu.Unlock()
	return nil
}

func TestSupervisorHaltsLoopingWorkerAndReportsWorkerError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	journalPath := filepath.Join(dir, shim.JournalFile)

	var lines []byte
	for i := 1; i <= 5; i++ {
		callLine, err := json.Marshal(nodeproto.Item{
			Kind:   nodeproto.ItemToolCall,
			CallID: fmt.Sprintf("c%d", i),
			Tool:   "read_file",
			Input:  json.RawMessage(`{"path":"stuck.go"}`),
		})
		require.NoError(t, err)
		resLine, err := json.Marshal(nodeproto.Item{
			Kind:   nodeproto.ItemToolResult,
			CallID: fmt.Sprintf("c%d", i),
			Text:   "unchanged content",
		})
		require.NoError(t, err)
		lines = append(lines, callLine...)
		lines = append(lines, '\n')
		lines = append(lines, resLine...)
		lines = append(lines, '\n')
	}
	require.NoError(t, os.WriteFile(journalPath, lines, 0o600))

	var (
		noticeMu sync.Mutex
		notices  []nodeproto.Item
	)
	sup := newTestSupervisor(t, &Supervisor{
		Home:   t.TempDir(),
		Logger: slog.New(slog.DiscardHandler),
		Decoders: map[string]func() transcript.Decoder{
			"test": func() transcript.Decoder { return jsonItemDecoder{} },
		},
		OnLoopNotice: func(dispatchID string, item nodeproto.Item) {
			assert.Equal(t, "dsp_loop", dispatchID)
			noticeMu.Lock()
			notices = append(notices, item)
			noticeMu.Unlock()
		},
	})

	rep := &loopReporter{}
	w := &Worker{
		id:        "dsp_loop",
		dir:       dir,
		socketDir: dir,
		r:         rep,
		turn:      &steerTestTurn{},
		logger:    sup.Logger,
		started:   true,
	}
	sup.initLoopGuard(w, "test")

	n, err := readFrom(t.Context(), w, 0, false)
	require.NoError(t, err)
	assert.Equal(t, int64(len(lines)), n)

	noticeMu.Lock()
	require.Len(t, notices, 2, "expected warn notice at 3 and halt notice at 5")
	assert.Equal(t, nodeproto.ItemNotice, notices[0].Kind)
	assert.Contains(t, notices[0].Text, "Tool loop warning")
	assert.Equal(t, nodeproto.ItemNotice, notices[1].Kind)
	assert.Contains(t, notices[1].Text, "Stopped worker")
	noticeMu.Unlock()

	w.mu.Lock()
	haltedReason := w.loopHalted
	w.mu.Unlock()
	require.Contains(t, haltedReason, "read_file")

	// When the shim exits after being stopped by the guard, ended reports worker_error with the loop reason.
	sup.ended(t.Context(), w, shim.Exit{Code: 1})

	rep.mu.Lock()
	require.Len(t, rep.finished, 1)
	assert.Equal(t, "worker_error", rep.finished[0].Class)
	assert.Equal(t, haltedReason, rep.finished[0].Summary)
	rep.mu.Unlock()
}
