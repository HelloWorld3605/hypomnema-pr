package acp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/agy"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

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
	assert.Nil(t, r.finished[0].Usage, "agy reports no tokens")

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
