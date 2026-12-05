package e2e

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/node/acp"
	"github.com/kl3inIT/hypomnema/internal/node/agy"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "shim" && os.Args[2] == "--dir" {
		if err := shim.Main(context.Background(), os.Args[3]); err != nil {
			os.Exit(2)
		}

		os.Exit(0)
	}

	os.Exit(m.Run())
}

var fakeAgyBinary = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "e2e-fakeagy-")
	if err != nil {
		return "", err
	}

	path := filepath.Join(dir, "agy")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}

	//nolint:gosec // The test's own scripted agy.
	out, err := exec.CommandContext(context.Background(), "go", "build", "-o", path,
		"../node/agy/testdata/fakeagy").CombinedOutput()
	if err != nil {
		return "", &fakeAgyBuildError{err: err, out: string(out)}
	}

	return path, nil
})

type fakeAgyBuildError struct {
	err error
	out string
}

func (e *fakeAgyBuildError) Error() string {
	return "building fakeagy: " + e.err.Error() + ": " + e.out
}

// agySupervisorRunner adapts runner.Supervisor + acp.ACPRuntime to daemon.Runner, mirroring internal/node/runners.go.
// Embedding *runner.Supervisor promotes optional capability methods (such as WorkingInBackground) directly to daemon.
type agySupervisorRunner struct {
	*runner.Supervisor

	rt *acp.ACPRuntime
}

var _ daemon.Runner = agySupervisorRunner{}

func (r agySupervisorRunner) Start(ctx context.Context, d statedb.Dispatch, rep daemon.Reporter) error {
	return r.Supervisor.Start(ctx, r.rt, d, rep)
}

func (r agySupervisorRunner) Adopt(ctx context.Context, d statedb.Dispatch, rep daemon.Reporter) error {
	return r.Supervisor.Adopt(ctx, r.rt, d, rep)
}

func (agySupervisorRunner) ItemsAcked(nodeproto.ItemsAck) {}

// agyE2EWorld wires a real control plane (orchestration + nodeapi over WebSocket, with a simulated clock) to a real
// node daemon + Supervisor + ACPRuntime running the scripted fakeagy binary.
type agyE2EWorld struct {
	t     *testing.T
	svc   *orchestration.Service
	clock *shiftClock
	log   string
	home  string
	stop  func()
}

func newAgyE2EWorld(t *testing.T, mode string, env ...string) *agyE2EWorld {
	t.Helper()

	fakeBin, err := fakeAgyBinary()
	require.NoError(t, err)

	exe, err := os.Executable()
	require.NoError(t, err)

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	logger := slog.New(slog.DiscardHandler)
	clock := &shiftClock{}
	svc := orchestration.New(db, clock, platform.NewID)

	mux := http.NewServeMux()
	api := nodeapi.New(svc, logger)
	api.WithAgyCredentials(func(context.Context, string) (nodeproto.AgyCredentials, error) {
		return nodeproto.AgyCredentials{
			AccessToken: "ya29.worker", RefreshToken: "1//refresh", Expiry: clock.Now().Add(time.Hour),
		}, nil
	})
	api.Register(mux)

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	n, token, err := svc.AddNode(t.Context(), "agy-worker-node", 2)
	require.NoError(t, err)

	_, err = svc.Profiles().ApplyProvider(t.Context(), "",
		"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n")
	require.NoError(t, err)
	_, _, err = svc.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: gemini-4-neon-high}\n")
	require.NoError(t, err)
	_, err = svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
		Runtime: "antigravity", ExternalID: "g-bg", Email: "worker@example.com",
	}, func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)

	home, err := os.MkdirTemp("", "hy-") //nolint:usetesting // Keep Unix socket paths below sun_path limit.
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(home)) })

	wtRoot := filepath.Join(t.TempDir(), "wt")
	logPath := filepath.Join(t.TempDir(), "agy.log")

	sup := &runner.Supervisor{Home: home, Exe: exe, Logger: logger}
	rt := &acp.ACPRuntime{
		Home:  home,
		Exe:   exe,
		Paths: map[string]string{"agy": fakeBin},
		URL:   srv.URL,
		Env:   append([]string{"FAKE_AGY_MODE=" + mode, "FAKE_AGY_LOG=" + logPath}, env...),
		Now:   clock.Now,
	}

	state, err := statedb.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)

	d := daemon.New(daemon.Config{
		URL:          srv.URL,
		Token:        token,
		WorktreeRoot: wtRoot,
		Version:      "test",
		Runtimes:     []nodeproto.RuntimeInfo{{Runtime: "agy", Path: fakeBin, Version: "1.5.24"}},
		LeaseEvery:   50 * time.Millisecond,
	}, state, agySupervisorRunner{Supervisor: sup, rt: rt}, logger)

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)

	go func() { done <- d.Run(ctx) }()

	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()

		if err := <-done; err != nil {
			t.Errorf("the node ended with: %v", err)
		}

		stopWorkers(t, home)
		assert.NoError(t, state.Close())
	}
	t.Cleanup(stop) // Registered after the home's removal, so it runs before it.

	require.Eventually(t, func() bool { return api.Online(n.ID) }, 10*time.Second, 20*time.Millisecond)

	return &agyE2EWorld{t: t, svc: svc, clock: clock, log: logPath, home: home, stop: stop}
}

// stopWorkers stops the worker of each Dispatch under the node's home. A daemon that ends leaves its workers running
// for the next one to adopt; a test has no next daemon, so a worker it did not see to its end (one still waiting on
// its gate when the test stopped) is stopped through its shim, which kills it and records its exit, before the home
// is removed (issue #2085; shim.Stop, as internal/node/claude/background_integration_test.go:131 ends its worker).
func stopWorkers(t *testing.T, home string) {
	t.Helper()

	entries, err := os.ReadDir(filepath.Join(home, "run"))
	if errors.Is(err, os.ErrNotExist) {
		return
	}

	require.NoError(t, err)

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}

		dir := filepath.Join(home, "run", e.Name())
		assert.NoError(t, shim.Stop(context.WithoutCancel(t.Context()), dir, "the test ended"), "stopping %s", dir)
	}
}

func (w *agyE2EWorld) startTask() (orchestration.Task, string) {
	w.t.Helper()

	run, err := w.svc.CreateRun(w.t.Context(), orchestration.NewRun{
		Objective: "run background command", CreatedBy: "owner",
	})
	require.NoError(w.t, err)
	tasks, err := w.svc.CreateTasks(w.t.Context(), run.ID, []orchestration.NewTask{{
		Ref: "bg", Profile: "implementer", Spec: "run the build and report",
	}})
	require.NoError(w.t, err)

	var dspID string

	require.Eventually(w.t, func() bool {
		s, err := w.svc.Schedule(w.t.Context())
		if err != nil || len(s.Created) == 0 {
			return false
		}

		dspID = s.Created[0]

		return true
	}, 15*time.Second, 25*time.Millisecond, "agy task is scheduled")

	require.Eventually(w.t, func() bool {
		d, err := w.svc.GetDispatch(w.t.Context(), dspID)
		return err == nil && d.Status == orchestration.DispatchRunning
	}, 15*time.Second, 25*time.Millisecond, "agy worker reaches DispatchRunning")

	return tasks[0], dspID
}

func (w *agyE2EWorld) said() string {
	w.t.Helper()

	raw, err := os.ReadFile(w.log)
	if err != nil {
		return ""
	}

	return string(raw)
}

// Scenario (issue #2057): agy 1.5.10+ keeps session/prompt open while a non-daemon run_command runs in the background
// (Orca antigravity-dialect.ts:253-254). While the command runs silently past StallAfter (15 min on a simulated clock),
// the node's heartbeat carries BackgroundWork so the control plane refreshes progress_at and never escalates
// EscalationStalled; once the command finishes and the worker calls finish, the Task succeeds with no gap 9 nudge.
// A turn that emits only the same background notice with no command still receives the gap 9 nudge.
func TestAnAgyBackgroundCommandSurvivesStallWindowWithoutNudgeOrEscalation(t *testing.T) {
	t.Parallel()

	t.Run("backgrounded run_command outlives stall window and succeeds", func(t *testing.T) {
		t.Parallel()

		gate := filepath.Join(t.TempDir(), "bg.done")
		w := newAgyE2EWorld(t, "worker-background-command", "FAKE_AGY_GATE="+gate)

		task, dspID := w.startTask()

		require.Eventually(t, func() bool {
			return strings.Contains(w.said(), "background-started s-1")
		}, 10*time.Second, 20*time.Millisecond, "fakeagy started the backgrounded run_command")

		// Advance the control plane's simulated clock past StallAfter in 1-minute steps, waiting for a real
		// daemon ReportHeartbeat on each step before calling Reap.
		steps := int(orchestration.StallAfter/time.Minute) + 5
		for range steps {
			before, err := w.svc.GetDispatch(t.Context(), dspID)
			require.NoError(t, err)
			require.NotNil(t, before.LeaseExpiresAt)
			prevLease := *before.LeaseExpiresAt

			w.clock.advance(time.Minute)

			require.Eventually(t, func() bool {
				cur, err := w.svc.GetDispatch(t.Context(), dspID)
				return err == nil && cur.LeaseExpiresAt != nil && cur.LeaseExpiresAt.After(prevLease)
			}, 10*time.Second, 15*time.Millisecond, "daemon renewed lease after clock step")

			reaped, err := w.svc.Reap(t.Context())
			require.NoError(t, err)
			require.Empty(t, reaped.Escalations, "backgrounded run_command must not trigger EscalationStalled")
		}

		// Release the backgrounded command so agy emits tool_call_update completed + finish + end_turn.
		require.NoError(t, os.WriteFile(gate, []byte("done"), 0o600))

		require.Eventually(t, func() bool {
			got, err := w.svc.GetTask(t.Context(), task.ID)
			return err == nil && got.Status == orchestration.TaskSucceeded
		}, 15*time.Second, 25*time.Millisecond, "Task succeeds once backgrounded command finishes")

		gotTask, err := w.svc.GetTask(t.Context(), task.ID)
		require.NoError(t, err)
		assert.Equal(t, "BG_DONE_MARKER", gotTask.Result)

		gotDsp, err := w.svc.GetDispatch(t.Context(), dspID)
		require.NoError(t, err)
		assert.Equal(t, orchestration.DispatchSucceeded, gotDsp.Status)
		assert.Nil(t, gotDsp.StalledAt)

		said := w.said()
		assert.Equal(t, 1, strings.Count(said, "prompt s-1 "), "backgrounded command must not be nudged")
		assert.NotContains(t, said, agy.DeferredStatusNudgePrompt)
	})

	t.Run("background notice without command still gets gap 9 nudge", func(t *testing.T) {
		t.Parallel()

		w := newAgyE2EWorld(t, "worker-background-notice-only")
		task, _ := w.startTask()

		require.Eventually(t, func() bool {
			got, err := w.svc.GetTask(t.Context(), task.ID)
			return err == nil && got.Status == orchestration.TaskSucceeded
		}, 15*time.Second, 25*time.Millisecond, "status-only turn finishes after gap 9 nudge")

		gotTask, err := w.svc.GetTask(t.Context(), task.ID)
		require.NoError(t, err)
		assert.Equal(t, "finished after nudge", gotTask.Result)

		said := w.said()
		assert.Equal(t, 2, strings.Count(said, "prompt s-1 "), "initial prompt plus one gap 9 nudge")
		assert.Contains(t, said, agy.DeferredStatusNudgePrompt)
	})
}

// Scenario (issue #2085): a test that stops before it releases the backgrounded command still ends its worker. The
// world's cleanup stops the shim and the fake agy it runs before it removes the node's home, so neither outlives the
// subtest.
//
// Not parallel: the subtest must end, and its cleanup run, before the test looks for the processes.
func TestAnAgyWorldEndsItsWorkerWhenTheTestStopsBeforeTheGate(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "agy.pid")

	var shimPID int

	t.Run("stops before the gate", func(t *testing.T) {
		gate := filepath.Join(t.TempDir(), "never")
		w := newAgyE2EWorld(t, "worker-background-command", "FAKE_AGY_GATE="+gate, "FAKE_AGY_PID="+pidFile)

		_, dspID := w.startTask()

		require.Eventually(t, func() bool {
			return strings.Contains(w.said(), "background-started s-1")
		}, 10*time.Second, 20*time.Millisecond, "fakeagy started the backgrounded run_command")

		pid, err := shim.PID(filepath.Join(w.home, "run", dspID))
		require.NoError(t, err)
		require.True(t, shim.Alive(pid), "the shim runs before cleanup")

		shimPID = pid
	})

	raw, err := os.ReadFile(pidFile) //nolint:gosec // the test's own temporary file
	require.NoError(t, err)
	agyPID, err := strconv.Atoi(string(raw))
	require.NoError(t, err)

	assert.Eventually(t, func() bool { return !shim.Alive(agyPID) }, 5*time.Second, 20*time.Millisecond,
		"fake agy is still alive after subtest cleanup")
	assert.Eventually(t, func() bool { return !shim.Alive(shimPID) }, 5*time.Second, 20*time.Millisecond,
		"the shim is still alive after subtest cleanup")

	// Do not leave them to the next test when the assertion above failed.
	_ = shim.Kill(shimPID)
}
