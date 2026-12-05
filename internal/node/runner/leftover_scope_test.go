//go:build linux

package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The scenarios of issue #1705's PR 2 (D2a, D2c and the stop record): what is left in a Dispatch's verified scope
// after its worker's end is confirmed is killed without holding the end's report back; a start that fails after its
// shim launched is rolled back in its scope unless a release or the daemon's shutdown canceled it; and the kill keeps
// its proof in the run directory's stopped.json, which a later cleanup reads. The scopes are the test's directories
// (fakeScopes); the one real scope is the test's own, started with systemd-run only when HYPOMNEMA_TEST_SYSTEMD_SCOPE
// is set.

// What the test binary plays when these are set: a shim that died and left a process in its session
// (sessionHelperEnv: "group" puts that process in a group of its own), or a shim that records its identity in the
// scope named by mutedShimEnv, claims its launch, leaves a process in its group and never listens.
const (
	sessionHelperEnv = "HYPOMNEMA_RUNNER_SESSION_HELPER"
	mutedShimEnv     = "HYPOMNEMA_RUNNER_MUTED_SHIM_SCOPE"
)

func init() {
	if mode := os.Getenv(sessionHelperEnv); mode != "" {
		os.Exit(sessionHelper(mode))
	}

	if scope := os.Getenv(mutedShimEnv); scope != "" && len(os.Args) == 4 && os.Args[1] == "shim" {
		os.Exit(mutedShim(os.Args[3], scope))
	}
}

// sessionHelper starts a process that outlives it in its session, says its pid, and exits once its input ends.
func sessionHelper(mode string) int {
	child := exec.Command("sleep", "60") //nolint:noctx // it must outlive this process
	if mode == "group" {
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}

	if child.Start() != nil {
		return 2
	}

	fmt.Println(child.Process.Pid)
	_, _ = io.Copy(io.Discard, os.Stdin)

	return 0
}

// mutedShim plays a shim started in the Dispatch's scope that records its identity, as recordPID does, with that
// scope, claims its launch, and then never opens its socket, with a process of its worker left in its group.
func mutedShim(dir, scope string) int {
	left := exec.Command("sleep", "60") //nolint:noctx // the worker's process left in the shim's group
	if left.Start() != nil {
		return 2
	}

	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return 2
	}

	pid := os.Getpid()
	session, err := unix.Getsid(pid)
	if err != nil {
		return 2
	}

	identity, err := json.Marshal(map[string]any{
		"PID": pid, "Started": startTicks(pid), "Dir": dir, "BootID": strings.TrimSpace(string(boot)),
		"Group": syscall.Getpgrp(), "Session": session, "Cgroup": scope,
	})
	if err != nil {
		return 2
	}

	// The run directory is the one the shim was started with, as the real shim's.
	files := []struct {
		name string
		raw  []byte
	}{
		{"leftover.pid", []byte(strconv.Itoa(left.Process.Pid))},
		{"shim.identity", identity},
		{shim.PIDFile, []byte(strconv.Itoa(pid))},
	}
	for _, f := range files {
		if os.WriteFile(filepath.Join(dir, f.name), f.raw, 0o600) != nil { //nolint:gosec // the shim's run directory
			return 2
		}
	}

	claimed := os.Rename(filepath.Join(dir, shim.LaunchingFile), //nolint:gosec // the shim's run directory
		filepath.Join(dir, shim.ClaimedFile))
	if claimed != nil || os.WriteFile(filepath.Join(dir, "spawned"), nil, 0o600) != nil { //nolint:gosec // as above
		return 2
	}

	time.Sleep(time.Minute)

	return 0
}

// startTicks is a process's start time in clock ticks since boot (proc(5), /proc/<pid>/stat field 22); 0 when gone.
func startTicks(pid int) int64 {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0
	}

	stat := string(raw)
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	if len(fields) < 20 {
		return 0
	}

	ticks, _ := strconv.ParseInt(fields[19], 10, 64)

	return ticks
}

// deadShim records in dir the identity of a shim, its group's and session's leader, that died and left a process
// in its session, in its group ("same") or in a group of its own ("group"); it returns the shim's pid and that
// process's.
func deadShim(t *testing.T, dir, mode string) (int, int) {
	t.Helper()

	helper := exec.Command(os.Args[0]) //nolint:noctx,gosec // the test binary, which exits below
	helper.Env = append(os.Environ(), sessionHelperEnv+"="+mode)
	helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, err := helper.StdinPipe()
	require.NoError(t, err)
	stdout, err := helper.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, helper.Start())
	helperReaped := false
	t.Cleanup(func() {
		if !helperReaped {
			_ = helper.Process.Kill()
			_ = helper.Wait()
		}
	})

	helperReaped = true
	line := readLineBounded(t, bufio.NewReader(stdout), helper, 10*time.Second, "session helper pid")
	helperReaped = false
	left, err := strconv.Atoi(strings.TrimSpace(line))
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(left, syscall.SIGKILL) })

	pid := helper.Process.Pid
	boot, err := shim.BootID()
	require.NoError(t, err)
	identity, err := json.Marshal(map[string]any{
		"PID": pid, "Started": startTicks(pid), "Dir": dir, "BootID": boot, "Group": pid, "Session": pid,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "shim.identity"), identity, 0o600))
	pidFile := []byte(strconv.Itoa(pid))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.PIDFile), pidFile, 0o600))

	require.NoError(t, stdin.Close())
	helperReaped = true
	require.NoError(t, waitCmd(t, helper, 10*time.Second, "session helper to exit"))
	require.True(t, lives(left), "the shim's process outlives it")

	return pid, left
}

// reaped says a process is gone, not even a zombie left in its group.
func reaped(pid int) bool {
	_, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid)))

	return errors.Is(err, os.ErrNotExist)
}

// proofIn is the proof the run directory's stop record says, read without failing the test: empty when there is
// none yet, as the record is written first when the kill starts and again once the scope is seen empty.
func proofIn(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "stopped.json")) //nolint:gosec // the test's own run directory
	if err != nil {
		return ""
	}

	var record struct {
		Proof string `json:"proof"`
	}
	if json.Unmarshal(raw, &record) != nil {
		return ""
	}

	return record.Proof
}

// recordIn is the run directory's stop record, as JSON.
func recordIn(t *testing.T, dir string) map[string]any {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(dir, "stopped.json")) //nolint:gosec // the test's own run directory
	require.NoError(t, err)

	var record map[string]any
	require.NoError(t, json.Unmarshal(raw, &record))

	return record
}

// ended is a worker whose shim died in dir and whose end is confirmed, followed by a Supervisor of its own.
type ended struct {
	sup    *Supervisor
	dir    string
	scopes *fakeScopes
	left   int
	r      *reporter
}

// endedWorker sets up a Dispatch whose shim died and left a process (mode as for deadShim), with a confirmed exit
// record; adopted makes it a worker an earlier daemon started, whose scope a recorded holder keeps.
func endedWorker(t *testing.T, mode string, adopted bool, scopes *fakeScopes) *ended {
	t.Helper()

	sup := newTestSupervisor(t, &Supervisor{Home: t.TempDir(), scopes: scopes})
	dir := sup.dir("dsp_1")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o700))
	_, left := deadShim(t, dir, mode)
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":0}`), 0o600))

	if adopted {
		holder, err := memlimit.StartHolder(dir)
		require.NoError(t, err)
		t.Cleanup(func() { _ = syscall.Kill(holder.PID, syscall.SIGKILL) })
		scopes.holder, scopes.heldWhileRecorded = holder.PID, true
	}

	return &ended{sup: sup, dir: dir, scopes: scopes, left: left, r: newReporter()}
}

// follow has the Supervisor follow the worker until its end is reported and its reader has returned. The reader
// starts the kill of what the end left in a scope as it returns (emptyAfterEnd), so only after it may a test wait for
// that kill (ending): a WaitGroup's Add from zero must happen before its Wait, which the race detector checks.
func (e *ended) follow(t *testing.T, adopted bool) {
	t.Helper()

	pid, err := shim.PID(e.dir)
	require.NoError(t, err)
	e.sup.watch(t.Context(), &Worker{
		id: "dsp_1", dir: e.dir, socketDir: e.dir, pid: pid, r: e.r, turn: &fakeTurn{}, started: true, adopted: adopted,
	})
	e.r.wait(t)
	waitGroup(t, &e.sup.tails, 20*time.Second, "worker reader to exit")
}

// Scenario (issue #1705, D2a and the new checks of the design's last diff): a worker's end is confirmed while a
// process of its is left in the Dispatch's verified scope: the scope named for it, or, for a worker an earlier
// daemon started, the scope its holder is in, which the end leaves to the cleanup. The end is reported without
// waiting for the cleanup (the owner's I1, t3code agentScope.ts:371-388); then the scope is killed, the holder with
// it, and the kill keeps its proof. A later cleanup, with no holder left, takes the stop as proven from that record
// and the gone shim, group and session, and removes the Dispatch's temp directory; a dry run before it removes and
// writes nothing.
func TestAnEndKillsWhatIsLeftInTheVerifiedScope(t *testing.T) {
	t.Parallel()

	for _, adopted := range []bool{false, true} {
		t.Run("adopted="+strconv.FormatBool(adopted), func(t *testing.T) {
			t.Parallel()

			scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
			e := endedWorker(t, "same", adopted, scopes)
			holding := make(chan struct{})
			var holdOnce sync.Once
			releaseHolding := func() { holdOnce.Do(func() { close(holding) }) }
			t.Cleanup(releaseHolding)
			scopes.before = func() {
				<-holding
				_ = syscall.Kill(e.left, syscall.SIGKILL)
			}

			e.follow(t, adopted)
			releaseHolding()

			require.Eventually(t, func() bool {
				return proofIn(e.dir) == "scope-emptied" && reaped(e.left)
			}, 10*time.Second, 20*time.Millisecond, "the scope is killed and its proof kept")
			assert.Equal(t, 1, scopes.killed())
			assert.Equal(t, 1, e.r.exited, "one end, reported before the kill")
			record := recordIn(t, e.dir)
			assert.Equal(t, "scope-emptied", record["proof"])
			boot, err := shim.BootID()
			require.NoError(t, err)
			assert.Equal(t, boot, record["boot_id"])

			dry := diskguard.WithDryRun(t.Context())
			require.NoError(t, e.sup.CleanTemp(dry, "dsp_1"))
			assert.DirExists(t, filepath.Join(e.dir, "tmp"), "a dry run removes nothing")

			assert.True(t, e.sup.Stopped("dsp_1", false), "worktree removal and the pnpm prune are not blocked")
			require.NoError(t, e.sup.CleanTemp(t.Context(), "dsp_1"))
			assert.NoDirExists(t, filepath.Join(e.dir, "tmp"))
			if adopted {
				// The fake kill spares the holder, which a real cgroup.kill takes: the cleanup stops what is left of it
				// (issue #1705, I4).
				assert.NoFileExists(t, filepath.Join(e.dir, "scope-holder.json"), "the holder is stopped")
				assert.Eventually(t, func() bool { return !lives(scopes.holder) }, 5*time.Second, 10*time.Millisecond)
			}
		})
	}
}

// Scenario (issue #1705, the design's last diff): the scope is killed and found empty, so its proof is kept, but a
// process of the shim's session lives on in another group, outside the scope's reach. The cleanup keeps the
// Dispatch's temp directory and says why.
func TestAStopRecordWithALiveSessionMemberKeepsTheTemp(t *testing.T) {
	t.Parallel()

	e := endedWorker(t, "group", true, &fakeScopes{dir: fakeScope(t, "dsp_1", true)})
	e.follow(t, true)

	require.Eventually(t, func() bool { return proofIn(e.dir) == "scope-emptied" }, 10*time.Second,
		20*time.Millisecond)
	require.True(t, lives(e.left))

	assert.False(t, e.sup.Stopped("dsp_1", false))
	err := e.sup.CleanTemp(t.Context(), "dsp_1")
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	require.ErrorIs(t, err, diskguard.ErrInUse)
	assert.Contains(t, err.Error(), "session")
	assert.DirExists(t, filepath.Join(e.dir, "tmp"))
}

// Scenario (issue #1705, the design's last diff): the kill is written but the scope stays populated past the wait:
// no proof is recorded, only that the scope was killed, and the next cleanup keeps the Dispatch's temp directory.
func TestAScopeStillPopulatedAfterTheKillRecordsNoProof(t *testing.T) {
	t.Parallel()

	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), stays: true}
	e := endedWorker(t, "same", false, scopes)
	e.follow(t, false)

	require.Eventually(t, func() bool { return scopes.killed() == 1 }, 10*time.Second, 20*time.Millisecond)
	assert.Never(t, func() bool { return proofIn(e.dir) != "scope-killed" }, 4*time.Second,
		50*time.Millisecond)

	assert.False(t, e.sup.Stopped("dsp_1", false))
	require.ErrorIs(t, e.sup.CleanTemp(t.Context(), "dsp_1"), diskguard.ErrStopUnproven)
	assert.DirExists(t, filepath.Join(e.dir, "tmp"))
}

// Scenario (issue #1705's P2 note; review round 1 of PR #1731): the record of a kill cannot be saved. The scope is not
// killed, since nothing would then tell a later cleanup that the kill ran, and no partial record is left.
func TestAKillWhoseRecordCannotBeSavedIsNotMade(t *testing.T) {
	t.Parallel()

	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
	e := endedWorker(t, "same", false, scopes)
	logs := &syncBuffer{}
	e.sup.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	require.NoError(t, os.Mkdir(filepath.Join(e.dir, "stopped.json"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(e.dir, "stopped.json", "keep"), nil, 0o600))
	e.follow(t, false)

	require.Eventually(t, func() bool { return strings.Contains(logs.String(), `"node.stop_record_failed"`) },
		10*time.Second, 20*time.Millisecond, "the node says the record could not be written: %s", logs.String())
	assert.Zero(t, scopes.killed())
	entries, err := os.ReadDir(e.dir)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.Contains(entry.Name(), "stopped.json") && entry.Name() != "stopped.json",
			"a partial record is left: %s", entry.Name())
	}
	assert.DirExists(t, filepath.Join(e.dir, "stopped.json"), "nothing replaced what was there")
}

// Scenario (review round 1 of PR #1731, P1-2): the scope's kill ran but its proof was never saved: a process outside
// the shim's group outlives the kill, or the node stops between the kill and the record. The next cleanup keeps the
// Dispatch's temp directory and says its stop is not proven, rather than take the shim's group being gone for proof.
func TestAKillWithoutItsProofKeepsTheTemp(t *testing.T) {
	t.Parallel()

	t.Run("a process outside the shim's group outlives the kill", func(t *testing.T) {
		t.Parallel()

		scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), stays: true}
		e := endedWorker(t, "group", false, scopes)
		e.follow(t, false)

		require.Eventually(t, func() bool { return scopes.killed() == 1 }, 10*time.Second, 20*time.Millisecond)
		require.True(t, lives(e.left))

		require.ErrorIs(t, e.sup.CleanTemp(t.Context(), "dsp_1"), diskguard.ErrStopUnproven)
		assert.DirExists(t, filepath.Join(e.dir, "tmp"))
	})

	t.Run("the node stops between the kill and its proof", func(t *testing.T) {
		t.Parallel()

		scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
		e := endedWorker(t, "same", false, scopes)
		killing, stopped := make(chan struct{}), make(chan struct{})
		scopes.before = func() {
			_ = syscall.Kill(e.left, syscall.SIGKILL)
			close(killing)
			<-stopped
		}
		t.Cleanup(func() { close(stopped) })
		e.follow(t, false)

		waitDone(t, killing, 10*time.Second, "scope kill to start")
		require.Eventually(t, func() bool { return reaped(e.left) }, 10*time.Second, 20*time.Millisecond)

		require.ErrorIs(t, e.sup.CleanTemp(t.Context(), "dsp_1"), diskguard.ErrStopUnproven)
		assert.DirExists(t, filepath.Join(e.dir, "tmp"))
	})
}

// Scenario (review round 1 of PR #1731, P1-1, the design's I2): a start is canceled by a release or by the daemon's
// shutdown after systemd opened its scope but before its shim claimed the launch. The launch is revoked, which
// confirms the worker never started, and that end is reported; no scope is killed for it.
func TestAStartCanceledBeforeItsShimClaimedKillsNoScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		cause error
	}{
		{name: "a release", cause: daemon.ErrReleased},
		{name: "a shutdown", cause: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newRig(t, "hang")
			scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
			g.sup.scopes = scopes
			dir := g.sup.dir("dsp_1")
			writeDelayedShim(t, g, dir)

			r := newReporter()
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			done := make(chan error, 1)
			go func() { done <- g.sup.Start(ctx, g.rt, g.dispatch(), r) }()
			require.Eventually(t, func() bool {
				_, err := os.Stat(filepath.Join(dir, "spawned"))
				return err == nil
			}, 10*time.Second, 10*time.Millisecond)
			cancel(tc.cause)

			require.NoError(t, waitErr(t, done, 30*time.Second, "Supervisor.Start to return"))
			r.wait(t)
			assert.Never(t, func() bool { return scopes.killed() > 0 }, time.Second, 20*time.Millisecond)
		})
	}
}

// Scenario (review round 2 of PR #1731, P1): a start fails by its own error, as its socket never opens, before its
// shim claimed the launch, and the daemon shuts down while the rollback looks the Dispatch's scope up. The rollback
// kills nothing, the revoked launch confirms the end, and that end kills no scope either: the shutdown came before any
// kill (I2).
func TestAShutdownDuringTheRollbacksLookupKillsNoScope(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	var once sync.Once
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), finding: func() {
		once.Do(func() { cancel(context.Canceled) })
	}}
	g.sup.scopes = scopes
	dir := g.sup.dir("dsp_1")
	writeDelayedShim(t, g, dir)

	r := newReporter()
	done := make(chan error, 1)
	go func() { done <- g.sup.Start(ctx, g.rt, g.dispatch(), r) }()
	require.NoError(t, waitErr(t, done, 30*time.Second, "Supervisor.Start to return"),
		"the start fails at its socket, after socketWait")
	r.wait(t)

	assert.Never(t, func() bool { return scopes.killed() > 0 }, time.Second, 20*time.Millisecond)
}

// Scenario (issue #1734, I2): Start has already returned normally, the worker exits with a confirmed record, and
// either Release or a daemon shutdown arrives while D2a is looking up the Dispatch's scope. Neither may kill the
// scope, even though ended already dropped the worker from jobs and watch detached tail's context.
func TestAReleaseOrShutdownAfterStartReturnedKillsNoScopeDuringD2aLookup(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		during    string
		wantKills int
	}{
		{name: "a release", during: "release", wantKills: 0},
		{name: "a shutdown", during: "shutdown", wantKills: 0},
		{name: "neither", during: "none", wantKills: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newRig(t, "hang")
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)

			var once sync.Once
			scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), finding: func() {
				once.Do(func() {
					switch tc.during {
					case "release":
						g.sup.Release("dsp_1")
					case "shutdown":
						cancel(context.Canceled)
					}
				})
			}}
			g.sup.scopes = scopes

			r := newReporter()
			require.NoError(t, g.sup.Start(ctx, g.rt, g.dispatch(), r))
			t.Cleanup(func() { g.sup.Release("dsp_1") })
			w := g.sup.get("dsp_1")
			require.NotNil(t, w)
			require.NoError(t, w.Send(t.Context(), []byte(`{"type":"result"}`), []byte(shim.CloseLine)))
			r.wait(t)
			waitGroup(t, &g.sup.tails, 20*time.Second, "worker reader to exit")
			waitGroup(t, &g.sup.ending, 20*time.Second, "D2a scope kill to finish")

			assert.Equal(t, tc.wantKills, scopes.killed())
		})
	}
}

// syncBuffer is a log's buffer the Supervisor's goroutines write while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// mutedStart starts a worker whose shim claims its launch in the Dispatch's scope and never listens; the start is
// canceled with cause once the shim has, unless cause is nil, and then fails at its socket's wait.
func mutedStart(t *testing.T, scopes *fakeScopes, cause error) (*rig, *endWatch, string) {
	t.Helper()

	g := newRig(t, "hang")
	g.sup.scopes = scopes
	wrapper := filepath.Join(g.sup.Home, "muted-shim")
	require.NoError(t, platform.WriteExecutable(wrapper, "#!/bin/sh\nexport "+mutedShimEnv+"="+scopes.dir+
		"\nexec \""+g.sup.Exe+"\" \"$@\"\n"))
	g.sup.Exe = wrapper
	dir := g.sup.dir("dsp_1")
	r := &endWatch{reporter: newReporter()}
	scopes.before = func() {
		if pid, err := shim.PID(dir); err == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
	t.Cleanup(func() {
		g.sup.Release("dsp_1")
		if pid, err := shim.PID(dir); err == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	done := make(chan error, 1)
	go func() { done <- g.sup.Start(ctx, g.rt, g.dispatch(), r) }()
	require.Eventually(t, func() bool {
		raw, err := os.ReadFile(filepath.Join(dir, "leftover.pid")) //nolint:gosec // the test's own run directory
		if err != nil {
			return false
		}
		_, err = os.Stat(filepath.Join(dir, "spawned"))
		left, _ := strconv.Atoi(string(raw))
		r.mu.Lock()
		r.pid = left
		r.mu.Unlock()
		return err == nil && left > 0
	}, 10*time.Second, 10*time.Millisecond)
	t.Cleanup(func() { _ = syscall.Kill(r.pid, syscall.SIGKILL) })

	if cause != nil {
		cancel(cause)
	}

	require.NoError(t, waitErr(t, done, 30*time.Second, "Supervisor.Start to return"),
		"the reader reports the start's end")

	return g, r, dir
}

// Scenario (issue #1705, D2c, check 2): a start fails after its shim launched in the Dispatch's scope, by its own
// error (the socket never opens) or by a stop the control plane asked, with a process of the worker left there. The
// start rolls back in that scope, as runc does a start that failed (process_linux.go:800-832 at 7403426c0f95): the
// scope's count of kills for memory is read first, as the kill may take the scope away, then the scope is killed, and
// only once it is empty is the end reported, from a confirmed record: start_failed, or the kill for memory read
// before the kill, or the stop.
func TestAFailedStartIsRolledBackInItsScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		cause error
		oom   string
		class string
	}{
		{name: "its own error", oom: "oom_kill 0\n", class: "start_failed"},
		{name: "its own error after a kill for memory", oom: "oom_kill 1\n", class: "worker_error"},
		{name: "a stop asked", cause: daemon.ErrStopAsked, oom: "oom_kill 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), collects: true}
			require.NoError(t, os.WriteFile(filepath.Join(scopes.dir, "memory.events"), []byte(tc.oom), 0o600))

			_, r, _ := mutedStart(t, scopes, tc.cause)
			r.wait(t)

			assert.Equal(t, 1, scopes.killed())
			assert.Equal(t, []bool{false}, r.alive, "the worker's process was killed before the end was reported")
			if tc.class == "" {
				assert.Equal(t, 1, r.stops())
				assert.Empty(t, r.finished)

				return
			}
			require.Len(t, r.finished, 1)
			assert.Equal(t, tc.class, r.finished[0].Class)
			if tc.class == "worker_error" {
				assert.Equal(t, "oom_killed", r.finished[0].Exit.Reason)
			}
		})
	}
}

// Scenario (issue #1705, I2, check 2 and the rule 8a): a start canceled by a release (the control plane took the
// Dispatch back, as a hello's release does) or by the daemon's shutdown kills no scope: neither is proof the worker
// may go. Its shim is stopped as before, and its end, which nothing can confirm, is not reported.
func TestAStartCanceledByAReleaseOrAShutdownKillsNoScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		cause error
	}{
		{name: "a release", cause: daemon.ErrReleased},
		{name: "a shutdown", cause: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
			g, r, _ := mutedStart(t, scopes, tc.cause)

			assert.Never(t, func() bool { return scopes.killed() > 0 || r.ends() > 0 }, 3*time.Second,
				50*time.Millisecond)
			g.sup.Release("dsp_1")
			assert.Zero(t, scopes.killed())
		})
	}
}

// Scenario (issue #1705, D2a): on a machine whose user manager delegates memory, a real scope of the test's own
// holds a process left after its Dispatch's end was confirmed. The end kills it and records the proof. It runs only
// when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: it starts a transient unit of the user's systemd.
func TestARealScopeLeftAfterAnEndIsKilled(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}

	limit := memlimit.Probe(t.Context())
	if !limit.On() {
		t.Skip("no delegated systemd user scope here: " + limit.Reason)
	}

	sup := newTestSupervisor(t, &Supervisor{Home: t.TempDir(), Memory: limit})
	id := "dsp_test" + strconv.FormatInt(time.Now().UnixNano(), 36)
	dir := sup.dir(id)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":0}`), 0o600))

	argv := append(limit.Scope(id, 0), "sleep", "60")
	left := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the test's own scope
	require.NoError(t, left.Start())
	t.Cleanup(func() { _ = left.Process.Kill() })
	require.Eventually(t, func() bool {
		_, err := limit.ScopeDir(t.Context(), id)
		return err == nil
	}, 10*time.Second, 50*time.Millisecond)

	r := newReporter()
	sup.watch(t.Context(), &Worker{id: id, dir: dir, socketDir: dir, r: r, turn: &fakeTurn{}, started: true})
	r.wait(t)

	var exit *exec.ExitError
	require.ErrorAs(t, waitCmd(t, left, 10*time.Second, "real scope process to be killed"), &exit,
		"the scope's process was killed")
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "stopped.json"))
		return err == nil
	}, 10*time.Second, 50*time.Millisecond)
}

type captureFatalTB struct {
	testing.TB
	name  string
	fatal string
}

func (c *captureFatalTB) Helper()      {}
func (c *captureFatalTB) Name() string { return c.name }
func (c *captureFatalTB) Fatalf(format string, args ...any) {
	c.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestReadLineBoundedReapsKilledChildOnTimeout(t *testing.T) {
	t.Parallel()

	cmd := exec.Command("sleep", "60") //nolint:noctx // deliberately stuck child, killed and reaped by readLineBounded
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})

	ft := &captureFatalTB{TB: t, name: t.Name()}
	done := make(chan struct{})
	go func() {
		defer close(done)
		readLineBounded(ft, bufio.NewReader(stdout), cmd, 100*time.Millisecond, "stuck child")
	}()
	waitDone(t, done, 5*time.Second, "readLineBounded to fail")

	assert.Contains(t, ft.fatal, t.Name())
	assert.Contains(t, ft.fatal, "timed out after 100ms waiting for stuck child")
	assert.NotNil(t, cmd.ProcessState, "child must be reaped on timeout")
	assert.True(t, reaped(pid), "child pid %d must not remain as a zombie", pid)
}
