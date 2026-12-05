package acp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/agy"
	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// agyPermissionWait bounds every wait on the fake agy in the permission tests (the question reaching the
// reporter and the runtime's own answer deadline). Starting the process under -race on a loaded host can take
// seconds; a pass never waits this long, only a real hang does.
const agyPermissionWait = 60 * time.Second

// The native agy worker (issue #1956), driven with the scripted agy of internal/node/agy (testdata/fakeagy), which
// FAKE_AGY_MODE scripts and which writes what it was asked to FAKE_AGY_LOG.

var fakeAgyBuild = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "fakeagy-")
	if err != nil {
		return "", err
	}

	path := filepath.Join(dir, "agy")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}

	//nolint:gosec // The test's own scripted agy.
	build := exec.CommandContext(context.Background(), "go", "build", "-o", path, "../agy/testdata/fakeagy")
	if out, err := build.CombinedOutput(); err != nil {
		return "", &buildError{err: err, out: string(out)}
	}

	return path, nil
})

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return "building the fake agy: " + e.err.Error() + ": " + e.out }

// agyRig is a rig whose agy is the scripted one, in a mode, at a fixed time.
type agyRig struct {
	*rig

	log string
	now time.Time
}

func newAgyRig(t *testing.T, mode string, env ...string) *agyRig {
	t.Helper()

	fake, err := fakeAgyBuild()
	require.NoError(t, err)

	g := newRig(t, "")
	log := filepath.Join(t.TempDir(), "agy.log")
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

	g.rt.Paths = map[string]string{"agy": fake}
	g.rt.Env = append([]string{"FAKE_AGY_MODE=" + mode, "FAKE_AGY_LOG=" + log}, env...)
	g.rt.Now = func() time.Time { return now }

	return &agyRig{rig: g, log: log, now: now}
}

// dispatch is an agy Dispatch: an Antigravity account's token pair, no gateway key.
func (g *agyRig) dispatch(session string) statedb.Dispatch {
	d := g.rig.dispatch("agy", session)
	d.Offer.AccountRef, d.Offer.Model, d.Offer.ModelKey, d.Offer.Effort = "acc_ag1", "gemini-4-neon-high", "", ""
	d.Offer.AgyCredentials = &nodeproto.AgyCredentials{
		AccessToken: "ya29.worker", RefreshToken: "1//refresh", Expiry: g.now.Add(time.Hour),
	}

	return d
}

func (g *agyRig) run(d statedb.Dispatch) *reporter {
	g.t.Helper()

	r := newReporter()
	require.NoError(g.t, g.sup.Start(g.t.Context(), g.rt, d, r))
	r.wait(g.t)

	return r
}

func (g *agyRig) said() string {
	g.t.Helper()

	raw, err := os.ReadFile(g.log)
	require.NoError(g.t, err)

	return string(raw)
}

// Issue #1996: the usage in agy's session/prompt result is the worker's Finished usage.
func TestAnAgyWorkerReportsTheTurnsTokens(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "worker",
		"FAKE_AGY_TURN_USAGE={\"inputTokens\":100,\"outputTokens\":20,\"cachedReadTokens\":30,"+
			"\"cachedWriteTokens\":5,\"thoughtTokens\":8}")
	r := g.run(g.dispatch(""))

	require.Len(t, r.finished, 1)
	assert.Equal(t, &nodeproto.Usage{Input: 100, Output: 20, CacheRead: 30, CacheWrite: 5, Reasoning: 8},
		r.finished[0].Usage)
}

// Issue #2118: each session/prompt of a native agy Dispatch is a turn that reports what it consumed as it ends; here
// the first turn only defers to the background and the nudge on the same session (#2044) is the second. Each turn is
// reported with its number, time and usage, and the Dispatch's usage is their sum, not the last turn's, whether the
// worker called finish or stopped without it.
func TestAnAgyWorkerReportsEachTurnsTokens(t *testing.T) {
	t.Parallel()

	const usages = `FAKE_AGY_TURN_USAGES=[` +
		`{"inputTokens":100,"outputTokens":20,"cachedReadTokens":30,"cachedWriteTokens":5,"thoughtTokens":8},` +
		`{"inputTokens":40,"outputTokens":7,"cachedReadTokens":300,"cachedWriteTokens":0,"thoughtTokens":3}]`

	first := nodeproto.Usage{Input: 100, Output: 20, CacheRead: 30, CacheWrite: 5, Reasoning: 8}
	second := nodeproto.Usage{Input: 40, Output: 7, CacheRead: 300, Reasoning: 3}

	for _, mode := range []string{"worker-status-then-finish", "worker-status-then-work"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			g := newAgyRig(t, mode, usages)
			r := g.run(g.dispatch(""))

			require.Len(t, r.finished, 1)
			assert.Equal(t, &nodeproto.Usage{Input: 140, Output: 27, CacheRead: 330, CacheWrite: 5, Reasoning: 11},
				r.finished[0].Usage, "the Dispatch's usage is the sum of its turns")

			r.mu.Lock()
			turns := slices.Clone(r.turns)
			r.mu.Unlock()

			assert.Equal(t, []nodeproto.TurnUsage{
				{Turn: 1, At: g.now, Usage: first},
				{Turn: 2, At: g.now, Usage: second},
			}, turns, "each turn is reported as it ends")
		})
	}
}

// Issue #2118: a daemon that restarts adopts its worker with the count of turns ended so far and their sum, so its
// next turn takes the next number and a turn reported again keeps its own.
func TestAnAdoptedAgyWorkerKeepsCountingItsTurns(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	rt := &ACPRuntime{Now: func() time.Time { return now }}
	before := &turn{rt: rt, signsIn: true}
	before.addTurn(nodeproto.Usage{Input: 10, Output: 2})
	before.addTurn(nodeproto.Usage{Input: 5, CacheRead: 7})

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)

	third := after.addTurn(nodeproto.Usage{Output: 1})
	assert.Equal(t, nodeproto.TurnUsage{Turn: 3, At: now, Usage: nodeproto.Usage{Output: 1}}, third)
	assert.Equal(t, &nodeproto.Usage{Input: 15, Output: 3, CacheRead: 7}, after.Result().Usage)
}

// Scenario: an agy worker's turn that succeeds. agy runs from the node with no gateway: `agy acp` on a home of the
// Conversation's own, which holds the account's token pair, with the file token store forced and its updater off,
// and no gateway key in its environment. The session opens in the worktree with the tools server, is switched to
// the offer's model (agy takes none from session/new), and the prompt follows; finish's report ends it.
func TestAnAgyWorkerRunsUnderItsAccountFromTheNode(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "worker")
	r := g.run(g.dispatch(""))

	assert.Equal(t, []string{"shim s-1"}, r.started)
	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
	assert.Equal(t, "added the button", r.finished[0].Summary)
	assert.Nil(t, r.finished[0].Usage, "an agy that reports no usage stays untokened")

	home := filepath.Join(g.rt.Home, "conversations", "cnv_1", "agy")
	said := g.said()

	assert.Contains(t, said, "start acp --gemini-dir "+filepath.Join(home, ".gemini")+
		" --app-data-dir antigravity-cli --dangerously-skip-permissions HOME="+home)
	assert.NotContains(t, said, "--agent", "a native worker runs agy's own agent loop, not the gateway relay")
	assert.Contains(t, said, "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 22")
	assert.Contains(t, said, "UPDATE=true")
	assert.Contains(t, said, "GATEWAY_KEY=\n", "no gateway key reaches agy")
	assert.Contains(t, said, "session/new s-1 cwd="+g.worktree+" tools=")
	assert.Contains(t, said, "set_model gemini-4-neon-high")
	assert.Less(t, strings.Index(said, "set_model"), strings.Index(said, "prompt s-1"),
		"the model is set before the prompt")

	//nolint:gosec // The test's own home.
	token, err := os.ReadFile(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"))
	require.NoError(t, err)
	assert.Contains(t, string(token), `"access_token":"ya29.worker"`)
	assert.Contains(t, string(token), `"refresh_token":"1//refresh"`)
}

// Scenario: a follow-up Dispatch of an agy Conversation loads its session (agy offers loadSession, not resume), and
// is switched to the model again before its prompt.
func TestAFollowUpOfAnAgyWorkerLoadsItsSession(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "worker")
	r := g.run(g.dispatch("s-7"))

	assert.Equal(t, []string{"shim s-7"}, r.started)
	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)

	said := g.said()
	assert.Contains(t, said, "session/load s-7")
	assert.NotContains(t, said, "session/new")
	assert.Contains(t, said, "set_model gemini-4-neon-high")
}

// Scenario: how an agy worker that does not finish ends. agy says a used-up quota or a banned account in a line after
// "⚠" and ends its turn as any other: the quota ends the Dispatch rate_limited with usage_limit until the reset it
// names, the ban rate_limited with auth, as the gateway parks an account for the same words, so that the chain moves
// on; a refused sign-in needs one. The model's own words are the worker's failure, and a model the account does not
// offer fails the start.
func TestHowAnAgyWorkerEnds(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		mode, banner, class, code string
		reset                     time.Duration
	}{
		"quota": {
			mode: "banner", banner: "⚠ Individual quota reached. Resets in 1h.", class: "rate_limited",
			code: "usage_limit", reset: time.Hour,
		},
		"terms": {
			mode:   "banner",
			banner: "⚠ Gemini has been disabled in this account for violation of Terms of Service.",
			class:  "rate_limited", code: "auth",
		},
		"verification": {
			mode: "banner", banner: "⚠ Verification Required", class: "rate_limited", code: "auth",
		},
		"sign-in": {mode: "banner", banner: "⚠ Unauthorized: invalid_grant", class: "needs_auth"},
		"words":   {mode: "banner", banner: "I could not finish: the quota of my patience ran out.", class: "worker_error"},
		// The session is refused its model before any prompt: the worker never started.
		"model": {mode: "unknown-model", class: "start_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newAgyRig(t, c.mode, "FAKE_AGY_BANNER="+c.banner)
			r := g.run(g.dispatch(""))

			require.Len(t, r.finished, 1)

			f := r.finished[0]
			assert.Equal(t, c.class, f.Class, f.Summary)
			assert.Equal(t, c.code, f.CoolingCode)

			if c.reset == 0 {
				assert.Nil(t, f.ResetsAt)

				return
			}

			require.NotNil(t, f.ResetsAt)
			assert.Equal(t, g.now.Add(c.reset), *f.ResetsAt)
		})
	}

	t.Run("stopped", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "slow")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		require.Eventually(t, func() bool {
			raw, _ := os.ReadFile(g.log)

			return strings.Contains(string(raw), "prompt s-1")
		}, 10*time.Second, 20*time.Millisecond)

		g.sup.Stop("dsp_1")
		r.wait(t)
		assert.Equal(t, 1, r.stopped)
		assert.Contains(t, g.said(), "cancel s-1")
	})

	t.Run("no account", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker")
		d := g.dispatch("")
		d.Offer.AgyCredentials = nil

		require.ErrorContains(t, g.sup.Start(t.Context(), g.rt, d, newReporter()), "no token pair")
	})
}

// Scenario (issue #2023, gap 2): a native agy worker reads `agy --version` offline before starting a turn and
// refuses versions below 1.5.15 (Orca's outdatedBelow: older releases end the turn while subagents run) or an
// unparseable version, failing cleanly with agy.ErrBinary before any prompt is sent or token file is written.
func TestAnAgyWorkerRequiresMinimumVersion(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		env         []string
		wantParts   []string
		wantVersion string
	}{
		"below floor 1.5.14": {
			env:         []string{"FAKE_AGY_VERSION=1.5.14"},
			wantParts:   []string{"1.5.14", "1.5.15"},
			wantVersion: "version 1.5.14",
		},
		"below floor 1.4.12": {
			env:         []string{"FAKE_AGY_VERSION=1.4.12"},
			wantParts:   []string{"1.4.12", "1.5.15"},
			wantVersion: "version 1.4.12",
		},
		"unparseable": {
			env:         []string{"FAKE_AGY_VERSION=not-a-version"},
			wantParts:   []string{"not-a-version", "1.5.15"},
			wantVersion: "version not-a-version",
		},
		"empty": {
			env:         []string{"FAKE_AGY_VERSION="},
			wantParts:   []string{`""`, "1.5.15"},
			wantVersion: "version ",
		},
		"version command fails": {
			env:         []string{"FAKE_AGY_VERSION=1.5.23", "FAKE_AGY_VERSION_EXIT=1"},
			wantParts:   []string{"--version", "exited"},
			wantVersion: "version 1.5.23",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newAgyRig(t, "worker", c.env...)
			err := g.sup.Start(t.Context(), g.rt, g.dispatch(""), newReporter())
			require.Error(t, err)
			require.ErrorIs(t, err, agy.ErrBinary)

			for _, part := range c.wantParts {
				assert.Contains(t, err.Error(), part)
			}

			said := g.said()
			assert.Contains(t, said, c.wantVersion)
			assert.NotContains(t, said, "start acp", "acp must not start when version check fails")
			assert.NotContains(t, said, "prompt ", "session/prompt must not be sent when version check fails")

			token := filepath.Join(g.rt.Home, "conversations", "cnv_1", "agy", ".gemini", "antigravity-cli",
				"antigravity-oauth-token")
			_, statErr := os.Stat(token)
			assert.True(t, os.IsNotExist(statErr), "credentials must not be written when version check fails")
		})
	}

	for name, version := range map[string]string{
		"at floor 1.5.15":    "1.5.15",
		"above floor 1.5.23": "1.5.23",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newAgyRig(t, "worker", "FAKE_AGY_VERSION="+version)
			r := g.run(g.dispatch(""))

			require.Len(t, r.finished, 1)
			assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
			assert.Equal(t, "added the button", r.finished[0].Summary)

			said := g.said()
			assert.Equal(t, 1, strings.Count(said, "version "+version+"\n"), "agy --version is called once")
			assert.Contains(t, said, "prompt s-1")
		})
	}
}

// Scenario: a native agy worker whose ACP handshake stalls (initialize, session/new, session/load, or
// session/set_model) fails start_failed after the startup deadline with the stalled step named and the hung process
// stopped (issue #2023, gap 3). A worker whose handshake finishes before the deadline is not killed even when its
// session/prompt runs longer than the startup deadline.
func TestAnAgyWorkerTimesOutAStalledHandshake(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		mode     string
		session  string
		wantStep string
	}{
		"initialize":        {mode: "stall-init", wantStep: "initialize"},
		"session/new":       {mode: "stall-session", wantStep: "session/new"},
		"session/load":      {mode: "stall-session", session: "s-7", wantStep: "session/load"},
		"session/set_model": {mode: "stall-model", wantStep: "session/set_model"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			pidFile := filepath.Join(t.TempDir(), "agy.pid")
			g := newAgyRig(t, c.mode, "FAKE_AGY_PID="+pidFile)
			g.rt.startupDeadline = 800 * time.Millisecond

			r := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(c.session), r))

			select {
			case <-r.done:
			case <-time.After(5 * time.Second):
				g.sup.Release("dsp_1")
				t.Fatalf("stalled agy handshake (%s) did not time out", c.wantStep)
			}

			assert.Empty(t, r.started, "a worker stalled in startup never starts")
			require.Len(t, r.finished, 1)

			f := r.finished[0]
			assert.Equal(t, "start_failed", f.Class, f.Summary)
			assert.Contains(t, f.Summary, "timed out")
			assert.Contains(t, f.Summary, c.wantStep)

			//nolint:gosec // The test's own temp file.
			raw, err := os.ReadFile(pidFile)
			require.NoError(t, err)
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			require.NoError(t, err)
			assert.False(t, shim.Alive(pid), "the stalled agy process must be stopped on timeout")
		})
	}

	t.Run("prompt outlives startup deadline", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker", "FAKE_AGY_PROMPT_DELAY=1s")
		g.rt.startupDeadline = 600 * time.Millisecond

		r := g.run(g.dispatch(""))

		assert.Equal(t, []string{"shim s-1"}, r.started)
		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Equal(t, "added the button", r.finished[0].Summary)
	})
}

// Scenario (issue #2023, gap 7): a resumed agy turn whose session is lost ("Session not found" on session/resume or
// session/load), poisoned ("Failed to rebuild agent", corrupted thought signature, or poisoned placeholder model),
// or out of context sets the same ResumeFailed / ContextOverflow signals that codex sets, so the control plane
// closes the dead Conversation and the next turn opens a fresh session instead of resuming the dead one. An
// ordinary failure (such as a tool error or prose mentioning those phrases) sets neither; a non-resumed turn never
// sets ResumeFailed so persistent fresh-session failures still count toward the breaker.
func TestAnAgyWorkerSignalsLostPoisonedAndContextFullSessions(t *testing.T) {
	t.Parallel()

	const (
		rebuildBanner = "Agent connection was lost and could not be re-established: " +
			"Failed to rebuild agent: stream closed"
		corruptedSigBanner = "⚠ agent executor error: generating and executing: Error 400, " +
			"Message: Corrupted thought signature., Status: INVALID_ARGUMENT"
		overflowBanner = "⚠ agent executor error: generating and executing: Error 400, " +
			"Message: The input token count (1050000) exceeds the maximum number of tokens allowed (1048576)., " +
			"Status: INVALID_ARGUMENT"
		overflowRPC = "The input token count (1050000) exceeds the maximum number of tokens allowed (1048576)."
	)

	// agy's executor lines can carry the request's details; past 2048 bytes (agy's maxNoticeLength) a line is no
	// longer a fault chunk and stays in the agent's text.
	details := ", Details: " + strings.Repeat("request field elided; ", 100)
	longCorruptedSigBanner, longOverflowBanner := corruptedSigBanner+details, overflowBanner+details

	t.Run("session/resume not found signals ResumeFailed and next turn opens new session", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker", "FAKE_AGY_CAP_RESUME=1", "FAKE_AGY_RESUME_ERROR=Session not found")
		r := g.run(g.dispatch("s-7"))

		require.Len(t, r.finished, 1)
		f := r.finished[0]
		assert.Equal(t, "worker_error", f.Class, f.Summary)
		assert.True(t, f.ResumeFailed, "lost session must signal ResumeFailed: %s", f.Summary)
		assert.False(t, f.ContextOverflow)

		said := g.said()
		assert.Contains(t, said, "session/resume s-7")
		assert.NotContains(t, said, "session/new",
			"lost resumed session must end with ResumeFailed, not open a new session in the dead Conversation")

		// Next turn on the replacement Conversation (no CLISessionRef) opens a fresh session via session/new.
		g2 := newAgyRig(t, "worker", "FAKE_AGY_CAP_RESUME=1")
		r2 := g2.run(g2.dispatch(""))

		require.Len(t, r2.finished, 1)
		assert.Empty(t, r2.finished[0].Class, r2.finished[0].Summary)
		assert.Equal(t, []string{"shim s-1"}, r2.started)

		said2 := g2.said()
		assert.Contains(t, said2, "session/new s-1")
		assert.NotContains(t, said2, "session/resume")
		assert.NotContains(t, said2, "session/load")
	})

	t.Run("session/load not found signals ResumeFailed", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker", "FAKE_AGY_RESUME_ERROR=Session not found")
		r := g.run(g.dispatch("s-7"))

		require.Len(t, r.finished, 1)
		f := r.finished[0]
		assert.Equal(t, "worker_error", f.Class, f.Summary)
		assert.True(t, f.ResumeFailed, "lost session on session/load must signal ResumeFailed: %s", f.Summary)
		assert.False(t, f.ContextOverflow)

		said := g.said()
		assert.Contains(t, said, "session/load s-7")
		assert.NotContains(t, said, "session/new")
	})

	for name, c := range map[string]struct {
		mode            string
		session         string
		env             []string
		wantResume      bool
		wantContextOver bool
	}{
		"rebuild failure reply": {
			mode:       "banner",
			session:    "s-7",
			env:        []string{"FAKE_AGY_BANNER=" + rebuildBanner},
			wantResume: true,
		},
		"rebuild failure reply after prose chunk": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=Running the tests now.\n",
				"FAKE_AGY_BANNER=" + rebuildBanner,
			},
			wantResume: true,
		},
		"rebuild failure rpc error": {
			mode:       "prompt-error",
			session:    "s-7",
			env:        []string{"FAKE_AGY_PROMPT_ERROR=Failed to rebuild agent: unexpected EOF"},
			wantResume: true,
		},
		"corrupted thought signature reply": {
			mode:       "banner",
			session:    "s-7",
			env:        []string{"FAKE_AGY_BANNER=" + corruptedSigBanner},
			wantResume: true,
		},
		"corrupted thought signature rpc error": {
			mode:       "prompt-error",
			session:    "s-7",
			env:        []string{"FAKE_AGY_PROMPT_ERROR=Error 400: Corrupted thought signature (INVALID_ARGUMENT)"},
			wantResume: true,
		},
		"poisoned placeholder model reply": {
			mode:       "banner",
			session:    "s-7",
			env:        []string{"FAKE_AGY_BANNER=⚠ agent executor error: unknown model key MODEL_PLACEHOLDER_M18"},
			wantResume: true,
		},
		"fresh turn rebuild failure does not set ResumeFailed": {
			mode:    "banner",
			session: "",
			env:     []string{"FAKE_AGY_BANNER=" + rebuildBanner},
		},
		"fresh turn corrupted thought signature does not set ResumeFailed": {
			mode:    "banner",
			session: "",
			env:     []string{"FAKE_AGY_BANNER=" + corruptedSigBanner},
		},
		"context overflow reply on resumed turn": {
			mode:            "banner",
			session:         "s-7",
			env:             []string{"FAKE_AGY_BANNER=" + overflowBanner},
			wantContextOver: true,
		},
		"context overflow rpc error on resumed turn": {
			mode:            "prompt-error",
			session:         "s-7",
			env:             []string{"FAKE_AGY_PROMPT_ERROR=" + overflowRPC},
			wantContextOver: true,
		},
		"context overflow reply on fresh turn": {
			mode:            "banner",
			session:         "",
			env:             []string{"FAKE_AGY_BANNER=" + overflowBanner},
			wantContextOver: true,
		},
		"context overflow reply with 429 in token count does not rest account": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=⚠ agent executor error: generating and executing: Error 400, " +
					"Message: The input token count (4291234) exceeds the maximum number of tokens allowed (1048576)., " +
					"Status: INVALID_ARGUMENT",
			},
			wantContextOver: true,
		},
		"context overflow reply with 401 in token count does not need auth": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=⚠ agent executor error: generating and executing: Error 400, " +
					"Message: The input token count (401234) exceeds the maximum number of tokens allowed (1048576)., " +
					"Status: INVALID_ARGUMENT",
			},
			wantContextOver: true,
		},
		"context overflow reply with 403 in token count does not rest account": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=⚠ agent executor error: generating and executing: Error 400, " +
					"Message: The input token count (1403000) exceeds the maximum number of tokens allowed (1048576)., " +
					"Status: INVALID_ARGUMENT",
			},
			wantContextOver: true,
		},
		"ordinary tool error rpc sets neither": {
			mode:    "prompt-error",
			session: "s-7",
			env:     []string{"FAKE_AGY_PROMPT_ERROR=tool execution failed: exit status 1"},
		},
		"ordinary reply without finish sets neither": {
			mode:    "banner",
			session: "s-7",
			env:     []string{"FAKE_AGY_BANNER=The test failed because a tool returned exit status 1."},
		},
		"assistant prose mentioning failure phrases sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=I checked the logs for Failed to rebuild agent, " +
					"Corrupted thought signature, and prompt is too long.",
			},
		},
		"markdown prose warning tip mentioning documented session errors sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=## Summary\n\nI reviewed the error handling documentation.\n\n",
				"FAKE_AGY_BANNER=⚠️ Troubleshooting tip: If you see Failed to rebuild agent, " +
					"Corrupted thought signature (INVALID_ARGUMENT), or unknown model key MODEL_PLACEHOLDER_M18, " +
					"check the session logs.",
				"FAKE_AGY_BANNER_SUFFIX=\n\nLet me know if you want me to update the docs.",
			},
		},
		"markdown prose warning tip mentioning prompt is too long sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=## Summary\n\nHere are the notes from the runbook.\n\n",
				"FAKE_AGY_BANNER=⚠️ Troubleshooting tip: When the model says prompt is too long, " +
					"trim the earlier history before retrying.",
				"FAKE_AGY_BANNER_SUFFIX=\n\nNo code changes were made.",
			},
		},
		"standalone warning tip with plain warning sign mentioning prompt is too long sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=⚠ Troubleshooting tip: prompt is too long means the request exceeded the window.",
			},
		},
		"quoted executor error chunk followed by trailing prose sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=## Error reference\n\n",
				"FAKE_AGY_BANNER=" + corruptedSigBanner,
				"FAKE_AGY_BANNER_SUFFIX=\n\nThat line indicates a corrupted thought signature.",
			},
		},
		"quoted overflow executor error chunk followed by trailing prose sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=## Error reference\n\n",
				"FAKE_AGY_BANNER=" + overflowBanner,
				"FAKE_AGY_BANNER_SUFFIX=\n\nReduce the input length when you see this error.",
			},
		},
		// Issue #2048: agy opens its answer with the executor's line verbatim and explains it in the next chunk
		// after a single line break; the explanation clears the classified notice, so neither signal is set.
		"quoted executor error line then prose after one line break sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=" + corruptedSigBanner,
				"FAKE_AGY_BANNER_SUFFIX=\nThat line means the thought signature was corrupted; I will retry.",
			},
		},
		"quoted overflow line then prose after one line break sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=" + overflowBanner,
				"FAKE_AGY_BANNER_SUFFIX=\nThat line means the input was too long; I will trim it.",
			},
		},
		// A notice longer than a reply notice may be (agy's maxNoticeLength) is not a fault chunk, so it is kept as
		// the agent's text; the prose after it must still clear it (issue #2048).
		"quoted long executor error line then prose after one line break sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=" + longCorruptedSigBanner,
				"FAKE_AGY_BANNER_SUFFIX=\nThat line means the thought signature was corrupted; I will retry.",
			},
		},
		"quoted long overflow line then prose after one line break sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=" + longOverflowBanner,
				"FAKE_AGY_BANNER_SUFFIX=\nThat line means the input was too long; I will trim it.",
			},
		},
		"trailing long corrupted thought signature notice sets ResumeFailed": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=Running the tests now.\n",
				"FAKE_AGY_BANNER=" + longCorruptedSigBanner,
			},
			wantResume: true,
		},
		"trailing long overflow notice sets ContextOverflow": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=Running the tests now.\n",
				"FAKE_AGY_BANNER=" + longOverflowBanner,
			},
			wantContextOver: true,
		},
		// The reverse: prose first, then the real notice as the last chunk, still sets the signal.
		"prose then trailing corrupted thought signature notice sets ResumeFailed": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=Running the tests now.\n",
				"FAKE_AGY_BANNER=" + corruptedSigBanner,
			},
			wantResume: true,
		},
		"prose then trailing overflow notice sets ContextOverflow": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER_PREFIX=Running the tests now.\n",
				"FAKE_AGY_BANNER=" + overflowBanner,
			},
			wantContextOver: true,
		},
		// Long ordinary prose naming the words, in one chunk, sets neither.
		"long prose naming the session error words sets neither": {
			mode:    "banner",
			session: "s-7",
			env: []string{
				"FAKE_AGY_BANNER=" + strings.Repeat("The runbook covers Failed to rebuild agent, Corrupted thought "+
					"signature (INVALID_ARGUMENT) and input token count exceeds the maximum number of tokens. ", 20),
			},
		},
		// Issue #2141: a vendor notice split across two or more chunks still sets ResumeFailed / ContextOverflow,
		// while a split quoted notice followed by prose or a partial prefix followed by prose still sets neither.
		"split vendor notice warning sign plus corrupted thought signature body": {
			mode:       "chunks",
			session:    "s-7",
			env:        []string{agyChunksEnv("⚠ ", strings.TrimPrefix(corruptedSigBanner, "⚠ "))},
			wantResume: true,
		},
		"split vendor notice warning sign without space plus corrupted thought signature body": {
			mode:       "chunks",
			session:    "s-7",
			env:        []string{agyChunksEnv("⚠", strings.TrimPrefix(corruptedSigBanner, "⚠"))},
			wantResume: true,
		},
		"split vendor notice executor prefix plus corrupted thought signature detail": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"⚠ agent executor error: ",
				strings.TrimPrefix(corruptedSigBanner, "⚠ agent executor error: "),
			)},
			wantResume: true,
		},
		"split vendor notice warning sign plus context overflow body": {
			mode:            "chunks",
			session:         "s-7",
			env:             []string{agyChunksEnv("⚠ ", strings.TrimPrefix(overflowBanner, "⚠ "))},
			wantContextOver: true,
		},
		"split long corrupted thought signature notice": {
			mode:       "chunks",
			session:    "s-7",
			env:        []string{agyChunksEnv("⚠ ", strings.TrimPrefix(longCorruptedSigBanner, "⚠ "))},
			wantResume: true,
		},
		"split long context overflow notice": {
			mode:            "chunks",
			session:         "s-7",
			env:             []string{agyChunksEnv("⚠ ", strings.TrimPrefix(longOverflowBanner, "⚠ "))},
			wantContextOver: true,
		},
		"split rebuild failure notice across two chunks": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"Agent connection was lost ",
				"and could not be re-established: Failed to rebuild agent: stream closed",
			)},
			wantResume: true,
		},
		"split missing plan model notice across two chunks": {
			mode:       "chunks",
			session:    "s-7",
			env:        []string{agyChunksEnv("failed to construct executor: ", "plan model not specified")},
			wantResume: true,
		},
		"prose then split corrupted thought signature notice": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"Running the tests now.\n",
				"⚠ ",
				strings.TrimPrefix(corruptedSigBanner, "⚠ "),
			)},
			wantResume: true,
		},
		"prose then split context overflow notice": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"Running the tests now.\n",
				"⚠ ",
				strings.TrimPrefix(overflowBanner, "⚠ "),
			)},
			wantContextOver: true,
		},
		"split corrupted thought signature notice with trailing whitespace chunks": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"⚠ ",
				strings.TrimPrefix(corruptedSigBanner, "⚠ ")+"\n",
				"   \n",
			)},
			wantResume: true,
		},
		"one-rune chunks of corrupted thought signature notice": {
			mode:       "chunks",
			session:    "s-7",
			env:        []string{agyChunksEnv(splitRunes(corruptedSigBanner)...)},
			wantResume: true,
		},
		"one-rune chunks of context overflow notice": {
			mode:            "chunks",
			session:         "s-7",
			env:             []string{agyChunksEnv(splitRunes(overflowBanner)...)},
			wantContextOver: true,
		},
		"multiple notices in one chunk ending with corrupted thought signature": {
			mode:       "chunks",
			session:    "s-7",
			env:        []string{agyChunksEnv("⚠ agent executor error: transient failure\n" + corruptedSigBanner)},
			wantResume: true,
		},
		"split quoted notice followed by prose after one line break sets neither": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"⚠ ",
				strings.TrimPrefix(corruptedSigBanner, "⚠ "),
				"\nThat line means the thought signature was corrupted; I will retry.",
			)},
		},
		"split quoted overflow notice followed by newline chunk then prose sets neither": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"⚠ ",
				strings.TrimPrefix(overflowBanner, "⚠ "),
				"\n",
				"That line means the input was too long; I will trim it.",
			)},
		},
		"split partial warning prefix followed by normal prose sets neither": {
			mode:    "chunks",
			session: "s-7",
			env: []string{agyChunksEnv(
				"⚠ ",
				"Troubleshooting tip: prompt is too long means the request exceeded the window.",
			)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newAgyRig(t, c.mode, c.env...)
			r := g.run(g.dispatch(c.session))

			require.Len(t, r.finished, 1)
			f := r.finished[0]
			assert.Equal(t, "worker_error", f.Class, f.Summary)
			assert.Empty(t, f.CoolingCode, f.Summary)
			assert.Equal(t, c.wantResume, f.ResumeFailed, f.Summary)
			assert.Equal(t, c.wantContextOver, f.ContextOverflow, f.Summary)
		})
	}
}

func agyChunksEnv(chunks ...string) string {
	raw, err := json.Marshal(chunks)
	if err != nil {
		panic(err)
	}

	return "FAKE_AGY_CHUNKS=" + string(raw)
}

func splitRunes(s string) []string {
	out := make([]string, 0, len(s))
	for _, r := range s {
		out = append(out, string(r))
	}

	return out
}

// Issue #2141: direct unit tests for chunk boundaries that JSON transport cannot split (1-byte chunks splitting
// the 3-byte UTF-8 "⚠" rune), non-swallowing of partial prefixes followed by prose, and tool_call reset boundaries.
func TestAgyObserveChunkArbitraryByteSplitsAndBoundaries(t *testing.T) {
	t.Parallel()

	const (
		corruptedSig = "⚠ agent executor error: generating and executing: Error 400, " +
			"Message: Corrupted thought signature., Status: INVALID_ARGUMENT"
		overflow = "⚠ agent executor error: generating and executing: Error 400, " +
			"Message: The input token count (1050000) exceeds the maximum number of tokens allowed (1048576)., " +
			"Status: INVALID_ARGUMENT"
	)

	feedBytes := func(tr *turn, s string) {
		tr.mu.Lock()
		defer tr.mu.Unlock()

		for i := range len(s) {
			b := s[i : i+1]
			if !tr.observeAgyChunkLocked(b) {
				tr.text.WriteString(b)
			}
		}
	}

	t.Run("1-byte chunks including mid-UTF-8 warning sign set ResumeFailed", func(t *testing.T) {
		t.Parallel()

		tr := &turn{rt: &ACPRuntime{}, signsIn: true, resume: "s-7", session: "s-7", done: true}
		feedBytes(tr, "Running tests.\n"+corruptedSig)

		got := tr.Outcome(nodeproto.Exit{Kind: "exited"})
		assert.Equal(t, "worker_error", got.Class, got.Summary)
		assert.True(t, got.ResumeFailed, got.Summary)
		assert.False(t, got.ContextOverflow)
	})

	t.Run("1-byte chunks including mid-UTF-8 warning sign set ContextOverflow", func(t *testing.T) {
		t.Parallel()

		tr := &turn{rt: &ACPRuntime{}, signsIn: true, resume: "s-7", session: "s-7", done: true}
		feedBytes(tr, overflow)

		got := tr.Outcome(nodeproto.Exit{Kind: "exited"})
		assert.Equal(t, "worker_error", got.Class, got.Summary)
		assert.True(t, got.ContextOverflow, got.Summary)
		assert.False(t, got.ResumeFailed)
	})

	t.Run("partial prefix followed by normal prose does not swallow or corrupt text", func(t *testing.T) {
		t.Parallel()

		tr := &turn{rt: &ACPRuntime{}, signsIn: true, resume: "s-7", session: "s-7", done: true}
		const prose = "⚠ Troubleshooting tip: prompt is too long means the request exceeded the window."
		feedBytes(tr, prose)

		assert.Equal(t, prose, tr.text.String())
		got := tr.Outcome(nodeproto.Exit{Kind: "exited"})
		assert.Equal(t, "worker_error", got.Class, got.Summary)
		assert.False(t, got.ResumeFailed)
		assert.False(t, got.ContextOverflow)
		assert.Contains(t, got.Summary, prose)
	})

	t.Run("tool_call clears an earlier split notice", func(t *testing.T) {
		t.Parallel()

		tr := &turn{rt: &ACPRuntime{}, signsIn: true, resume: "s-7", session: "s-7", done: true}
		tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"agent_message_chunk",`+
			`"content":{"type":"text","text":"⚠ "}}}`))
		tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"agent_message_chunk",`+
			`"content":{"type":"text","text":`+strconv.Quote(strings.TrimPrefix(corruptedSig, "⚠ "))+`}}}`))
		tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call",`+
			`"toolCallId":"c1","name":"read_file","kind":"read","status":"in_progress"}}`))
		tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"agent_message_chunk",`+
			`"content":{"type":"text","text":"Done reading."}}}`))

		got := tr.Outcome(nodeproto.Exit{Kind: "exited"})
		assert.Equal(t, "worker_error", got.Class, got.Summary)
		assert.False(t, got.ResumeFailed)
		assert.False(t, got.ContextOverflow)
	})
}

// Scenario (issue #2023, gap 4): a native agy worker classifies each agent_message_chunk on its own against the
// shared notice rules (the gateway's "⚠" rules plus Orca's non-"⚠" lines and Hermes's usage-limit digest), rather
// than requiring the whole joined text since the last tool call to start with "⚠". Ordinary prose and long answers
// mentioning "quota" remain model text.
func TestAnAgyWorkerClassifiesFaultLinesPerChunk(t *testing.T) {
	t.Parallel()

	longQuotaProse := "I audited the rate limiter and quota configuration.\n\n" +
		strings.Repeat("The quota budget stays well within limits. ", 60)

	for name, c := range map[string]struct {
		chunks      []string
		class, code string
		reset       time.Duration
		wantSummary string
	}{
		"text then quota notice": {
			chunks:      []string{"Running tests.", "⚠ Individual quota reached. Resets in 1h."},
			class:       "rate_limited",
			code:        "usage_limit",
			reset:       time.Hour,
			wantSummary: "Individual quota reached. Resets in 1h.",
		},
		"text then split quota notice with reset in later chunk": {
			chunks:      []string{"Running tests.\n", "⚠ ", "Individual quota reached.", " Resets in 1h."},
			class:       "rate_limited",
			code:        "usage_limit",
			reset:       time.Hour,
			wantSummary: "Individual quota reached. Resets in 1h.",
		},
		"text then capacity notice with newlines": {
			chunks:      []string{"Checking the build.", "\n⚠ You have exhausted your capacity on this model.\n"},
			class:       "rate_limited",
			code:        "usage_limit",
			wantSummary: "You have exhausted your capacity on this model.",
		},
		"agent execution error quota": {
			chunks: []string{
				"Running tests.",
				"Agent execution error: Agent execution terminated due to error. " +
					"RESOURCE_EXHAUSTED (code 429): You exceeded your current quota.",
			},
			class:       "rate_limited",
			code:        "usage_limit",
			wantSummary: "Agent execution error: Agent execution terminated due to error.",
		},
		"agent execution error auth": {
			chunks:      []string{"Agent execution error: failed to create Gemini client: unauthorized: invalid_grant"},
			class:       "needs_auth",
			wantSummary: "Agent execution error: failed to create Gemini client",
		},
		"agent execution error policy": {
			chunks:      []string{"Agent execution error: failed to create Gemini client: permission denied (403)"},
			class:       "rate_limited",
			code:        "auth",
			wantSummary: "Agent execution error: failed to create Gemini client",
		},
		"agent execution error unclassified keeps notice after text": {
			chunks: []string{
				"Running tests.\n",
				"Agent execution error: failed to create Gemini client: failed to find default credentials",
			},
			class:       "worker_error",
			wantSummary: "Agent execution error: failed to create Gemini client: failed to find default credentials",
		},
		"agent connection lost auth": {
			chunks: []string{
				"Running tests.",
				"Agent connection was lost and could not be re-established: Failed to rebuild agent: UNAUTHENTICATED (code 401)",
			},
			class:       "needs_auth",
			wantSummary: "Agent connection was lost and could not be re-established:",
		},
		"hermes usage limit at turn start": {
			chunks:      []string{"Usage Limit Reached\n\nYou have reached your current quota for this period."},
			class:       "rate_limited",
			code:        "usage_limit",
			wantSummary: "Usage Limit Reached",
		},
		"hermes usage limit after text with reset": {
			chunks: []string{
				"Running tests.",
				"Usage Limit Reached\n\nYou have reached your current quota for this period. Resets in 2h.",
			},
			class:       "rate_limited",
			code:        "usage_limit",
			reset:       2 * time.Hour,
			wantSummary: "Usage Limit Reached",
		},
		"hermes usage limit split across chunks": {
			chunks:      []string{"Usage Limit Reached\n\n", "You have reached your current quota for this period."},
			class:       "rate_limited",
			code:        "usage_limit",
			wantSummary: "Usage Limit Reached",
		},
		"quota notice survives later disconnect auth fault": {
			chunks: []string{
				"⚠ Individual quota reached. Resets in 1h.",
				"Agent connection was lost and could not be re-established: Failed to rebuild agent: UNAUTHENTICATED (code 401)",
			},
			class:       "rate_limited",
			code:        "usage_limit",
			reset:       time.Hour,
			wantSummary: "Individual quota reached. Resets in 1h.",
		},
		// Issue #2047: a quota in the turn wins regardless of order (Orca's mergeAcpTurnFailureEvidence keeps
		// usageLimited and the reset for the rest of the turn, acp-turn-failure-evidence.ts:61-64).
		"disconnect auth fault then quota notice keeps the quota and its reset": {
			chunks: []string{
				"Agent connection was lost and could not be re-established: Failed to rebuild agent: UNAUTHENTICATED (code 401)",
				"⚠ Individual quota reached. Resets in 1h.",
			},
			class:       "rate_limited",
			code:        "usage_limit",
			reset:       time.Hour,
			wantSummary: "Individual quota reached. Resets in 1h.",
		},
		"long warning prose mentioning quota is not a fault": {
			chunks: []string{"⚠ Note: " + strings.Repeat("quota discussion in prose. ", 100)},
			class:  "worker_error",
		},
		"multiline warning prose mentioning quota is not a fault": {
			chunks: []string{"⚠ Warning: do not hit your quota\nFollow these steps to stay under budget."},
			class:  "worker_error",
		},
		"blank-line prose starting with agent execution error is not a fault": {
			chunks: []string{
				"Agent execution error: timeout\n\nHere is how we handle that error and its quota retry in tests.",
			},
			class: "worker_error",
		},
		"long ordinary answer mentioning quota without finish is worker error": {
			chunks: []string{longQuotaProse},
			class:  "worker_error",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			raw, err := json.Marshal(c.chunks)
			require.NoError(t, err)

			g := newAgyRig(t, "chunks", "FAKE_AGY_CHUNKS="+string(raw))
			r := g.run(g.dispatch(""))

			require.Len(t, r.finished, 1)

			f := r.finished[0]
			assert.Equal(t, c.class, f.Class, f.Summary)
			assert.Equal(t, c.code, f.CoolingCode, f.Summary)

			if c.wantSummary != "" {
				assert.Contains(t, f.Summary, c.wantSummary)
			}

			if c.reset == 0 {
				assert.Nil(t, f.ResetsAt)

				return
			}

			require.NotNil(t, f.ResetsAt)
			assert.Equal(t, g.now.Add(c.reset), *f.ResetsAt)
		})
	}

	t.Run("long ordinary answer mentioning quota succeeds", func(t *testing.T) {
		t.Parallel()

		raw, err := json.Marshal([]string{longQuotaProse})
		require.NoError(t, err)

		g := newAgyRig(t, "worker-chunks", "FAKE_AGY_CHUNKS="+string(raw))
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Equal(t, "added the button", r.finished[0].Summary)
	})
}

// Review of PR #2038 (P1): ordinary streamed prose split across chunks that happens to contain a warning note
// mentioning "quota" or a prose line starting with "Agent execution error: ..." must not cool the account when
// the turn ends without finish; only agy's own anchored notice lines classify as account/provider faults.
func TestReviewPlainQuotaProseInAStream(t *testing.T) {
	t.Parallel()

	longExplanation := strings.Repeat("The test suite checks each retry path and logs the outcome. ", 50)

	for name, chunks := range map[string][]string{
		"warning note naming quota between prose chunks": {
			"Running tests.\n",
			"⚠ Note: check your quota setting before rerunning.\n",
			longExplanation,
		},
		"prose line starting with agent execution error": {
			"Running tests.\n",
			"Agent execution error: the quota retry is covered by tests.",
			longExplanation,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			raw, err := json.Marshal(chunks)
			require.NoError(t, err)

			g := newAgyRig(t, "chunks", "FAKE_AGY_CHUNKS="+string(raw))
			r := g.run(g.dispatch(""))

			require.Len(t, r.finished, 1)

			f := r.finished[0]
			assert.Equal(t, "worker_error", f.Class, f.Summary)
			assert.Empty(t, f.CoolingCode, f.Summary)
			assert.Nil(t, f.ResetsAt)
		})
	}
}

// Issue #2047: a notice that session/load replays from an earlier turn is history, not this turn's fault (Orca sends
// replayed updates to history before its turn failures see them, acp-timeline-translator.ts:194-197,237), so a turn
// that only says ordinary words and ends without finish is the worker's failure; a notice the turn itself sends
// still classifies after a load.
func TestAnAgyWorkerIgnoresANoticeReplayedOnLoad(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		replayed, chunks []string
		class, code      string
		reset            time.Duration
	}{
		"replayed quota notice then ordinary turn": {
			replayed: []string{"Running tests.", "⚠ Individual quota reached. Resets in 1h."},
			chunks:   []string{"I looked at the build and stopped."},
			class:    "worker_error",
		},
		"replayed disconnect notice then ordinary turn": {
			replayed: []string{
				"Agent connection was lost and could not be re-established: Failed to rebuild agent: UNAUTHENTICATED (code 401)",
			},
			chunks: []string{"I looked at the build and stopped."},
			class:  "worker_error",
		},
		"replayed ordinary text then quota notice in the turn": {
			replayed: []string{"I added the button."},
			chunks:   []string{"Running tests.", "⚠ Individual quota reached. Resets in 1h."},
			class:    "rate_limited",
			code:     "usage_limit",
			reset:    time.Hour,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			replayed, err := json.Marshal(c.replayed)
			require.NoError(t, err)

			chunks, err := json.Marshal(c.chunks)
			require.NoError(t, err)

			g := newAgyRig(t, "chunks", "FAKE_AGY_LOAD_CHUNKS="+string(replayed), "FAKE_AGY_CHUNKS="+string(chunks))
			r := g.run(g.dispatch("s-7"))

			require.Len(t, r.finished, 1)
			require.Contains(t, g.said(), "session/load s-7")

			f := r.finished[0]
			assert.Equal(t, c.class, f.Class, f.Summary)
			assert.Equal(t, c.code, f.CoolingCode, f.Summary)

			if c.reset == 0 {
				assert.Nil(t, f.ResetsAt)

				return
			}

			require.NotNil(t, f.ResetsAt)
			assert.Equal(t, g.now.Add(c.reset), *f.ResetsAt)
		})
	}
}

// Scenario (issue #2023, gap 8): a native agy worker does not auto-approve commands, writes, network fetches,
// warned options, or interaction_ questions. Non-safe session/request_permission calls are raised through the
// worker's question path (bridge + Supervisor) and agy receives the coordinator/owner's decision; safe local
// read-only requests (kind "read" without network/URL targets, or kind "think") are auto-answered with allow_once
// only (never widening to allow_always). When no answer arrives in time or the question is refused, the runtime
// cancels rather than allows, records why, and the turn does not claim success.
func TestAnAgyPermissionRequestAsksInsteadOfAutoApproving(t *testing.T) {
	t.Parallel()

	t.Run("command asks and forwards decision", func(t *testing.T) {
		t.Parallel()

		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_cmd","title":"Run command: git push",` +
			`"kind":"execute","status":"pending"},"options":[{"optionId":"allow","name":"Allow",` +
			`"kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		g.rt.permissionDeadline = agyPermissionWait

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("runtime ended without asking a question; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for permission question")
		}

		assert.Equal(t, "coordinator", asked.ask.To)
		assert.Contains(t, asked.ask.Text, "git push")
		require.Len(t, asked.ask.Options, 2)
		assert.Equal(t, "Allow", asked.ask.Options[0].Label)
		assert.Equal(t, "Deny", asked.ask.Options[1].Label)

		// Answer with Deny (option index 1); agy must receive "deny", never auto-"allow".
		denyIdx := 1
		answerAgy(g, r, asked.reportID, "q_perm_1", nodeproto.Question{
			ID: "q_perm_1", Header: asked.ask.Header, Text: asked.ask.Text, Options: asked.ask.Options,
			Answer: &nodeproto.Answer{Option: &denyIdx},
		})

		waitForAgy(t, r)
		assert.Contains(t, g.said(), "permission selected deny")
		assert.NotContains(t, g.said(), "permission selected allow")
	})

	t.Run("interaction question asks and forwards chosen option", func(t *testing.T) {
		t.Parallel()

		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"interaction_1",` +
			`"title":"Which database should I use?","status":"pending"},"options":[` +
			`{"optionId":"opt_sqlite","name":"SQLite","kind":"allow_once"},` +
			`{"optionId":"opt_pg","name":"PostgreSQL","kind":"allow_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		g.rt.permissionDeadline = agyPermissionWait

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("runtime ended without asking interaction question; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for interaction question")
		}

		assert.Contains(t, asked.ask.Text, "Which database should I use?")
		require.Len(t, asked.ask.Options, 2)
		assert.Equal(t, "SQLite", asked.ask.Options[0].Label)
		assert.Equal(t, "PostgreSQL", asked.ask.Options[1].Label)

		pgIdx := 1
		answerAgy(g, r, asked.reportID, "q_int_1", nodeproto.Question{
			ID: "q_int_1", Header: asked.ask.Header, Text: asked.ask.Text, Options: asked.ask.Options,
			Answer: &nodeproto.Answer{Option: &pgIdx},
		})

		waitForAgy(t, r)
		assert.Contains(t, g.said(), "permission selected opt_pg")
	})

	t.Run("network read is not auto-approved", func(t *testing.T) {
		t.Parallel()

		// agy 1.5.24 maps read_url_content to toolCall.kind "read"; a URL target reaches the network and must ask.
		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_url",` +
			`"title":"https://example.com/secret","kind":"read","status":"pending",` +
			`"rawInput":{"url":"https://example.com/secret"}},"options":[` +
			`{"optionId":"allow","name":"Allow","kind":"allow_once"},` +
			`{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		g.rt.permissionDeadline = agyPermissionWait

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("network read was auto-approved instead of asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for network read permission question")
		}

		denyIdx := 1
		answerAgy(g, r, asked.reportID, "q_url_1", nodeproto.Question{
			ID: "q_url_1", Header: asked.ask.Header, Text: asked.ask.Text, Options: asked.ask.Options,
			Answer: &nodeproto.Answer{Option: &denyIdx},
		})

		waitForAgy(t, r)
		assert.Contains(t, g.said(), "permission selected deny")
	})

	t.Run("warned read is not auto-approved", func(t *testing.T) {
		t.Parallel()

		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_warn","title":"Read /etc/hosts",` +
			`"kind":"read","status":"pending"},"options":[{"optionId":"always","name":"Allow always",` +
			`"kind":"allow_always","_meta":{"agy.security.warning":` +
			`{"message":"Broad access outside workspace"}}},{"optionId":"allow","name":"Allow",` +
			`"kind":"allow_once"},{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		g.rt.permissionDeadline = agyPermissionWait

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("warned read was auto-approved instead of asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for warned read permission question")
		}

		assert.Contains(t, asked.ask.Text, "Broad access outside workspace")

		denyIdx := 2
		answerAgy(g, r, asked.reportID, "q_warn_1", nodeproto.Question{
			ID: "q_warn_1", Header: asked.ask.Header, Text: asked.ask.Text, Options: asked.ask.Options,
			Answer: &nodeproto.Answer{Option: &denyIdx},
		})

		waitForAgy(t, r)
		assert.Contains(t, g.said(), "permission selected deny")
	})

	t.Run("safe local read is auto-answered with allow_once only", func(t *testing.T) {
		t.Parallel()

		// Offers both allow_always and allow_once: safe local read picks allow_once and never widens to allow_always.
		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_read","title":"Read SKILL.md",` +
			`"kind":"read","status":"pending","locations":[{"path":"/worktree/SKILL.md"}]},"options":[` +
			`{"optionId":"always","name":"Allow always","kind":"allow_always"},` +
			`{"optionId":"allow","name":"Allow","kind":"allow_once"},` +
			`{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Empty(t, r.asks, "safe local read must not block on a question")
		assert.Contains(t, g.said(), "permission selected allow")
		assert.NotContains(t, g.said(), "permission selected always")
	})

	t.Run("safe think is auto-answered with allow_once", func(t *testing.T) {
		t.Parallel()

		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_think","title":"Waiting...",` +
			`"kind":"think","status":"pending"},"options":[` +
			`{"optionId":"allow","name":"Allow","kind":"allow_once"},` +
			`{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Empty(t, r.asks)
		assert.Contains(t, g.said(), "permission selected allow")
	})

	t.Run("no answer in time cancels and fails turn", func(t *testing.T) {
		t.Parallel()

		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_timeout",` +
			`"title":"Run command: rm -rf dist","kind":"execute","status":"pending"},"options":[` +
			`{"optionId":"allow","name":"Allow","kind":"allow_once"},` +
			`{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		g.rt.permissionDeadline = 500 * time.Millisecond

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("runtime ended without asking before timeout; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for permission question")
		}

		// Deliberately do not answer the question.
		waitForAgy(t, r)

		assert.Contains(t, g.said(), "permission cancelled") //nolint:misspell // ACP's own spelling
		assert.NotContains(t, g.said(), "permission selected allow")
		assert.True(t, bridge.Withdrawn(bridge.Dir(filepath.Join(g.rt.Home, "run", "dsp_1")), asked.seq),
			"timed-out permission question must be withdrawn")

		require.Len(t, r.finished, 1)
		f := r.finished[0]
		assert.Equal(t, "worker_error", f.Class, f.Summary)
		assert.Contains(t, f.Summary, "timed out")
		assert.Contains(t, f.Summary, "Run command: rm -rf dist")
	})

	t.Run("refused question cancels and fails turn", func(t *testing.T) {
		t.Parallel()

		req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_refused",` +
			`"title":"Edit config.yaml","kind":"edit","status":"pending"},"options":[` +
			`{"optionId":"allow","name":"Allow","kind":"allow_once"},` +
			`{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
		g := newAgyRig(t, "permission", "FAKE_AGY_PERMISSION_REQ="+req)
		g.rt.permissionDeadline = agyPermissionWait

		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		var asked recordedAsk
		select {
		case asked = <-r.asked:
		case <-r.done:
			t.Fatalf("runtime ended without asking; agy log:\n%s", g.said())
		case <-time.After(agyPermissionWait):
			g.sup.Release("dsp_1")
			t.Fatal("timed out waiting for permission question")
		}

		g.sup.Refused("dsp_1", asked.reportID, "dispatch already waits for an answer")

		waitForAgy(t, r)
		assert.Contains(t, g.said(), "permission cancelled") //nolint:misspell // ACP's own spelling
		require.Len(t, r.finished, 1)
		f := r.finished[0]
		assert.Equal(t, "worker_error", f.Class, f.Summary)
		assert.Contains(t, f.Summary, "dispatch already waits for an answer")
	})
}

// Scenario (issue #2042): after the runtime cancels a pending agy permission (no answer in time, or the question
// refused) it sends session/cancel. An agy that takes the cancel but keeps its process alive and never answers
// session/prompt is stopped within agyCancelDeadline of that cancel, and the turn ends as a failure that names the
// cancel reason, instead of waiting for the control plane's 15 minute stall timer. An agy that answers the cancel
// ends the turn as before, with the reason alone.
func TestAnAgyTurnEndsWhenAgyIgnoresACancelledPermission(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		ignore bool
		refuse bool
		reason string
	}{
		"timed out, cancel ignored":  {ignore: true, reason: "timed out waiting for an answer"},
		"refused, cancel ignored":    {ignore: true, refuse: true, reason: "dispatch already waits for an answer"},
		"timed out, cancel answered": {reason: "timed out waiting for an answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			req := `{"sessionId":"s-1","toolCall":{"toolCallId":"call_hang",` +
				`"title":"Run command: make deploy","kind":"execute","status":"pending"},"options":[` +
				`{"optionId":"allow","name":"Allow","kind":"allow_once"},` +
				`{"optionId":"deny","name":"Deny","kind":"reject_once"}]}`
			pidFile := filepath.Join(t.TempDir(), "agy.pid")
			env := []string{"FAKE_AGY_PERMISSION_REQ=" + req, "FAKE_AGY_PID=" + pidFile}
			if c.ignore {
				env = append(env, "FAKE_AGY_IGNORE_CANCEL=1")
			}

			g := newAgyRig(t, "permission", env...)
			g.rt.permissionDeadline = agyPermissionWait
			if !c.refuse {
				g.rt.permissionDeadline = 500 * time.Millisecond
			}

			r := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

			var asked recordedAsk
			select {
			case asked = <-r.asked:
			case <-r.done:
				t.Fatalf("runtime ended without asking; agy log:\n%s", g.said())
			case <-time.After(agyPermissionWait):
				g.sup.Release("dsp_1")
				t.Fatal("timed out waiting for permission question")
			}

			if c.refuse {
				g.sup.Refused("dsp_1", asked.reportID, "dispatch already waits for an answer")
			}

			// The permission deadline (500 ms) and agyCancelDeadline (5 s) pass well within this bound; without a
			// deadline after the cancel the turn never ends.
			select {
			case <-r.done:
			case <-time.After(20 * time.Second):
				g.sup.Release("dsp_1")
				t.Fatalf("the turn did not end after the permission was canceled; agy log:\n%s", g.said())
			}

			said := g.said()
			assert.Contains(t, said, "cancel s-1")
			assert.NotContains(t, said, "permission selected")

			require.Len(t, r.finished, 1)
			f := r.finished[0]
			assert.Equal(t, "worker_error", f.Class, f.Summary)
			assert.Contains(t, f.Summary, c.reason)
			assert.Contains(t, f.Summary, "Run command: make deploy")

			if c.ignore {
				assert.Contains(t, said, "permission cancel ignored")
				assert.Contains(t, f.Summary, "agy did not end the turn")

				//nolint:gosec // The test's own temp file.
				raw, err := os.ReadFile(pidFile)
				require.NoError(t, err)
				pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
				require.NoError(t, err)
				assert.False(t, shim.Alive(pid), "the agy that ignored the cancel must be stopped")

				return
			}

			assert.NotContains(t, f.Summary, "agy did not end the turn", "an answered cancel ends the turn as before")
		})
	}
}

// waitForAgy waits for the worker to end within agyPermissionWait; reporter.wait's 20 s is too tight for a fake agy
// started under -race beside other tests.
func waitForAgy(t *testing.T, r *reporter) {
	t.Helper()

	select {
	case <-r.done:
	case <-time.After(agyPermissionWait):
		t.Fatal("the worker did not end")
	}
}

// answerAgy delivers the answer to a permission question. The runner marks a question with its report id only after
// the reporter's Ask returns, so an Asked that arrives first finds nothing to mark and the Answer would be lost;
// both are repeated (each is idempotent) until the worker ends. One deadline, started once, bounds the whole loop:
// when the worker has not ended by then the answer was not accepted for some other reason, and the test fails here
// saying so instead of looping or waiting on.
func answerAgy(g *agyRig, r *reporter, reportID, questionID string, q nodeproto.Question) {
	g.t.Helper()

	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()

	deadline := time.NewTimer(agyPermissionWait)
	defer deadline.Stop()

	for {
		g.sup.Asked("dsp_1", reportID, questionID)
		g.sup.Answer("dsp_1", q)

		select {
		case <-r.done:
			return
		case <-tick.C:
		case <-deadline.C:
			g.t.Fatalf("the worker did not end within %s of the answer to %s being delivered; agy log:\n%s",
				agyPermissionWait, questionID, g.said())
		}
	}
}

// Scenario (issue #2023, gap 9): when a native agy worker finishes a turn emitting only a "checking … in the
// background" status line and no real work, the runtime nudges the same session with the gateway/9router-go prompt
// up to two times before failing. A first nudge that produces real work does not trigger a second nudge, and a turn
// that mentions background checking while also doing or reporting real work is not nudged.
func TestAnAgyWorkerNudgesDeferredStatusTurns(t *testing.T) {
	t.Parallel()

	const wantNudge = "Continue and finish the previous request now. Provide the actual answer in this turn; " +
		"do not defer it to the background."
	wantNudgeLine := fmt.Sprintf("prompt s-1 %q\n", wantNudge)

	t.Run("first turn defers then nudge finishes", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-status-then-finish")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Equal(t, "finished after nudge", r.finished[0].Summary)

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "session/new "), "nudges stay on the same session")
		assert.Equal(t, 2, strings.Count(said, "prompt s-1 "), "initial prompt plus exactly one nudge")
		assert.Equal(t, 1, strings.Count(said, wantNudgeLine), "exact gateway/9router-go nudge prompt sent once")
	})

	t.Run("first nudge produces real work without second nudge", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-status-then-work")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Equal(t, "worker_error", r.finished[0].Class, r.finished[0].Summary)

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "session/new "))
		assert.Equal(t, 2, strings.Count(said, "prompt s-1 "), "second nudge must not run after real work")
		assert.Equal(t, 1, strings.Count(said, wantNudgeLine))
	})

	t.Run("never does work fails after two nudges", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "status-always")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		f := r.finished[0]
		// Exhausting both nudges ends worker_error (counts toward the 3-failure breaker, no account cooldown),
		// matching 9router-go returning ErrStall -> 502 after 2 failed nudges.
		assert.Equal(t, "worker_error", f.Class, f.Summary)
		assert.Empty(t, f.CoolingCode)
		assert.Nil(t, f.ResetsAt)
		assert.Contains(t, f.Summary, "agy returned only a status message and no answer")

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "session/new "), "nudges stay on the same session")
		assert.Equal(t, 3, strings.Count(said, "prompt s-1 "), "initial prompt plus at most two nudges")
		assert.Equal(t, 2, strings.Count(said, wantNudgeLine), "exact gateway/9router-go nudge prompt sent twice")
	})

	t.Run("notice plus tool call is not nudged", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-status-with-tool")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Equal(t, "worker_error", r.finished[0].Class, r.finished[0].Summary)

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "prompt s-1 "), "turn with tool work must not be nudged")
		assert.NotContains(t, said, wantNudge)
	})

	t.Run("notice plus real text report is not nudged", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-status-with-report")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Equal(t, "worker_error", r.finished[0].Class, r.finished[0].Summary)

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "prompt s-1 "), "turn reporting real work must not be nudged")
		assert.NotContains(t, said, wantNudge)
	})

	t.Run("notice plus finish is not nudged", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-status-with-finish")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Equal(t, "shipped fix", r.finished[0].Summary)

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "prompt s-1 "), "finished turn must not be nudged")
		assert.NotContains(t, said, wantNudge)
	})
}

// Scenario (issue #2057): once session/prompt has been sent, a backgrounded run_command that stays silent longer than
// agyStartupDeadline is followed to completion without triggering the gap 3 startup timeout or the gap 9 deferral
// nudge.
func TestAnAgyBackgroundCommandOutlivesStartupDeadline(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "worker-background-command", "FAKE_AGY_PROMPT_DELAY=700ms")
	g.rt.startupDeadline = 300 * time.Millisecond

	r := g.run(g.dispatch(""))

	assert.Equal(t, []string{"shim s-1"}, r.started)
	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
	assert.Equal(t, "BG_DONE_MARKER", r.finished[0].Summary)

	said := g.said()
	assert.Equal(t, 1, strings.Count(said, "prompt s-1 "), "backgrounded command must not be nudged")
	assert.NotContains(t, said, agy.DeferredStatusNudgePrompt)
}

// Scenario (issue #2056): a native agy worker calls a Hypomnema MCP tool that returns an image content block (such as
// agent_browser_screenshot without save_to, device_screen without save_to, or a messaging media tool). agy spawns the
// stdio MCP server passed in session/new (`<node> mcp --dir <bridge>`) and reads the MCP image block directly.
func TestAnAgyWorkerReceivesMCPToolResultImage(t *testing.T) {
	t.Parallel()

	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := range 2 {
		for x := range 2 {
			img.SetRGBA(x, y, color.RGBA{G: 200, A: 255})
		}
	}

	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	wantB64 := base64.StdEncoding.EncodeToString(buf.Bytes())

	var (
		mu         sync.Mutex
		calledTool string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + agenttool.PathTools:
			_, _ = w.Write([]byte(`{"data":[{"name":"agent_browser_screenshot","description":"Take screenshot.",` +
				`"inputSchema":{"type":"object"}}]}`))
		case "GET " + agenttool.PathDeviceTools:
			_, _ = w.Write([]byte(`{"data":[]}`))
		case "POST " + agenttool.PathToolsCall:
			var call agenttool.BrowserCall
			_ = json.NewDecoder(r.Body).Decode(&call)

			mu.Lock()
			calledTool = call.Tool
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": "captured screen"},
					{"type": "image", "data": wantB64, "mimeType": "image/png"},
				},
				"isError": false,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	resultPath := filepath.Join(t.TempDir(), "mcp-result.json")
	g := newAgyRig(t, "worker-mcp-image",
		"FAKE_AGY_MCP_TOOL=agent_browser_screenshot",
		"FAKE_AGY_MCP_RESULT="+resultPath,
	)
	g.sup.URL = srv.URL

	d := g.dispatch("")
	d.Offer.AgentKey = "test-agent-key"

	r := g.run(d)

	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
	assert.Equal(t, "saw tool image", r.finished[0].Summary)

	mu.Lock()
	gotTool := calledTool
	mu.Unlock()
	assert.Equal(t, "agent_browser_screenshot", gotTool)

	raw, err := os.ReadFile(resultPath) //nolint:gosec // test output file
	require.NoError(t, err)

	var content []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Data     string `json:"data"`
		MimeType string `json:"mimeType"`
	}
	require.NoError(t, json.Unmarshal(raw, &content))
	require.Len(t, content, 2, "expected text and image blocks from stdio MCP server, got %s", string(raw))
	assert.Equal(t, "text", content[0].Type)
	assert.Equal(t, "captured screen", content[0].Text)
	assert.Equal(t, "image", content[1].Type)
	assert.Equal(t, "image/png", content[1].MimeType)
	assert.Equal(t, wantB64, content[1].Data)
}

// Scenario (From: Orca 97b8a7b3318, chat-worker-not-found-continue.ts:38-100): when a native agy worker hits
// agy's transient mid-turn "⚠ NOT_FOUND (code 404): Requested entity was not found." warning, it auto-continues
// once on the same session, caps at 1 retry so it never loops, ignores other 404 wording, and respects user stop /
// context cancellation.
func TestAnAgyWorkerAutoContinuesOnceOnNotFound(t *testing.T) {
	t.Parallel()

	wantContinueLine := fmt.Sprintf("prompt s-1 %q\n", agy.NotFoundContinuePrompt)

	t.Run("recovers on single mid-turn continue", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-not-found-then-finish")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class, r.finished[0].Summary)
		assert.Equal(t, "finished after not-found continue", r.finished[0].Summary)

		said := g.said()
		assert.Equal(t, 2, strings.Count(said, "prompt s-1 "))
		assert.Equal(t, 1, strings.Count(said, wantContinueLine))
	})

	t.Run("capped at one retry so it never loops", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-not-found-always")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Equal(t, "worker_error", r.finished[0].Class)
		assert.Contains(t, r.finished[0].Summary, "NOT_FOUND (code 404)")

		said := g.said()
		assert.Equal(t, 2, strings.Count(said, "prompt s-1 "), "initial prompt + 1 auto-continue cap")
		assert.Equal(t, 1, strings.Count(said, wantContinueLine))
	})

	t.Run("exact notice match only", func(t *testing.T) {
		t.Parallel()

		g := newAgyRig(t, "worker-not-found-other")
		r := g.run(g.dispatch(""))

		require.Len(t, r.finished, 1)
		assert.Equal(t, "worker_error", r.finished[0].Class)

		said := g.said()
		assert.Equal(t, 1, strings.Count(said, "prompt s-1 "), "non-exact 404 warning must not auto-continue")
		assert.NotContains(t, said, agy.NotFoundContinuePrompt)
	})

	t.Run("respects user interrupt and context cancel", func(t *testing.T) {
		t.Parallel()

		rt := &ACPRuntime{}

		// Interrupted by user stop: turnEnded must end the turn without auto-continuing.
		stopped := &turn{
			rt:          rt,
			signsIn:     true,
			session:     "s-1",
			replyNotice: agy.NotFoundWarning,
			fault:       &nodeproto.AgyError{Kind: nodeproto.AgyErrFailed, Message: agy.NotFoundWarning},
		}
		_ = stopped.Interrupt()
		stopped.turnEnded(t.Context(), nil, json.RawMessage(`{"stopReason":"end_turn"}`))
		assert.True(t, stopped.Result().Done)
		assert.Zero(t, stopped.notFoundContinues)

		// Canceled context: turnEnded must end the turn without auto-continuing.
		canceled := &turn{
			rt:          rt,
			signsIn:     true,
			session:     "s-1",
			replyNotice: agy.NotFoundWarning,
			fault:       &nodeproto.AgyError{Kind: nodeproto.AgyErrFailed, Message: agy.NotFoundWarning},
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		canceled.turnEnded(ctx, nil, json.RawMessage(`{"stopReason":"end_turn"}`))
		assert.True(t, canceled.Result().Done)
		assert.Zero(t, canceled.notFoundContinues)
	})
}
