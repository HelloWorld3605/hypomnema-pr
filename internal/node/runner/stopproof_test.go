//go:build linux

package runner

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// The scenarios of issue #1705's PR 3 (D3, I4 and the (b2) record): a cleanup takes a Dispatch's worker for stopped
// only through N3's proofs of the joint design for issues #1546 and #1548, as the extra round's Diff 1 states them:
// (a) another boot, (c) no shim.pid ever written, (b1) the verified identity scope of a fresh start empty or gone,
// (b2) only the verified holder left over the whole subtree of an adopted worker's scope, each (b) with the shim,
// its group and its session gone; on a node without scopes, only (a) and (c) (the owner's strict rule of 2026-12-02).
// The scopes are the test's directories (fakeScopes); no real cgroup is read, written or killed.

// strictReason is what keeps every other Dispatch of a node without scopes.
const strictReason = "no memory scope: a stop cannot be proven (strict rule)"

// proofCase is a run directory of an ended Dispatch, its scope and its holder, as a case sets them up.
type proofCase struct {
	sup    *Supervisor
	dir    string
	scope  string
	scopes *fakeScopes
	holder memlimit.Holder
	left   int
}

// newProofCase records in a Supervisor's run directory for dsp_1 a shim that died; left says a process of its
// session lives on, in a group of its own, else nothing of the shim is left. Its scope is the test's directory, in
// the workers' slice, which reads "populated 0" until a case fills it.
func newProofCase(t *testing.T, left bool) *proofCase {
	t.Helper()

	return newProofCaseFor(t, "dsp_1", left)
}

// newProofCaseFor is newProofCase for the Dispatch id.
func newProofCaseFor(t *testing.T, id string, left bool) *proofCase {
	t.Helper()

	scope := fakeScope(t, id, false)
	scopes := &fakeScopes{dir: scope, heldVerified: true}
	sup := &Supervisor{Home: t.TempDir(), Logger: slog.New(slog.DiscardHandler), scopes: scopes}
	dir := sup.dir(id)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o700))
	_, process := deadShim(t, dir, "group")
	if !left {
		require.NoError(t, syscall.Kill(process, syscall.SIGKILL))
		require.Eventually(t, func() bool { return !lives(process) }, 5*time.Second, 10*time.Millisecond)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":0}`), 0o600))
	// A fresh start, as Start marks it before its shim runs.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "launched"), nil, 0o600))

	return &proofCase{sup: sup, dir: dir, scope: scope, scopes: scopes, left: process}
}

// adopt records a live holder in the run directory, as an adopted worker's, and puts only it in the scope.
func (c *proofCase) adopt(t *testing.T) {
	t.Helper()

	// An adoption forgets the launch.
	require.NoError(t, os.Remove(filepath.Join(c.dir, "launched")))
	holder, err := memlimit.StartHolder(c.dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(holder.PID, syscall.SIGKILL) })
	c.holder = holder
	c.fill(t, ".", strconv.Itoa(holder.PID))
}

// fill writes a cgroup of the scope, the scope itself for ".", with these processes, and the scope populated.
func (c *proofCase) fill(t *testing.T, cgroup string, pids ...string) {
	t.Helper()

	dir := filepath.Join(c.scope, cgroup)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	procs := ""
	for _, pid := range pids {
		procs += pid + "\n"
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(procs), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(c.scope, "cgroup.events"), []byte("populated 1\nfrozen 0\n"),
		0o600))
}

// identity rewrites a field of the shim's recorded identity.
func (c *proofCase) identity(t *testing.T, field string, value any) {
	t.Helper()

	path := filepath.Join(c.dir, "shim.identity")
	raw, err := os.ReadFile(path) //nolint:gosec // the test's own run directory
	require.NoError(t, err)
	var identity map[string]any
	require.NoError(t, json.Unmarshal(raw, &identity))
	identity[field] = value
	raw, err = json.Marshal(identity)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// Scenario (issue #1705, D3 acceptance rows of the extra round's Diff 1 and the documentation pass): each row sets up
// an ended Dispatch and says whether a cleanup takes its worker for stopped. A confirmed one has its temp directory
// removed; a kept one keeps it, and the cleanup says why.
func TestAStopIsProvenOnlyByN3(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		// left keeps a process of the shim's session alive, in a group of its own.
		left  bool
		setup func(t *testing.T, c *proofCase)
		// why is part of the reason a kept Dispatch is given; empty: the stop is proven.
		why string
	}{
		{name: "b1: populated 1 keeps", why: "scope", setup: func(t *testing.T, c *proofCase) {
			c.identity(t, "Cgroup", c.scope)
			c.fill(t, ".", "4242")
		}},
		{name: "b1: an unreadable scope keeps", why: "scope", setup: func(t *testing.T, c *proofCase) {
			c.identity(t, "Cgroup", c.scope)
			require.NoError(t, os.Remove(filepath.Join(c.scope, "cgroup.events")))
		}},
		{name: "b1: populated 0 with the shim, its group and its session gone confirms",
			setup: func(t *testing.T, c *proofCase) { c.identity(t, "Cgroup", c.scope) }},
		{name: "b1: the scope gone confirms", setup: func(t *testing.T, c *proofCase) {
			c.identity(t, "Cgroup", c.scope)
			require.NoError(t, os.RemoveAll(c.scope))
		}},
		{name: "b1: a live process of the session in another group keeps", left: true, why: "session",
			setup: func(t *testing.T, c *proofCase) { c.identity(t, "Cgroup", c.scope) }},
		{name: "b2: only the holder over the whole tree confirms", setup: func(t *testing.T, c *proofCase) {
			c.adopt(t)
			c.fill(t, "worker")
		}},
		{name: "b2: the holder and a process at the root keeps", why: "scope", setup: func(t *testing.T, c *proofCase) {
			c.adopt(t)
			c.fill(t, ".", strconv.Itoa(c.holder.PID), "4242")
		}},
		{name: "b2: only the holder at the root but a process in a delegated child keeps", why: "scope",
			setup: func(t *testing.T, c *proofCase) {
				c.adopt(t)
				c.fill(t, "worker/delegated", "4242")
				c.fill(t, "worker")
			}},
		{name: "b2: a holder whose start time does not match keeps", why: "verified scope",
			setup: func(t *testing.T, c *proofCase) {
				c.adopt(t)
				raw, err := json.Marshal(memlimit.Holder{PID: c.holder.PID, Start: c.holder.Start + 1})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(c.dir, "scope-holder.json"), raw, 0o600))
			}},
		{name: "b2: an unreadable child cgroup.procs keeps", why: "scope", setup: func(t *testing.T, c *proofCase) {
			c.adopt(t)
			require.NoError(t, os.MkdirAll(filepath.Join(c.scope, "worker"), 0o700))
		}},
		{name: "b2: no holder and no record keeps", why: "verified scope", setup: func(*testing.T, *proofCase) {}},
		{name: "an old shim's exit seen before watchScope, with no identity cgroup, keeps", why: "verified scope",
			setup: func(t *testing.T, c *proofCase) {
				require.NoError(t, os.WriteFile(filepath.Join(c.dir, shim.ExitFile), []byte(`{"code":0,"oom_kills":0}`),
					0o600))
			}},
		{name: "scope off: another boot confirms", left: true, setup: func(t *testing.T, c *proofCase) {
			c.scopes.off = true
			c.identity(t, "BootID", "another-boot")
		}},
		{name: "scope off: no shim.pid ever written confirms", setup: func(t *testing.T, c *proofCase) {
			c.scopes.off = true
			for _, name := range []string{shim.PIDFile, "shim.identity", shim.ExitFile} {
				require.NoError(t, os.Remove(filepath.Join(c.dir, name)))
			}
			require.NoError(t, os.WriteFile(filepath.Join(c.dir, shim.PreparingFile), nil, 0o600))
		}},
		{name: "scope off: a clean self-exit keeps", why: strictReason, setup: func(t *testing.T, c *proofCase) {
			c.scopes.off = true
			c.identity(t, "Cgroup", c.scope)
		}},
		{name: "scope off: Reaped with the shim, its group and its session gone keeps", why: strictReason,
			setup: func(t *testing.T, c *proofCase) {
				c.scopes.off = true
				require.NoError(t, os.WriteFile(filepath.Join(c.dir, shim.ExitFile), []byte(`{"code":0,"reaped":true}`),
					0o600))
			}},
		{name: "scope off: an adopted worker with only its holder keeps", why: strictReason,
			setup: func(t *testing.T, c *proofCase) {
				c.adopt(t)
				c.scopes.off = true
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newProofCase(t, tc.left)
			tc.setup(t, c)
			temp := filepath.Join(c.dir, "tmp")

			if tc.why == "" {
				assert.True(t, c.sup.Stopped("dsp_1", false))
				require.NoError(t, c.sup.CleanTemp(t.Context(), "dsp_1"))
				assert.NoDirExists(t, temp)
				if c.holder.PID > 0 {
					assert.Eventually(t, func() bool { return !lives(c.holder.PID) }, 5*time.Second, 10*time.Millisecond,
						"the cleanup that proved (b2) stops the holder")
				}

				return
			}

			assert.False(t, c.sup.Stopped("dsp_1", false))
			err := c.sup.CleanTemp(t.Context(), "dsp_1")
			require.ErrorIs(t, err, diskguard.ErrStopUnproven)
			assert.Contains(t, err.Error(), tc.why)
			assert.DirExists(t, temp)
			if c.holder.PID > 0 {
				assert.True(t, lives(c.holder.PID), "cleanup stops no holder it has not verified")
			}
		})
	}
}

// Scenario (issue #1705, I4): an adopted worker ends with only its holder left in its scope. The end does not stop the
// holder, which keeps the scope for the cleanup to prove. A dry run reports the temp directory as one it would
// remove, twice alike, and writes and stops nothing. The real cleanup then keeps the proof (b2) in the stop record,
// stops the holder and removes the temp directory, and a later check still finds the stop proven from that record.
func TestAnAdoptedWorkersHolderIsStoppedOnlyByTheCleanupThatProvesItsScope(t *testing.T) {
	t.Parallel()

	scopes := &fakeScopes{dir: fakeScope(t, "dsp_1", false), heldVerified: true}
	e := endedWorker(t, "group", true, scopes)
	require.NoError(t, syscall.Kill(e.left, syscall.SIGKILL))
	require.Eventually(t, func() bool { return !lives(e.left) }, 5*time.Second, 10*time.Millisecond)
	c := &proofCase{sup: e.sup, dir: e.dir, scope: scopes.dir, scopes: scopes}
	raw, err := os.ReadFile(filepath.Join(e.dir, "scope-holder.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &c.holder))
	c.fill(t, ".", strconv.Itoa(c.holder.PID))

	e.follow(t, true)
	e.sup.ending.Wait()

	assert.True(t, lives(c.holder.PID), "the end leaves the holder to the cleanup")
	assert.FileExists(t, filepath.Join(e.dir, "scope-holder.json"))
	assert.Zero(t, scopes.killed(), "a scope with only its holder left is not killed")

	temp := filepath.Join(e.dir, "tmp")
	dry := diskguard.WithDryRun(t.Context())
	for range 2 {
		require.NoError(t, e.sup.CleanTemp(dry, "dsp_1"), "a dry run would remove it")
		assert.DirExists(t, temp)
		assert.NoFileExists(t, filepath.Join(e.dir, "stopped.json"), "a dry run keeps no record")
		assert.True(t, lives(c.holder.PID), "a dry run stops nothing")
	}

	require.NoError(t, e.sup.CleanTemp(t.Context(), "dsp_1"))

	assert.NoDirExists(t, temp)
	assert.NotEmpty(t, proofIn(e.dir), "the proof is kept before the holder is stopped")
	assert.Eventually(t, func() bool { return !lives(c.holder.PID) }, 5*time.Second, 10*time.Millisecond)
	assert.NoFileExists(t, filepath.Join(e.dir, "scope-holder.json"))
	assert.True(t, e.sup.Stopped("dsp_1", false), "worktree removal and the pnpm prune find the stop proven")
}

// Scenario (issue #1705, I4): the stop record of (b2) cannot be written. The cleanup keeps the temp directory and
// does not stop the holder, since nothing would then prove the stop to a later check.
func TestAHolderWhoseProofCannotBeKeptIsNotStopped(t *testing.T) {
	t.Parallel()

	c := newProofCase(t, false)
	c.adopt(t)
	require.NoError(t, os.Mkdir(filepath.Join(c.dir, "stopped.json"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(c.dir, "stopped.json", "keep"), nil, 0o600))

	require.ErrorIs(t, c.sup.CleanTemp(t.Context(), "dsp_1"), diskguard.ErrInUse)

	assert.DirExists(t, filepath.Join(c.dir, "tmp"))
	assert.True(t, lives(c.holder.PID))
}

// Scenario (issue #1705, I4): a cleanup kept the proof of (b2) and the node stopped before it stopped the holder.
// The next real cleanup confirms from the record, stops the holder and removes the temp directory.
func TestACleanupInterruptedAfterItsRecordIsFinishedByTheNext(t *testing.T) {
	t.Parallel()

	c := newProofCase(t, false)
	c.adopt(t)
	boot, err := shim.BootID()
	require.NoError(t, err)
	raw, err := json.Marshal(map[string]string{"proof": "holder-only", "boot_id": boot})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(c.dir, "stopped.json"), raw, 0o600))

	require.NoError(t, c.sup.CleanTemp(t.Context(), "dsp_1"))

	assert.NoDirExists(t, filepath.Join(c.dir, "tmp"))
	assert.Eventually(t, func() bool { return !lives(c.holder.PID) }, 5*time.Second, 10*time.Millisecond)
	assert.NoFileExists(t, filepath.Join(c.dir, "scope-holder.json"))
}

// Scenario (issue #1705, D3 (b2) and I4, on a real cgroup): an adopted worker's holder is the only process of its
// scope, the test's own transient scope started with systemd-run. A process moved into the scope keeps the
// Dispatch; once it is gone the cleanup proves the stop from the scope's cgroup.procs, keeps the record, stops the
// holder and removes the temp directory. It runs only when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set, and is skipped where
// the user manager delegates no scope.
func TestARealScopeWithOnlyItsHolderProvesTheStop(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}

	limit := memlimit.Probe(t.Context())
	if !limit.On() {
		t.Skip("no delegated systemd user scope here: " + limit.Reason)
	}

	sup := &Supervisor{Home: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Memory: limit}
	id := "dsp_test" + strconv.FormatInt(time.Now().UnixNano(), 36)
	dir := sup.dir(id)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o700))
	_, left := deadShim(t, dir, "group")
	require.NoError(t, syscall.Kill(left, syscall.SIGKILL))
	require.Eventually(t, func() bool { return !lives(left) }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":0}`), 0o600))

	// The scope's one process plays the holder: systemd-run executes sleep under its own pid.
	argv := append(limit.Scope(id, 0), "sleep", "60")
	holder := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the test's own scope
	require.NoError(t, holder.Start())
	t.Cleanup(func() { _ = holder.Process.Kill() })
	var scope string
	require.Eventually(t, func() bool {
		scope, _ = limit.ScopeDir(t.Context(), id)
		raw, err := os.ReadFile(filepath.Join(scope, "cgroup.procs")) //nolint:gosec // the kernel's file
		return err == nil && string(raw) == strconv.Itoa(holder.Process.Pid)+"\n" && startTicks(holder.Process.Pid) > 0
	}, 10*time.Second, 50*time.Millisecond)
	start := startTicks(holder.Process.Pid)
	require.Positive(t, start)
	raw, err := json.Marshal(map[string]int64{"pid": int64(holder.Process.Pid), "start": start})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scope-holder.json"), raw, 0o600))

	other := exec.CommandContext(t.Context(), "sleep", "60")
	require.NoError(t, other.Start())
	t.Cleanup(func() { _ = other.Process.Kill() })
	require.NoError(t, os.WriteFile(filepath.Join(scope, "cgroup.procs"), []byte(strconv.Itoa(other.Process.Pid)), 0o600))

	err = sup.CleanTemp(t.Context(), id)
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	assert.Contains(t, err.Error(), "scope")
	assert.True(t, lives(holder.Process.Pid))

	require.NoError(t, other.Process.Kill())
	_ = other.Wait()
	require.NoError(t, sup.CleanTemp(t.Context(), id))

	assert.NoDirExists(t, filepath.Join(dir, "tmp"))
	assert.Equal(t, "holder-only", proofIn(dir))
	exited := make(chan struct{})
	go func() {
		_ = holder.Wait()
		close(exited)
	}()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the holder was not stopped")
	}
	assert.True(t, sup.Stopped(id, false), "a later check confirms from the record")
}

// Scenario (review round 1 of PR #1735, P1): a worker launched in its own scope recorded that scope in its identity;
// a new daemon adopted it, reusing that scope, and then released it, which stops its holder. The scope is gone. An
// adopted worker is proven only through its holder's scope (the design's Diff 1), never through the scope its shim
// recorded at launch: with no holder left, and no other boot, no never-written pid and no stop record, the cleanup
// keeps the temp directory and says why.
func TestReviewReleasedAdoptedScopeStillRequiresProof(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	g.start(newReporter())
	dir := g.sup.dir("dsp_1")

	again := g.restart()
	scope := fakeScope(t, "dsp_1", false)
	again.sup.scopes = &fakeScopes{dir: scope, heldVerified: true}
	recordScope(t, dir, scope)
	d := again.dispatch()
	d.StartQueued = true
	require.NoError(t, again.sup.Adopt(t.Context(), again.rt, d, newReporter()))

	again.sup.Release("dsp_1")
	require.NoError(t, os.RemoveAll(scope), "systemd removes the scope with its last process")
	require.Eventually(t, func() bool { return shim.SessionGone(dir) }, 10*time.Second, 20*time.Millisecond)

	stopErr := again.sup.CheckStopped("dsp_1", false)
	cleanErr := again.sup.CleanTemp(t.Context(), "dsp_1")
	_, missing := os.Stat(filepath.Join(dir, "tmp"))
	require.ErrorIs(t, stopErr, diskguard.ErrStopUnproven, "CheckStopped=%v, CleanTemp=%v, temp missing=%v",
		stopErr, cleanErr, os.IsNotExist(missing))
	require.ErrorIs(t, cleanErr, diskguard.ErrStopUnproven)
	assert.Contains(t, cleanErr.Error(), "adopted")
	assert.DirExists(t, filepath.Join(dir, "tmp"))
}

// Scenario (review round 2 of PR #1735, P1): the adoption's marker cannot be written, as on a full disk. The worker is
// adopted all the same, then released, and its launch scope is gone. Nothing then says the launch was a fresh start
// that no daemon adopted, so the scope its shim recorded at launch proves nothing: the cleanup keeps the temp
// directory, as it does when it cannot keep a stop record.
func TestAnAdoptionWhoseMarkerCannotBeWrittenProvesNoStop(t *testing.T) {
	t.Parallel()

	g := newRig(t, "hang")
	g.start(newReporter())
	dir := g.sup.dir("dsp_1")

	again := g.restart()
	scope := fakeScope(t, "dsp_1", false)
	again.sup.scopes = &fakeScopes{dir: scope, heldVerified: true}
	again.sup.markAdoption = func(string) error { return syscall.ENOSPC }
	recordScope(t, dir, scope)
	d := again.dispatch()
	d.StartQueued = true
	_ = again.sup.Adopt(t.Context(), again.rt, d, newReporter())

	again.sup.Release("dsp_1")
	require.NoError(t, os.RemoveAll(scope), "systemd removes the scope with its last process")
	require.Eventually(t, func() bool { return shim.SessionGone(dir) }, 10*time.Second, 20*time.Millisecond)

	stopErr := again.sup.CheckStopped("dsp_1", false)
	cleanErr := again.sup.CleanTemp(t.Context(), "dsp_1")
	_, missing := os.Stat(filepath.Join(dir, "tmp"))
	require.ErrorIs(t, stopErr, diskguard.ErrStopUnproven, "CheckStopped=%v, CleanTemp=%v, temp missing=%v",
		stopErr, cleanErr, os.IsNotExist(missing))
	require.ErrorIs(t, cleanErr, diskguard.ErrStopUnproven)
	assert.DirExists(t, filepath.Join(dir, "tmp"))
}
