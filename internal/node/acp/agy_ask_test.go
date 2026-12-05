package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/workertools"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

type mcpAskReply struct {
	text    string
	isError bool
}

// prepareBridge runs ACPRuntime.Prepare and its launch.Write outside a synctest bubble (agy's Prepare checks
// `agy --version` via exec) and returns the prepared bridge directory.
func prepareBridge(t *testing.T, runtime string) string {
	t.Helper()

	var (
		rt *ACPRuntime
		d  statedb.Dispatch
	)

	if runtime == "agy" {
		g := newAgyRig(t, "worker")
		rt, d = g.rt, g.dispatch("")
	} else {
		g := newRig(t, "success")
		rt, d = g.rt, g.dispatch(runtime, "")
	}

	launch, err := rt.Prepare(t.Context(), d)
	require.NoError(t, err)

	runDir := t.TempDir()
	_, err = launch.Write(runDir, nil)
	require.NoError(t, err)

	return bridge.Dir(runDir)
}

// mcpPipeClient speaks MCP to workertools.Serve over io.Pipe inside a synctest bubble so the production 165 s
// hold, 180 s agy timeout, and 10 min answer run on a simulated clock with zero shortened timers.
type mcpPipeClient struct {
	t      *testing.T
	inW    *io.PipeWriter
	msgs   chan map[string]any
	done   chan struct{}
	closed bool
}

func startMCPPipe(t *testing.T, bridgeDir string) *mcpPipeClient {
	t.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		_ = workertools.Serve(ctx, inR, outW, bridgeDir)
		_ = outW.Close()
	}()

	msgs := make(chan map[string]any, 64)
	readDone := make(chan struct{})

	go func() {
		defer close(readDone)
		defer close(msgs)

		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64<<10), 1<<20)

		for sc.Scan() {
			var msg map[string]any
			if json.Unmarshal(sc.Bytes(), &msg) == nil {
				msgs <- msg
			}
		}
	}()

	c := &mcpPipeClient{t: t, inW: inW, msgs: msgs, done: make(chan struct{})}

	go func() {
		<-done
		<-readDone
		close(c.done)
	}()

	t.Cleanup(func() {
		cancel()
		c.close()
	})

	c.send(map[string]any{
		"jsonrpc": "2.0", "id": 0, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18"},
	})
	initMsg := <-c.msgs
	require.Contains(t, initMsg, "result")
	c.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	return c
}

func (c *mcpPipeClient) close() {
	if c.closed {
		return
	}

	c.closed = true
	_ = c.inW.Close()
	<-c.done
}

func (c *mcpPipeClient) send(msg map[string]any) {
	c.t.Helper()

	raw, err := json.Marshal(msg)
	require.NoError(c.t, err)

	_, err = c.inW.Write(append(raw, '\n'))
	require.NoError(c.t, err)
}

func (c *mcpPipeClient) waitAskResult(t *testing.T, id float64) (mcpAskReply, bool) {
	t.Helper()

	for msg := range c.msgs {
		if msg["method"] == "notifications/progress" {
			continue
		}

		gotID, ok := msg["id"].(float64)
		if !ok || gotID != id {
			continue
		}

		res, _ := msg["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		content, _ := res["content"].([]any)
		first, _ := content[0].(map[string]any)
		txt, _ := first["text"].(string)

		return mcpAskReply{text: txt, isError: isErr}, true
	}

	return mcpAskReply{}, false
}

// Scenario (issue #2058): on a simulated clock with real production durations, a native agy worker's MCP ask
// holds at most 165 s ahead of agy's 180 s MCP tool timeout (omp host.ts:56-58,209-213; Hermes
// parked/parked_mcp.py:30,530-534):
//   - an answer within 165 s returns directly in the call;
//   - an answer at 10 min sees the call return at 165 s with omp's early wording while keeping the question open
//     (not withdrawn);
//   - agy canceling the call itself keeps the question open (not withdrawn);
//   - a refused question still ends with its reason;
//   - a non-agy runtime (omp) keeps today's blocking ask and withdraws on cancel.
func TestAnAgyWorkerAskHoldSimulatedClock(t *testing.T) {
	t.Parallel()

	t.Run("answer within 165s", func(t *testing.T) {
		t.Parallel()

		dir := prepareBridge(t, "agy")

		synctest.Test(t, func(t *testing.T) {
			c := startMCPPipe(t, dir)
			defer c.close()

			start := time.Now()
			c.send(map[string]any{
				"jsonrpc": "2.0", "id": 7, "method": "tools/call",
				"params": map[string]any{
					"name":      "ask",
					"arguments": map[string]any{"question": "goth or hand-written?"},
					"_meta":     map[string]any{"progressToken": "tok_1"},
				},
			})

			time.Sleep(100 * time.Second)
			synctest.Wait()

			qs, err := bridge.Questions(dir)
			require.NoError(t, err)
			require.Len(t, qs, 1)
			require.NoError(t, bridge.Answer(dir, qs[0].Seq, "use omp"))

			reply, ok := c.waitAskResult(t, 7)
			require.True(t, ok)
			assert.Less(t, time.Since(start), 165*time.Second)
			assert.False(t, reply.isError)
			assert.Equal(t, "The answer: use omp", reply.text)
			assert.False(t, bridge.Withdrawn(dir, qs[0].Seq))
		})
	})

	t.Run("answer at 10 min returns at 165s without withdrawing", func(t *testing.T) {
		t.Parallel()

		dir := prepareBridge(t, "agy")

		synctest.Test(t, func(t *testing.T) {
			c := startMCPPipe(t, dir)
			defer c.close()

			start := time.Now()
			c.send(map[string]any{
				"jsonrpc": "2.0", "id": 7, "method": "tools/call",
				"params": map[string]any{
					"name":      "ask",
					"arguments": map[string]any{"question": "ship now?"},
					"_meta":     map[string]any{"progressToken": "tok_1"},
				},
			})

			replyCh := make(chan mcpAskReply, 1)
			go func() {
				if r, ok := c.waitAskResult(t, 7); ok {
					replyCh <- r
				}
			}()

			// Must return at 165 s, well before agy's 180 s MCP deadline.
			select {
			case reply := <-replyCh:
				elapsed := time.Since(start)
				assert.GreaterOrEqual(t, elapsed, 165*time.Second)
				assert.Less(t, elapsed, 170*time.Second)
				assert.False(t, reply.isError)
				assert.Contains(t, reply.text, "open")
				assert.Contains(t, reply.text, "later message")
			case <-time.After(175 * time.Second):
				t.Fatal("agy ask did not return at the 165 s hold limit")
			}

			qs, err := bridge.Questions(dir)
			require.NoError(t, err)
			require.Len(t, qs, 1)
			assert.False(t, bridge.Withdrawn(dir, qs[0].Seq), "question must stay open after 165 s hold")

			// Owner answers at 10 min; the bridge still records it cleanly.
			time.Sleep(10*time.Minute - time.Since(start))
			require.NoError(t, bridge.Answer(dir, qs[0].Seq, "ship it"))
			ans, ok, err := bridge.Answered(dir, qs[0].Seq)
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, "ship it", ans)
			assert.False(t, bridge.Withdrawn(dir, qs[0].Seq))
		})
	})

	t.Run("agy cancels call at 180s keeps question open", func(t *testing.T) {
		t.Parallel()

		assert.Less(t, agyAskHold+agyAskCancelMargin, agyMCPCallTimeout,
			"hold plus 5 s cancel margin must finish before agy's 180 s MCP deadline")

		dir := prepareBridge(t, "agy")
		// Simulate clock drift where agy's 180 s MCP cancellation arrives before the local hold timer fires.
		require.NoError(t, bridge.SetAskHold(dir, agyMCPCallTimeout+agyAskCancelMargin))

		synctest.Test(t, func(t *testing.T) {
			c := startMCPPipe(t, dir)
			defer c.close()

			c.send(map[string]any{
				"jsonrpc": "2.0", "id": 9, "method": "tools/call",
				"params": map[string]any{
					"name":      "ask",
					"arguments": map[string]any{"question": "still open?"},
				},
			})

			time.Sleep(agyMCPCallTimeout)
			synctest.Wait()

			qs, err := bridge.Questions(dir)
			require.NoError(t, err)
			require.Len(t, qs, 1)

			// Simulate agy canceling the MCP call at 180 s before our hold fires.
			c.send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "notifications/cancelled", //nolint:misspell // the MCP method is spelled this way
				"params":  map[string]any{"requestId": 9},
			})

			reply, ok := c.waitAskResult(t, 9)
			require.True(t, ok)
			assert.False(t, reply.isError)
			assert.False(t, bridge.Withdrawn(dir, qs[0].Seq), "an agy-canceled ask must stay open")
		})
	})

	t.Run("refused question ends with reason", func(t *testing.T) {
		t.Parallel()

		dir := prepareBridge(t, "agy")

		synctest.Test(t, func(t *testing.T) {
			c := startMCPPipe(t, dir)
			defer c.close()

			c.send(map[string]any{
				"jsonrpc": "2.0", "id": 11, "method": "tools/call",
				"params": map[string]any{
					"name":      "ask",
					"arguments": map[string]any{"question": "too many?"},
				},
			})

			time.Sleep(2 * time.Second)
			synctest.Wait()

			qs, err := bridge.Questions(dir)
			require.NoError(t, err)
			require.Len(t, qs, 1)
			require.NoError(t, bridge.Mark(dir, qs[0].Seq, "report", "rep_refused"))
			require.NoError(t, bridge.Reject(dir, "rep_refused", "dispatch already waits for an answer"))

			reply, ok := c.waitAskResult(t, 11)
			require.True(t, ok)
			assert.True(t, reply.isError)
			assert.Contains(t, reply.text, "dispatch already waits for an answer")
		})
	})

	t.Run("non-agy runtime unchanged", func(t *testing.T) {
		t.Parallel()

		dir := prepareBridge(t, "omp")

		synctest.Test(t, func(t *testing.T) {
			c := startMCPPipe(t, dir)
			defer c.close()

			c.send(map[string]any{
				"jsonrpc": "2.0", "id": 12, "method": "tools/call",
				"params": map[string]any{
					"name":      "ask",
					"arguments": map[string]any{"question": "wait forever?"},
					"_meta":     map[string]any{"progressToken": "tok_omp"},
				},
			})

			replyCh := make(chan mcpAskReply, 1)
			go func() {
				if r, ok := c.waitAskResult(t, 12); ok {
					replyCh <- r
				}
			}()

			// Must remain blocking past 165 s and 10 min for non-agy runtimes.
			select {
			case r := <-replyCh:
				t.Fatalf("non-agy ask returned early: %+v", r)
			case <-time.After(10 * time.Minute):
			}

			qs, err := bridge.Questions(dir)
			require.NoError(t, err)
			require.Len(t, qs, 1)
			assert.False(t, bridge.Withdrawn(dir, qs[0].Seq))

			// Canceling a non-agy ask still withdraws it, byte-identical to before.
			c.send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "notifications/cancelled", //nolint:misspell // the MCP method is spelled this way
				"params":  map[string]any{"requestId": 12},
			})

			reply := <-replyCh
			assert.True(t, reply.isError)
			assert.Equal(t, "The question was withdrawn.", reply.text)
			assert.True(t, bridge.Withdrawn(dir, qs[0].Seq))
		})
	})
}

// Scenario (issue #2058): end-to-end fake agy worker with real MCP workertools and Supervisor.
//   - answer within hold returns in the MCP call and finishes in one prompt;
//   - agy canceling the MCP call at its timeout keeps the question open (not withdrawn), parks the session when
//     turn 1 ends, delivers the late answer in the next session/prompt with omp's late-tool-result wording, and
//     finishes the Task;
//   - a refused question ends with its reason;
//   - a withdrawn Dispatch (Stop) still withdraws its open question.
func TestAnAgyWorkerAskDeliversLateAnswerOnNextPrompt(t *testing.T) {
	t.Parallel()

	t.Run("answer within hold", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-ask")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for ask question")
		}

		answerAgy(g, r, asked.reportID, "q_fast_1", nodeproto.Question{
			ID: "q_fast_1", Text: asked.ask.Text,
			Answer: &nodeproto.Answer{Text: "use omp"},
		})

		waitForAgy(t, r)
		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Equal(t, "answered in call: use omp", r.finished[0].Summary)
		assert.Equal(t, 1, strings.Count(g.said(), "prompt s-1 "), "answered within hold needs only one prompt")
	})

	t.Run("agy cancels call keeps question open and delivers late answer on next prompt", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-ask", "FAKE_AGY_ASK_CANCEL_AFTER=150ms")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for ask question")
		}

		// Wait for fake agy to cancel the MCP call and end turn 1.
		require.Eventually(t, func() bool {
			raw, _ := os.ReadFile(g.log)
			return strings.Contains(string(raw), "ask canceled")
		}, agyPermissionWait, 20*time.Millisecond)

		bridgeDir := bridge.Dir(filepath.Join(g.rt.Home, "run", "dsp_1"))
		// Allow turn 1's end_turn to be processed by Supervisor.tail.
		time.Sleep(350 * time.Millisecond)

		assert.False(t, bridge.Withdrawn(bridgeDir, asked.seq), "question must not be withdrawn when agy cancels")

		select {
		case <-r.done:
			t.Fatalf("worker exited instead of staying open for the late answer; finished=%+v\nagy log:\n%s",
				r.finished, g.said())
		default:
		}

		// Deliver the late answer; worker must send it as the next session/prompt on the same session.
		answerAgy(g, r, asked.reportID, "q_late_1", nodeproto.Question{
			ID: "q_late_1", Text: asked.ask.Text,
			Answer: &nodeproto.Answer{Text: "go with omp"},
		})

		waitForAgy(t, r)
		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Contains(t, r.finished[0].Summary, `<tool_result id="q_late_1" name="ask">`)
		assert.Contains(t, r.finished[0].Summary, "The answer: go with omp")
		assert.Contains(t, r.finished[0].Summary, "</tool_result>")

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "session/new "), "late answer stays on the same session")
		assert.Equal(t, 2, strings.Count(said, "prompt s-1 "), "initial prompt plus late-answer prompt")
		assert.Contains(t, said, "late prompt 2 ")
		// Without a daemon stop, the answer reaches agy once, and its marker names the prompt that carried it
		// (issue #2096).
		assert.Equal(t, 1, strings.Count(said, "late prompt "))
		delivery, ok := bridge.DeliveredIn(bridgeDir, asked.seq)
		assert.True(t, ok)
		assert.NotEmpty(t, delivery.Turn)
		assert.Equal(t, "s-1", delivery.Session)
		assert.Equal(t, idNudgeBase, delivery.Prompt)
	})

	t.Run("refused question ends with reason", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-ask")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for ask question")
		}

		g.sup.Refused("dsp_1", asked.reportID, "only one open question allowed")

		waitForAgy(t, r)
		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Contains(t, r.finished[0].Summary, "refused in call:")
		assert.Contains(t, r.finished[0].Summary, "only one open question allowed")
	})

	t.Run("hold expires keeps question open skips gap 9 nudge and delivers late answer", func(t *testing.T) {
		t.Parallel()

		// Even if agy emits deferred-status text without a tool_call update after the hold result, the open
		// detached ask must park the session without triggering a gap 9 nudge.
		g := newAgyRig(t, "worker-ask",
			"FAKE_AGY_EMIT_TOOL_CALL=0",
			"FAKE_AGY_DEFER_TEXT=Checking model and configuration in the background...",
		)
		g.rt.askHold = 200 * time.Millisecond

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for ask question")
		}

		// Wait for workertools to return the early hold result and agy to finish turn 1.
		require.Eventually(t, func() bool {
			raw, _ := os.ReadFile(g.log)
			return strings.Contains(string(raw), "ask result error=false")
		}, agyPermissionWait, 20*time.Millisecond)

		bridgeDir := bridge.Dir(filepath.Join(g.rt.Home, "run", "dsp_1"))
		time.Sleep(350 * time.Millisecond)

		assert.False(t, bridge.Withdrawn(bridgeDir, asked.seq), "question must stay open after hold expires")
		assert.Equal(t, 1, strings.Count(g.said(), "prompt s-1 "),
			"gap 9 nudge must not fire while parked waiting for a late ask answer")

		select {
		case <-r.done:
			t.Fatalf("worker exited instead of waiting for late answer; finished=%+v\nagy log:\n%s",
				r.finished, g.said())
		default:
		}

		answerAgy(g, r, asked.reportID, "q_hold_1", nodeproto.Question{
			ID: "q_hold_1", Text: asked.ask.Text,
			Answer: &nodeproto.Answer{Text: "ship the omp design"},
		})

		waitForAgy(t, r)
		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Contains(t, r.finished[0].Summary, `<tool_result id="q_hold_1" name="ask">`)
		assert.Contains(t, r.finished[0].Summary, "The answer: ship the omp design")
		assert.Contains(t, r.finished[0].Summary, "</tool_result>")

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "session/new "), "late answer stays on the same session")
		assert.Equal(t, 2, strings.Count(said, "prompt s-1 "), "initial prompt plus late-answer prompt")
		assert.Contains(t, said, "late prompt 2 ")
		assert.NotContains(t, said, "Continue and finish the previous request now")
	})

	t.Run("late refusal after detach is delivered as error tool result", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-ask")
		g.rt.askHold = 200 * time.Millisecond

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for ask question")
		}

		require.Eventually(t, func() bool {
			raw, _ := os.ReadFile(g.log)
			return strings.Contains(string(raw), "ask result error=false")
		}, agyPermissionWait, 20*time.Millisecond)

		time.Sleep(350 * time.Millisecond)
		g.sup.Refused("dsp_1", asked.reportID, "question text too long")

		waitForAgy(t, r)
		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Contains(t, r.finished[0].Summary, `name="ask" error="true">`)
		assert.Contains(t, r.finished[0].Summary, "question text too long")
	})

	t.Run("withdrawn dispatch withdraws open question", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-ask", "FAKE_AGY_ASK_CANCEL_AFTER=150ms")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for ask question")
		}

		require.Eventually(t, func() bool {
			raw, _ := os.ReadFile(g.log)
			return strings.Contains(string(raw), "ask canceled")
		}, agyPermissionWait, 20*time.Millisecond)

		bridgeDir := bridge.Dir(filepath.Join(g.rt.Home, "run", "dsp_1"))
		time.Sleep(350 * time.Millisecond)
		assert.False(t, bridge.Withdrawn(bridgeDir, asked.seq))

		g.sup.Stop("dsp_1")
		waitForAgy(t, r)

		assert.Equal(t, 1, r.stopped)
		assert.True(t, bridge.Withdrawn(bridgeDir, asked.seq), "stopping a Dispatch must withdraw its open question")
	})
}

// Scenario (review round 1 of PR #2077): a native agy session parked after end_turn with the owner's question
// still open ends after one named deadline as a failure saying the question was never answered; the question is
// withdrawn, and a late answer does not resurrect the turn.
func TestReviewParkedAgySessionHasAFailureDeadline(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "worker-ask", "FAKE_AGY_ASK_CANCEL_AFTER=150ms")
	g.rt.lateAskDeadline = 600 * time.Millisecond

	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

	var asked recordedAsk
	select {
	case asked = <-r.asked:
	case <-r.done:
		t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
	case <-time.After(agyPermissionWait):
		g.sup.Release("dsp_1")
		t.Fatal("timed out waiting for ask question")
	}

	waitForAgy(t, r)

	bridgeDir := bridge.Dir(filepath.Join(g.rt.Home, "run", "dsp_1"))
	assert.True(t, bridge.Withdrawn(bridgeDir, asked.seq), "the question of a failed turn is withdrawn")

	r.mu.Lock()
	defer r.mu.Unlock()

	require.Len(t, r.finished, 1)
	assert.Contains(t, r.finished[0].Summary+r.finished[0].Class, "never answered")
	assert.Equal(t, 1, strings.Count(g.said(), "prompt s-1 "), "no late prompt after the turn failed")
}

// Scenario (review round 1 of PR #2077, finding 1; issue #2096): the late answer's marker, written before the send,
// is taken back when the send fails. While the shim cannot be reached the answer is not marked delivered and is sent
// again once it can.
func TestReviewLateAnswerIsNotMarkedWhileItCannotBeSent(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "worker-ask", "FAKE_AGY_ASK_CANCEL_AFTER=150ms")
	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

	var asked recordedAsk
	select {
	case asked = <-r.asked:
	case <-r.done:
		t.Fatalf("worker ended before asking; agy log:\n%s", g.said())
	case <-time.After(agyPermissionWait):
		g.sup.Release("dsp_1")
		t.Fatal("timed out waiting for ask question")
	}

	require.Eventually(t, func() bool {
		raw, _ := os.ReadFile(g.log)
		return strings.Contains(string(raw), "ask canceled")
	}, agyPermissionWait, 20*time.Millisecond)
	time.Sleep(350 * time.Millisecond)

	runDir := filepath.Join(g.rt.Home, "run", "dsp_1")
	sock := filepath.Join(runDir, "in.sock")
	hidden := sock + ".hidden"
	require.NoError(t, os.Rename(sock, hidden), "the shim's socket is where the supervisor dials it")

	bridgeDir := bridge.Dir(runDir)
	g.sup.Asked("dsp_1", asked.reportID, "q_restart_1")
	g.sup.Answer("dsp_1", nodeproto.Question{
		ID: "q_restart_1", Text: asked.ask.Text, Answer: &nodeproto.Answer{Text: "go with omp"},
	})

	// The answer is ready, but every send fails: it must not be marked delivered.
	require.Eventually(t, func() bool {
		_, ok, _ := bridge.Answered(bridgeDir, asked.seq)
		return ok
	}, agyPermissionWait, 20*time.Millisecond)
	time.Sleep(400 * time.Millisecond)
	assert.False(t, bridge.Delivered(bridgeDir, asked.seq), "a marker must not exist for an answer agy did not get")

	require.NoError(t, os.Rename(hidden, sock))
	waitForAgy(t, r)

	require.Len(t, r.finished, 1)
	assert.Contains(t, r.finished[0].Summary, "The answer: go with omp")
	assert.True(t, bridge.Delivered(bridgeDir, asked.seq))
}
