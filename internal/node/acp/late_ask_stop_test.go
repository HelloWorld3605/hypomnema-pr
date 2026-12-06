package acp

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// adoptedEndWait bounds how long an adopted worker may take to end once agy answered its late prompt. A worker that
// missed agy's answer stays parked until agyLateAskDeadline, 4 h.
const adoptedEndWait = 20 * time.Second

// stoppedDaemon is a native agy worker whose daemon stopped while delivering the owner's late answer, and the
// restarted daemon that adopted it (issue #2096).
type stoppedDaemon struct {
	g         *agyRig
	bridgeDir string
	// adopt adopts the worker with a second Supervisor on the same home and returns what it reported.
	adopt func() *reporter
}

// stopWhileDeliveringLateAnswer runs a native agy worker whose ask agy cancels, answers the question, and stops the
// daemon at the step of the late answer's delivery that stopAt picks from the steps seen so far ("sent", "marked").
// The first Supervisor's reader is held inside that step until the test ends, so it reads, marks and checkpoints
// nothing more, as a daemon that stopped right there; fake agy keeps running under its shim.
func stopWhileDeliveringLateAnswer(t *testing.T, stopAt func(seen map[string]bool) bool) *stoppedDaemon {
	t.Helper()

	g := newAgyRig(t, "worker-ask", "FAKE_AGY_ASK_CANCEL_AFTER=150ms")

	var (
		mu      sync.Mutex
		seen    = map[string]bool{}
		stopped = make(chan struct{})
		once    sync.Once
	)

	g.rt.lateAskStep = func(ctx context.Context, stage string) {
		mu.Lock()
		seen[stage] = true
		stop := stopAt(seen)
		mu.Unlock()

		if !stop {
			return
		}

		once.Do(func() { close(stopped) })
		<-ctx.Done()
	}

	first := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), first))
	// The held reader returns once its worker is released, before the home is removed.
	t.Cleanup(func() { g.sup.Release("dsp_1") })

	var asked recordedAsk
	select {
	case asked = <-first.asked:
	case <-first.done:
		t.Fatalf("worker ended before asking; agy got:\n%s", lateLog(g))
	case <-time.After(agyPermissionWait):
		t.Fatal("timed out waiting for ask question")
	}

	require.Eventually(t, func() bool {
		raw, _ := os.ReadFile(g.log)
		return strings.Contains(string(raw), "ask canceled")
	}, agyPermissionWait, 20*time.Millisecond)

	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()

	deadline := time.NewTimer(agyPermissionWait)
	defer deadline.Stop()

	for answering := true; answering; {
		g.sup.Asked("dsp_1", asked.reportID, "q_stop_1")
		g.sup.Answer("dsp_1", nodeproto.Question{
			ID: "q_stop_1", Text: asked.ask.Text, Answer: &nodeproto.Answer{Text: "go with omp"},
		})

		select {
		case <-stopped:
			answering = false
		case <-first.done:
			t.Fatalf("the worker ended before its daemon stopped; agy got:\n%s", lateLog(g))
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("the late answer was never delivered; agy got:\n%s", lateLog(g))
		}
	}

	return &stoppedDaemon{
		g:         g,
		bridgeDir: bridge.Dir(filepath.Join(g.rt.Home, "run", "dsp_1")),
		adopt: func() *reporter {
			sup := &runner.Supervisor{Home: g.sup.Home, Exe: g.sup.Exe, Logger: slog.New(slog.DiscardHandler)}
			rt := &ACPRuntime{
				Home: g.rt.Home, Exe: g.rt.Exe, Paths: g.rt.Paths, URL: g.rt.URL, Env: g.rt.Env, Now: g.rt.Now,
			}
			second := newReporter()
			require.NoError(t, sup.Adopt(t.Context(), rt, g.dispatch(""), second))

			select {
			case <-second.done:
			case <-time.After(adoptedEndWait):
				t.Fatalf("the adopted worker did not end within %s of agy's answer; agy got:\n%s", adoptedEndWait,
					lateLog(g))
			}

			return second
		},
	}
}

// assertLateAnswerReachedAgyOnce says the adopted worker ended with agy's own finish after the one late prompt.
func assertLateAnswerReachedAgyOnce(t *testing.T, s *stoppedDaemon, r *reporter) {
	t.Helper()

	r.mu.Lock()
	defer r.mu.Unlock()

	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
	assert.Contains(t, r.finished[0].Summary, "finished after late prompt")
	assert.Contains(t, r.finished[0].Summary, "The answer: go with omp")

	said := s.g.said()
	assert.Equal(t, 1, strings.Count(said, "late prompt "), "the late answer reaches agy exactly once; agy got:\n%s",
		lateLog(s.g))
	assert.Equal(t, 1, strings.Count(said, "session/new "), "the late answer stays on the same session")
}

// lateLog is what fake agy logged after the worker's first prompt: its late prompts and the ask's end.
func lateLog(g *agyRig) string {
	var out []string

	for line := range strings.SplitSeq(g.said(), "\n") {
		if strings.HasPrefix(line, "late prompt ") || strings.HasPrefix(line, "ask ") {
			out = append(out, line)
		}
	}

	return strings.Join(out, "\n")
}

// Issue #2096, finding 1: the daemon stops once agy has the late answer and its marker is written, before the
// checkpoint keeps the new prompt's id. The adopting daemon still takes agy's answer to that prompt.
func TestAnAdoptedAgyWorkerTakesTheAnswerToALatePromptItsCheckpointMissed(t *testing.T) {
	t.Parallel()

	s := stopWhileDeliveringLateAnswer(t, func(seen map[string]bool) bool { return seen["sent"] && seen["marked"] })
	assertLateAnswerReachedAgyOnce(t, s, s.adopt())
}

// Issue #2137: the daemon stops before writing the delivered marker. The adopting daemon marks and delivers the
// late answer to agy exactly once.
func TestAnAdoptedAgyWorkerDeliversALateAnswerWhenDaemonStoppedBeforeMarker(t *testing.T) {
	t.Parallel()

	s := stopWhileDeliveringLateAnswer(t, func(seen map[string]bool) bool { return seen["before_mark"] })
	assertLateAnswerReachedAgyOnce(t, s, s.adopt())
}

// Issue #2137: the daemon stops after writing the delivered marker and before sending the late prompt to the shim.
// The adopting daemon still delivers the late answer to agy once, rather than waiting forever for a reply to a
// prompt that was never sent.
func TestAnAdoptedAgyWorkerDeliversALateAnswerWhenDaemonStoppedBetweenMarkerAndSend(t *testing.T) {
	t.Parallel()

	s := stopWhileDeliveringLateAnswer(t, func(seen map[string]bool) bool { return seen["marked"] })
	assertLateAnswerReachedAgyOnce(t, s, s.adopt())
}

// Issue #2096, finding 2: the daemon stops right after agy got the late answer. The adopting daemon does not send
// it again: one answer reaches agy once across the restart.
func TestAnAdoptedAgyWorkerDoesNotSendALateAnswerTwice(t *testing.T) {
	t.Parallel()

	s := stopWhileDeliveringLateAnswer(t, func(seen map[string]bool) bool { return seen["sent"] })
	assertLateAnswerReachedAgyOnce(t, s, s.adopt())
}

// Issue #2096, finding 3: a bridge directory reused outside the standard flow holds a marker an earlier turn on the
// same session wrote, naming a later prompt than this turn's. The adopting daemon goes by this turn's own marker
// only: it takes agy's answer to the late prompt it sent, and replays nothing of the earlier turn.
func TestAnAdoptedAgyWorkerIgnoresALateAnswerMarkerOfAnEarlierTurn(t *testing.T) {
	t.Parallel()

	s := stopWhileDeliveringLateAnswer(t, func(seen map[string]bool) bool { return seen["sent"] && seen["marked"] })

	stale, err := bridge.Ask(s.bridgeDir, nodeproto.Ask{Text: "Which login provider?", To: "owner"})
	require.NoError(t, err)
	require.NoError(t, bridge.Answer(s.bridgeDir, stale, "an earlier turn's answer"))
	require.NoError(t, bridge.Detach(s.bridgeDir, stale))
	require.NoError(t, bridge.MarkDelivered(s.bridgeDir, stale,
		bridge.Delivery{Session: "s-1", Prompt: idNudgeBase + 5}))

	assertLateAnswerReachedAgyOnce(t, s, s.adopt())
	assert.NotContains(t, s.g.said(), "an earlier turn's answer")
}
