//go:build linux

package runner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The scenarios of the joint design for issues #1546 and #1548 (N1, N3, N4, C6, C8): a worker's end is reported
// only from a confirmed exit record, and the reader is kept until one exists. The scopes here are directories made
// by the test, with the kernel's file names (fakeScopes); no real cgroup is read, written or killed.

// fakeScopes stands in for the node's scopes: dir is the Dispatch's scope, which a kill empties.
type fakeScopes struct {
	off    bool
	dir    string
	holder int

	// heldWhileRecorded finds the holder's scope only while the run directory still records a holder, as
	// memlimit.Held reads it from scope-holder.json, which StopHolder removes.
	heldWhileRecorded bool
	// heldWhileAlive finds it only while the holder lives, as memlimit.Held checks the holder's pid and start time:
	// a kill of the scope kills the holder with it.
	heldWhileAlive bool
	// heldVerified finds it only for the holder the run directory records, while that process runs with the
	// recorded start time, as memlimit.Held reads scope-holder.json and checks the pid's start time; holder is unused.
	heldVerified bool
	// A kill, when set: removes the scope, as systemd removes a scope with its last process (gone); leaves it
	// populated, as a process that cannot be killed does (stays); removes its memory.events with it (collects).
	gone, stays, collects bool
	// emptiesAfter, when set, empties the scope that long after the kill, as a process slow to die does.
	emptiesAfter time.Duration

	// before, when set, runs as the scope is killed; finding, as the scope is looked up by its name.
	before  func()
	finding func()
	// byID, when set, is each Dispatch's scope as its unit's name finds it; dir for one it does not name.
	byID map[string]string

	mu    sync.Mutex
	kills int
	// killedDirs are the scopes killed, in order.
	killedDirs []string
}

func (f *fakeScopes) on() bool { return !f.off }

func (f *fakeScopes) held(dir string) (string, int) {
	if f.heldWhileRecorded {
		if _, err := os.Stat(filepath.Join(dir, "scope-holder.json")); err != nil {
			return "", 0
		}
	}

	if f.heldWhileAlive && !lives(f.holder) {
		return "", 0
	}

	if f.heldVerified {
		raw, err := os.ReadFile(filepath.Join(dir, "scope-holder.json")) //nolint:gosec // the test's run directory
		var h struct {
			PID   int   `json:"pid"`
			Start int64 `json:"start"`
		}
		if err != nil || json.Unmarshal(raw, &h) != nil || h.PID <= 1 || !lives(h.PID) || startTicks(h.PID) != h.Start {
			return "", 0
		}

		return f.dir, h.PID
	}

	return f.dir, f.holder
}

func (f *fakeScopes) named(_ context.Context, id string) (string, error) {
	if f.finding != nil {
		f.finding()
	}

	if dir, ok := f.byID[id]; ok {
		return dir, nil
	}

	return f.dir, nil
}

func (f *fakeScopes) kill(dir string) error {
	if f.before != nil {
		f.before()
	}

	f.mu.Lock()
	f.kills++
	f.killedDirs = append(f.killedDirs, dir)
	f.mu.Unlock()

	switch {
	case f.gone:
		return os.RemoveAll(dir)
	case f.emptiesAfter > 0:
		time.AfterFunc(f.emptiesAfter, func() {
			_ = os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\nfrozen 0\n"), 0o600)
		})

		return nil
	case f.stays:
		return nil
	case f.collects:
		if err := os.Remove(filepath.Join(dir, "memory.events")); err != nil {
			return err
		}
	}

	return os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\nfrozen 0\n"), 0o600)
}

func (f *fakeScopes) killed() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.kills
}

// fakeScope makes the directory of a Dispatch's scope in the workers' slice; populated says a process is left in it.
func fakeScope(t *testing.T, id string, populated bool) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "user@1000.service", "hypomnema.slice", nodeproto.WorkerSlice,
		"hypomnema-worker-"+id+".scope")
	require.NoError(t, os.MkdirAll(dir, 0o700))

	events := "populated 0\nfrozen 0\n"
	if populated {
		events = "populated 1\nfrozen 0\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte("4242\n"), 0o600))
	}

	require.NoError(t, os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(events), 0o600))

	return dir
}

// recordScope writes the scope into the shim's recorded identity, as a shim started in that scope records it.
func recordScope(t *testing.T, dir, scope string) {
	t.Helper()

	path := filepath.Join(dir, "shim.identity")
	raw, err := os.ReadFile(path) //nolint:gosec // the test's own run directory
	require.NoError(t, err)

	var identity map[string]any
	require.NoError(t, json.Unmarshal(raw, &identity))
	identity["Cgroup"] = scope

	raw, err = json.Marshal(identity)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// lives says a process runs: it exists and is no zombie.
func lives(pid int) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}

	stat := string(raw)
	end := strings.LastIndexByte(stat, ')')

	return end >= 0 && !strings.HasPrefix(strings.TrimSpace(stat[end+1:]), "Z")
}

// endWatch is a reporter that notes, as each end is reported, whether a process still lives.
type endWatch struct {
	*reporter

	pid   int
	alive []bool
}

func (r *endWatch) note() {
	r.mu.Lock()
	r.alive = append(r.alive, lives(r.pid))
	r.mu.Unlock()
}

func (r *endWatch) Exited(ctx context.Context, cp *nodeproto.Checkpoint) error {
	r.note()

	return r.reporter.Exited(ctx, cp)
}

func (r *endWatch) Finished(ctx context.Context, f nodeproto.Finished) error {
	r.note()

	return r.reporter.Finished(ctx, f)
}

func (r *endWatch) Stopped(ctx context.Context, cp *nodeproto.Checkpoint) error {
	r.note()

	return r.reporter.Stopped(ctx, cp)
}

func (r *reporter) ends() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.exited + r.stopped + len(r.finished)
}

func (r *reporter) stops() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.stopped
}

// lingering starts a worker that leaves a process in its shim's group and session, and returns that process.
func (g *rig) lingering(r daemon.Reporter) int {
	g.t.Helper()

	require.NoError(g.t, g.sup.Start(g.t.Context(), g.rt, g.dispatch(), r))

	var pid int
	require.Eventually(g.t, func() bool {
		raw, err := os.ReadFile(filepath.Join(g.worktree, "linger.pid"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(string(raw))

		return err == nil
	}, 20*time.Second, 20*time.Millisecond)
	g.t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	return pid
}

// killShim kills the worker's shim alone, as the kernel's OOM killer or an operator may; its worker's processes
// stay in its group and session.
func killShim(t *testing.T, dir string) {
	t.Helper()

	pid, err := shim.PID(dir)
	require.NoError(t, err)
	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
}

// Scenario (C6): the shim dies while a process of its worker lingers in its group. The Supervisor kills what the
// shim recorded, and reports the end only once the shim's session is gone and the Dispatch's scope is empty: never
// a made-up exit while the process lives.
func TestADeadShimWithALingeringWorkerReportsOnlyAfterAVerifiedKill(t *testing.T) {
	t.Parallel()

	g := newRig(t, "linger")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", false)}
	g.sup.scopes = scopes
	r := &endWatch{reporter: newReporter()}
	r.pid = g.lingering(r)
	dir := g.sup.dir("dsp_1")
	recordScope(t, dir, scopes.dir)

	killShim(t, dir)
	r.wait(t)

	assert.Equal(t, []bool{false}, r.alive, "the lingering process was killed before the end was reported")
	assert.False(t, lives(r.pid))
}

// Scenario (C6, N1): the shim dies and what is left cannot be proven gone, because its scope still holds a process,
// or because the node runs its workers without scopes (the owner's strict rule, 2026-12-02). Nothing is reported, and
// the reader keeps the Dispatch, so no other worker starts for it.
func TestAnUnverifiableKillReportsNothing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		scopes func(t *testing.T) *fakeScopes
	}{
		{name: "a process left in the scope", scopes: func(t *testing.T) *fakeScopes {
			return &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
		}},
		{name: "a node without scopes", scopes: func(t *testing.T) *fakeScopes {
			return &fakeScopes{off: true, dir: fakeScope(t, "dsp_1", false)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			g := newRig(t, "linger")
			scopes := tc.scopes(t)
			g.sup.scopes = scopes
			r := newReporter()
			g.lingering(r)
			dir := g.sup.dir("dsp_1")
			recordScope(t, dir, scopes.dir)
			t.Cleanup(func() { g.sup.Release("dsp_1") })

			killShim(t, dir)

			assert.Never(t, func() bool { return r.ends() > 0 }, 4*time.Second, 50*time.Millisecond)
			assert.NotNil(t, g.sup.get("dsp_1"), "the reader keeps the Dispatch")
			exit, found, err := shim.ReadExit(dir)
			require.NoError(t, err)
			require.True(t, found)
			assert.True(t, exit.Unconfirmed)
		})
	}
}

// Scenario (N1, N4): a daemon restarts and finds an unconfirmed exit record, as after a claim one epoch behind that
// the control plane told it to reattach. It reports nothing from it, keeps following the Dispatch, and kills nothing
// until a stop is asked.
func TestAnAdoptedUnconfirmedExitReportsNothing(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
	g.sup.scopes = scopes
	d := g.dispatch()
	d.StartQueued = true
	dir := g.sup.dir(d.ID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.PIDFile), []byte(strconv.Itoa(deadPID(t))), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile),
		[]byte(`{"code":-1,"error":"the worker was asked to stop","unconfirmed":true}`), 0o600))

	r := newReporter()
	require.NoError(t, g.sup.Adopt(t.Context(), g.rt, d, r))
	t.Cleanup(func() { g.sup.Release(d.ID) })

	assert.Never(t, func() bool { return r.ends() > 0 }, time.Second, 20*time.Millisecond)
	assert.NotNil(t, g.sup.get(d.ID), "the reader keeps the Dispatch")
	assert.Zero(t, scopes.killed())
}

// Scenario (N4; review round 1 of PR #1709): a stop asked again retries the kill of a worker whose stop could not be
// confirmed, and while the retry looks the Dispatch's scope up, the control plane takes the Dispatch back. Release
// wins: the retry kills no scope after it.
func TestAReleaseDuringARetriedStopKillsNoScope(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	looking, resume := make(chan struct{}), make(chan struct{})
	var once, resumeOnce sync.Once
	releaseResume := func() { resumeOnce.Do(func() { close(resume) }) }
	t.Cleanup(releaseResume)
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), finding: func() {
		once.Do(func() { close(looking) })
		<-resume
	}}
	g.sup.scopes = scopes
	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), noInterruptStart{noInterruptRuntime{g.rt}}, g.dispatch(), r))
	require.Eventually(t, func() bool { return r.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
	dir := g.sup.dir("dsp_1")
	recordScope(t, dir, scopes.dir)
	require.NoError(t, os.Remove(filepath.Join(dir, shim.SocketFile)))
	g.sup.Stop("dsp_1")
	require.Eventually(t, func() bool { return g.sup.get("dsp_1").isConfirming() }, 5*time.Second, 20*time.Millisecond)

	g.sup.Stop("dsp_1")
	waitDone(t, looking, 20*time.Second, "retried stop to look up scope")
	g.sup.Release("dsp_1")
	releaseResume()

	assert.Never(t, func() bool { return scopes.killed() > 0 }, time.Second, 20*time.Millisecond)
	assert.Zero(t, r.ends())
}

// Scenario (N4): the control plane takes back a Dispatch whose stop could not be confirmed (a release at hello, or
// a refused report). Release stops the shim as before and reports nothing; it never kills the Dispatch's scope.
func TestReleaseNeverKillsTheScope(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true)}
	g.sup.scopes = scopes
	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), noInterruptStart{noInterruptRuntime{g.rt}}, g.dispatch(), r))
	require.Eventually(t, func() bool { return r.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
	dir := g.sup.dir("dsp_1")
	recordScope(t, dir, scopes.dir)
	require.NoError(t, os.Remove(filepath.Join(dir, shim.SocketFile)))
	g.sup.Stop("dsp_1")
	require.Eventually(t, func() bool { return g.sup.get("dsp_1").isConfirming() }, 5*time.Second, 20*time.Millisecond)

	g.sup.Release("dsp_1")

	assert.Never(t, func() bool { return r.ends() > 0 || scopes.killed() > 0 }, time.Second, 20*time.Millisecond)
	assert.Nil(t, g.sup.get("dsp_1"))
}

// noInterruptStart is the fake runtime with a turn that has no interrupt, so a stop kills the worker at once.
type noInterruptStart struct{ noInterruptRuntime }

func (rt noInterruptStart) Prepare(ctx context.Context, d statedb.Dispatch) (Launch, error) {
	launch, err := rt.fake.Prepare(ctx, d)
	launch.Turn = noInterruptTurn{launch.Turn}

	return launch, err
}

// Scenario (N1, N4): a stop finds the shim unreachable, kills what it recorded, and cannot prove the Dispatch's scope
// empty: nothing is reported. The control plane asks again at each heartbeat; the retried stop kills the verified
// scope, finds it empty, or gone as systemd removes it (issue #1705, check 3), and the stop is reported once; the
// kill keeps its proof in the run directory's stop record. A daemon that adopted the worker kills the scope its
// holder is in.
func TestAnUnconfirmedStopSettlesOnceARetriedKillConfirmsIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ adopted, gone bool }{{}, {adopted: true}, {gone: true}, {adopted: true, gone: true}} {
		adopted := tc.adopted
		t.Run("adopted="+strconv.FormatBool(adopted)+",gone="+strconv.FormatBool(tc.gone), func(t *testing.T) {
			t.Parallel()

			g := newRig(t, "hang")
			scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), gone: tc.gone}
			require.NoError(t, os.WriteFile(filepath.Join(scopes.dir, "memory.events"), []byte("oom_kill 2\n"), 0o600))
			g.sup.scopes = scopes
			first := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), noInterruptStart{noInterruptRuntime{g.rt}}, g.dispatch(), first))
			require.Eventually(t, func() bool { return first.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
			dir := g.sup.dir("dsp_1")

			sup, r := g.sup, first
			if adopted {
				again := g.restart()
				again.sup.scopes = scopes
				sup, r = again.sup, newReporter()
				d := again.dispatch()
				d.StartQueued = true
				require.NoError(t, sup.Adopt(t.Context(), noInterruptRuntime{again.rt}, d, r))
			} else {
				recordScope(t, dir, scopes.dir)
			}
			t.Cleanup(func() { sup.Release("dsp_1") })
			// The scope's count of kills for memory is read before it is killed (runc).
			var oomRead int64
			scopes.before = func() {
				if w := sup.get("dsp_1"); w != nil {
					w.mu.Lock()
					oomRead = w.oomKills
					w.mu.Unlock()
				}
			}
			// The shim cannot be reached.
			require.NoError(t, os.Remove(filepath.Join(dir, shim.SocketFile)))

			sup.Stop("dsp_1")

			assert.Never(t, func() bool { return r.ends() > 0 }, time.Second, 20*time.Millisecond)
			exit, found, err := shim.ReadExit(dir)
			require.NoError(t, err)
			require.True(t, found)
			assert.True(t, exit.Unconfirmed)
			assert.Zero(t, scopes.killed(), "the first stop does not kill the scope")

			// Each heartbeat asks for the stop again.
			require.Eventually(t, func() bool {
				sup.Stop("dsp_1")

				return r.stops() == 1
			}, 20*time.Second, 100*time.Millisecond)
			sup.Stop("dsp_1")

			assert.Never(t, func() bool { return r.ends() > 1 }, 500*time.Millisecond, 20*time.Millisecond)
			assert.Equal(t, 1, scopes.killed())
			assert.Equal(t, int64(2), oomRead)
			assert.Nil(t, sup.get("dsp_1"))
			assert.Equal(t, "scope-emptied", recordIn(t, dir)["proof"])
		})
	}
}

// Scenario (review round 1 of PR #1731, P1-3, check 3): a worker an earlier daemon started under a shim that recorded
// no scope is stopped, the shim cannot be reached, and the retried stop kills the scope its holder is in, which kills
// the holder too. The stop still proves the scope empty with the scope it found before the kill, and is reported once.
func TestARetriedStopOfAnAdoptedWorkerKeepsItsScopeOnceTheHolderDies(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), heldWhileAlive: true}
	g.sup.scopes = scopes
	first := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), noInterruptStart{noInterruptRuntime{g.rt}}, g.dispatch(), first))
	require.Eventually(t, func() bool { return first.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
	dir := g.sup.dir("dsp_1")

	again := g.restart()
	again.sup.scopes = scopes
	holder, err := memlimit.StartHolder(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(holder.PID, syscall.SIGKILL) })
	scopes.holder = holder.PID
	// cgroup.kill kills the holder with the rest of the scope.
	scopes.before = func() {
		_ = syscall.Kill(holder.PID, syscall.SIGKILL)
		deadline := time.Now().Add(5 * time.Second)
		for lives(holder.PID) {
			if !time.Now().Before(deadline) {
				t.Errorf("%s: timed out after 5s waiting for holder pid %d to die", t.Name(), holder.PID)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	r := newReporter()
	d := again.dispatch()
	d.StartQueued = true
	require.NoError(t, again.sup.Adopt(t.Context(), noInterruptRuntime{again.rt}, d, r))
	t.Cleanup(func() { again.sup.Release("dsp_1") })
	require.NoError(t, os.Remove(filepath.Join(dir, shim.SocketFile)))

	again.sup.Stop("dsp_1")
	assert.Never(t, func() bool { return r.ends() > 0 }, time.Second, 20*time.Millisecond)

	require.Eventually(t, func() bool {
		again.sup.Stop("dsp_1")

		return r.stops() == 1
	}, 20*time.Second, 100*time.Millisecond, "the retried stop proves the scope it killed empty")
	assert.Equal(t, 1, scopes.killed())
}

// Scenario (review round 2 of PR #1731, P1): a retried stop of an adopted worker kills its scope, the holder with it,
// and the scope empties only after the kill's own wait, while the stop waits for its proof. The stop is reported once,
// and the record says the scope was emptied, so a later cleanup removes the Dispatch's temp directory.
func TestAStopConfirmedAfterTheKillsWaitKeepsItsProof(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", true), heldWhileAlive: true, emptiesAfter: 2500 * time.Millisecond}
	g.sup.scopes = scopes
	first := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), noInterruptStart{noInterruptRuntime{g.rt}}, g.dispatch(), first))
	require.Eventually(t, func() bool { return first.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
	dir := g.sup.dir("dsp_1")

	again := g.restart()
	again.sup.scopes = scopes
	holder, err := memlimit.StartHolder(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(holder.PID, syscall.SIGKILL) })
	scopes.holder = holder.PID
	scopes.before = func() {
		_ = syscall.Kill(holder.PID, syscall.SIGKILL)
		deadline := time.Now().Add(5 * time.Second)
		for lives(holder.PID) {
			if !time.Now().Before(deadline) {
				t.Errorf("%s: timed out after 5s waiting for holder pid %d to die", t.Name(), holder.PID)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	r := newReporter()
	d := again.dispatch()
	d.StartQueued = true
	require.NoError(t, again.sup.Adopt(t.Context(), noInterruptRuntime{again.rt}, d, r))
	t.Cleanup(func() { again.sup.Release("dsp_1") })
	require.NoError(t, os.Remove(filepath.Join(dir, shim.SocketFile)))

	again.sup.Stop("dsp_1")
	require.Eventually(t, func() bool {
		again.sup.Stop("dsp_1")

		return r.stops() == 1
	}, 30*time.Second, 100*time.Millisecond)
	require.Equal(t, 1, scopes.killed())

	require.Eventually(t, func() bool {
		return proofIn(dir) == "scope-emptied"
	}, 5*time.Second, 20*time.Millisecond, "the stop keeps the proof it confirmed")
	later := newTestSupervisor(t, &Supervisor{Home: again.sup.Home, Logger: again.sup.Logger, scopes: scopes})
	require.NoError(t, later.CleanTemp(t.Context(), "dsp_1"))
	assert.NoDirExists(t, filepath.Join(dir, "tmp"))
}

// pollTurn is a fake turn that, at its first poll, plays a shim that wrote its worker's real exit and died between
// the reader's look at the record and its look at the shim.
type pollTurn struct {
	*fakeTurn

	dir  string
	once sync.Once
}

func (t *pollTurn) Poll(context.Context, *Worker, bool) (bool, string) {
	t.once.Do(func() {
		_ = os.WriteFile(filepath.Join(t.dir, shim.ExitFile), []byte(`{"code":7}`), 0o600)
	})

	return false, ""
}

// Scenario (C6): the shim wrote its worker's exit just before it died. That exit is reported as it is, not a
// made-up one.
func TestARealExitWrittenJustBeforeTheShimDiedIsReportedAsIs(t *testing.T) {
	t.Parallel()

	sup := newTestSupervisor(t, &Supervisor{Home: t.TempDir()})
	dir := sup.dir("dsp_1")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.PIDFile), []byte(strconv.Itoa(deadPID(t))), 0o600))

	r := newReporter()
	sup.watch(t.Context(), &Worker{
		id: "dsp_1", dir: dir, socketDir: dir, pid: deadPID(t), r: r, turn: &pollTurn{fakeTurn: &fakeTurn{}, dir: dir},
	})
	r.wait(t)

	require.Len(t, r.finished, 1)
	require.NotNil(t, r.finished[0].Exit.Code)
	assert.Equal(t, 7, *r.finished[0].Exit.Code)
}

// Scenario (C8): a start canceled after its shim launched revokes the launch, which confirms the worker never
// started, and hands the worker to the reader, which reports the stop.
func TestACanceledStartAfterTheShimLaunchedIsReportedByTheReader(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	dir := g.sup.dir("dsp_1")
	writeDelayedShim(t, g, dir)

	r := newReporter()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.sup.Start(ctx, g.rt, g.dispatch(), r) }()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "spawned"))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	cancel()

	require.NoError(t, waitErr(t, done, 30*time.Second, "Supervisor.Start to return"),
		"the reader reports the start's end")
	r.wait(t)
	assert.Equal(t, 1, r.stops())
	assert.Empty(t, r.finished)
}

// Scenario (C8): a start fails after its shim claimed the launch, and the shim cannot be reached or verified. The
// failure is not reported as a start that failed: the reader keeps the Dispatch until its end is confirmed.
func TestAnUnconfirmedStartFailureReportsNothing(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	sleep, err := exec.LookPath("sleep")
	require.NoError(t, err)
	// A shim that claims its launch and records its pid, but no identity, and never listens.
	wrapper := filepath.Join(g.sup.Home, "mute-shim")
	require.NoError(t, platform.WriteExecutable(wrapper, `#!/bin/sh
printf '%s' "$$" > "$3/`+shim.PIDFile+`"
mv "$3/`+shim.LaunchingFile+`" "$3/`+shim.ClaimedFile+`"
: > "$3/spawned"
exec `+sleep+` 60
`))
	g.sup.Exe = wrapper
	dir := g.sup.dir("dsp_1")
	t.Cleanup(func() {
		if pid, err := shim.PID(dir); err == nil {
			_ = shim.Kill(pid)
		}
	})

	r := newReporter()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.sup.Start(ctx, g.rt, g.dispatch(), r) }()
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(dir, "spawned"))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
	cancel()

	require.NoError(t, waitErr(t, done, 30*time.Second, "Supervisor.Start to return"), "the reader keeps the worker")
	t.Cleanup(func() { g.sup.Release("dsp_1") })
	assert.Never(t, func() bool { return r.ends() > 0 }, 3*time.Second, 50*time.Millisecond)
	assert.NotNil(t, g.sup.get("dsp_1"))
}
