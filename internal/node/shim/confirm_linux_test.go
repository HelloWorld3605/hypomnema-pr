package shim

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
)

// The scenarios of the joint design for issues #1546 and #1548 (N3): a stop's exit record is confirmed only by
// proof, and a retried stop goes on past an unconfirmed one. The cgroups here are directories made by the test,
// with the kernel's file names; no real cgroup is read or written.

// Scenario: a stop found the shim unreachable and left an unconfirmed record. A retried stop does not take that
// record for an end: it goes on to kill the recorded shim's group.
func TestARetriedStopWithAnUnconfirmedRecordReachesKillRecorded(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	require.NoError(t, err)
	root, leader := startIdentityFixture(t, sleep, "30")
	dir := root.Name()
	waitForWorker(t, root)
	// The shim cannot be reached: its socket is gone.
	require.NoError(t, root.Remove(SocketFile))
	writeRecord(t, dir, Exit{Code: -1, Error: "an earlier stop", Unconfirmed: true})

	require.NoError(t, Stop(t.Context(), dir, "the worker was asked to stop"))

	requireProcessStopped(t, leader.Process.Pid)
	exit := readRecord(t, dir)
	assert.True(t, exit.Unconfirmed, "without a scope only a changed boot or no recorded PID confirms (strict rule)")
}

// Scenario: the shim's identity was recorded in another boot of the machine: every process of that boot is gone
// (proof (a)), and the stop is confirmed even without a scope.
func TestAStopAfterARebootIsConfirmed(t *testing.T) {
	t.Parallel()
	dir := shimTestDir(t)
	pid := exitedPID(t)
	writeIdentity(t, dir, processIdentity{
		PID: pid, Started: 100, Dir: dir, BootID: "another-boot", Group: int64(pid), Session: int64(pid),
	})
	writeRecord(t, dir, Exit{Code: -1, Error: "an earlier stop", Unconfirmed: true})

	require.NoError(t, Stop(t.Context(), dir, "the worker was asked to stop"))

	assert.False(t, readRecord(t, dir).Unconfirmed)
}

// Scenario: a worker that left its shim's session with setsid outlives the kill of the shim's group. Without a scope
// nothing proves it gone, so the record stays unconfirmed (the owner's strict rule, 2026-12-02).
func TestASetsidWorkerLeavesTheStopUnconfirmedWithoutAScope(t *testing.T) {
	t.Parallel()
	dir, _, child := startTestShim(t, "parent")
	require.NoError(t, os.Remove(filepath.Join(dir, SocketFile)))
	t.Cleanup(func() { _ = Kill(child) })

	require.NoError(t, StopWith(t.Context(), dir, "the worker was asked to stop", Scope{}))

	assert.True(t, readRecord(t, dir).Unconfirmed)
	requireProcessKeepsRunning(t, child)
}

// Scenario: the shim, its group and its session are gone; what the Dispatch's scope still holds decides (proof (b)).
func TestTheScopeDecidesAStopOnceTheShimsSessionIsGone(t *testing.T) {
	t.Parallel()
	const holder = 77
	for _, tc := range []struct {
		name string
		// scope fills the scope's directory; nil: the scope is gone.
		scope     func(t *testing.T, dir string)
		holder    int
		on        bool
		recorded  bool
		wrongName bool
		confirmed bool
	}{
		{name: "not populated", scope: populated(0), on: true, confirmed: true},
		{name: "not populated, the scope recorded by the shim", scope: populated(0), on: true, recorded: true,
			confirmed: true},
		{name: "gone", on: true, confirmed: true},
		{name: "only the adopted worker's holder is left", scope: holding(map[string]string{"": "77\n", "child": ""}),
			holder: holder, on: true, confirmed: true},
		{name: "a process in a delegated child cgroup", scope: holding(map[string]string{"": "77\n", "child": "4242\n"}),
			holder: holder, on: true},
		{name: "populated without a holder", scope: holding(map[string]string{"": "77\n"}), on: true},
		{name: "not populated on a node without scopes", scope: populated(0)},
		{name: "a scope of another Dispatch", scope: populated(0), on: true, wrongName: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := shimTestDir(t)
			pid := exitedPID(t)
			boot, err := bootID()
			require.NoError(t, err)
			name := filepath.Base(dir)
			if tc.wrongName {
				name = "dsp_other"
			}
			cgroup := filepath.Join(t.TempDir(), "user@1000.service", "hypomnema.slice", "hypomnema-workers.slice",
				"hypomnema-worker-"+name+".scope")
			if tc.scope != nil {
				require.NoError(t, os.MkdirAll(cgroup, 0o700))
				tc.scope(t, cgroup)
			}
			identity := processIdentity{
				PID: pid, Started: 1, Dir: dir, BootID: boot, Group: int64(pid), Session: int64(pid),
			}
			scope := Scope{On: tc.on, Dir: cgroup, Holder: tc.holder}
			if tc.recorded {
				identity.Cgroup, scope.Dir = cgroup, ""
			}
			writeIdentity(t, dir, identity)
			writeRecord(t, dir, Exit{Code: -1, Error: "an earlier stop", Unconfirmed: true})

			require.NoError(t, StopWith(t.Context(), dir, "the worker was asked to stop", scope))

			exit := readRecord(t, dir)
			assert.Equal(t, !tc.confirmed, exit.Unconfirmed)
			if tc.confirmed {
				assert.Contains(t, exit.Error, "the worker was asked to stop", "the confirmed record replaced the earlier one")
			}
		})
	}
}

func populated(n int) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cgroup.events"),
			[]byte("populated "+strconv.Itoa(n)+"\nfrozen 0\n"), 0o600))
	}
}

// holding makes a populated scope whose cgroups, by path under it, hold these cgroup.procs.
func holding(procs map[string]string) func(*testing.T, string) {
	return func(t *testing.T, dir string) {
		t.Helper()
		populated(1)(t, dir)
		for sub, list := range procs {
			cgroup := filepath.Join(dir, sub)
			require.NoError(t, os.MkdirAll(cgroup, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(cgroup, "cgroup.procs"), []byte(list), 0o600))
			if sub != "" {
				populated(1)(t, cgroup)
			}
		}
	}
}

// exitedPID is the pid of a process that has exited and was reaped.
func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "true")
	require.NoError(t, cmd.Run())
	return cmd.Process.Pid
}

func waitForWorker(t *testing.T, root *os.Root) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, worker := root.Stat(workerIdentityFile)
		_, socket := root.Stat(SocketFile)
		return worker == nil && socket == nil
	}, 5*time.Second, 10*time.Millisecond)
}

func writeIdentity(t *testing.T, dir string, identity processIdentity) {
	t.Helper()
	raw, err := json.Marshal(identity)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, identityFile), raw, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, PIDFile), []byte(strconv.Itoa(identity.PID)), 0o600))
}

func writeRecord(t *testing.T, dir string, exit Exit) {
	t.Helper()
	raw, err := json.Marshal(exit)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ExitFile), raw, 0o600))
}

func readRecord(t *testing.T, dir string) Exit {
	t.Helper()
	exit, found, err := ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	return exit
}

// Scenario (N3 (b) and N4, on a real scope): a shim started in its Dispatch's own scope records it. Its worker started
// a process in a session of its own, which the kill of the shim's group leaves alive in the scope: the stop stays
// unconfirmed. Once the scope is killed with cgroup.kill, the stop finds it empty and is confirmed. It runs only when
// HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: the shim runs in a transient unit of the user's systemd, the test's own.
func TestARealScopeConfirmsAStopOnceItIsEmpty(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}
	limit := memlimit.Probe(t.Context())
	require.True(t, limit.On(), limit.Reason)

	dir := shimTestDir(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	spec := Spec{Argv: []string{exe, "shim-test-worker", "lasting-parent"}, Dir: dir, Env: os.Environ(), MemoryScope: true}
	require.NoError(t, WriteSpec(dir, spec))
	_, err = Start(exe, dir, limit.Scope(filepath.Base(dir), 0)...)
	require.NoError(t, err)
	t.Cleanup(func() {
		if scope, err := limit.ScopeDir(t.Context(), filepath.Base(dir)); err == nil {
			_ = memlimit.KillScope(scope)
		}
	})

	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	var child int
	require.Eventually(t, func() bool {
		raw, err := root.ReadFile("child.pid")
		if err != nil {
			return false
		}
		child, err = strconv.Atoi(string(raw))
		return err == nil
	}, 10*time.Second, 20*time.Millisecond)

	scope, err := limit.ScopeDir(t.Context(), filepath.Base(dir))
	require.NoError(t, err)
	identity, err := recordedIdentity(dir)
	require.NoError(t, err)
	assert.Equal(t, scope, identity.Cgroup, "the shim records its own scope")

	require.NoError(t, root.Remove(SocketFile))
	require.NoError(t, StopWith(t.Context(), dir, "the worker was asked to stop", Scope{On: true}))
	assert.True(t, readRecord(t, dir).Unconfirmed, "a process left its shim's session but not its scope")
	requireProcessKeepsRunning(t, child)

	require.NoError(t, memlimit.KillScope(scope))
	require.NoError(t, StopWith(t.Context(), dir, "the worker was asked to stop", Scope{On: true}))

	assert.False(t, readRecord(t, dir).Unconfirmed)
	requireProcessStopped(t, child)
}
