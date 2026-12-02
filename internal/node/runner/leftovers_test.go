//go:build linux

package runner

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The scenarios of issue #1705's PR 4: D4, the tag HYPOMNEMA_DISPATCH_ID a worker's environment carries, which keeps
// the temp directory of a Dispatch one of whose processes still carries it (I3); D5, the count of what ended
// Dispatches left, which the cleanup's dry run gives and which stops nothing; and the owner's command, which kills one
// verified scope of one Dispatch that is not live (the owner's decision 3, 2026-12-02). The scopes are the test's
// directories (fakeScopes); the processes are the test's own `sleep`s, tagged with ids made for the test, so that no
// other test's worker and no real Dispatch's is ever counted or touched. The one real scope is the test's own, started
// with systemd-run only when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set.

// sleeper starts a `sleep` the test kills at its end, with the tag of id in its environment, or none for "".
func sleeper(t *testing.T, id string) int {
	t.Helper()

	cmd := exec.Command("sleep", "60") //nolint:noctx // it must outlive the call
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, DispatchTag+"=") })
	if id != "" {
		cmd.Env = append(cmd.Env, DispatchTag+"="+id)
	}
	require.NoError(t, cmd.Start())
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	return cmd.Process.Pid
}

// procs writes a scope's cgroup.procs with these processes, and the scope populated.
func procs(t *testing.T, scope string, pids ...int) {
	t.Helper()

	var lines string
	for _, pid := range pids {
		lines += strconv.Itoa(pid) + "\n"
	}
	require.NoError(t, os.WriteFile(filepath.Join(scope, "cgroup.procs"), []byte(lines), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(scope, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o600))
}

// runDir makes a Dispatch's run directory, launched by this node unless adopted.
func runDir(t *testing.T, sup *Supervisor, id string, adopted bool) string {
	t.Helper()

	dir := sup.dir(id)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o700))
	marker := launchedFile
	if adopted {
		marker = adoptedFile
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, marker), nil, 0o600))

	return dir
}

func pidsOf(processes []daemon.LeftoverProcess) []int {
	var pids []int
	for _, p := range processes {
		pids = append(pids, p.PID)
	}

	return pids
}

// Scenario (issue #1705, D4 and I3): an ended Dispatch whose stop N3 proves, but one of whose processes still runs
// with its tag, keeps its temp directory, and the cleanup says why; once that process is gone the stop is proven and
// the directory removed. The tag works one way only (GitHub's runner and omp kill by it; here it only keeps).
func TestALiveTaggedProcessKeepsTheTemp(t *testing.T) {
	t.Parallel()

	id := platform.NewID("dsp")
	c := newProofCaseFor(t, id, false)
	c.identity(t, "Cgroup", c.scope)
	c.sup.Tagged = TaggedProcesses
	tagged := sleeper(t, id)

	err := c.sup.CleanTemp(t.Context(), id)
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	assert.Contains(t, err.Error(), DispatchTag)
	assert.DirExists(t, filepath.Join(c.dir, "tmp"))
	assert.False(t, c.sup.Stopped(id, false), "worktree removal and the pnpm prune wait too")
	assert.True(t, lives(tagged), "a tag keeps; it never kills")

	require.NoError(t, syscall.Kill(tagged, syscall.SIGKILL))
	require.Eventually(t, func() bool { return !lives(tagged) }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, c.sup.CleanTemp(t.Context(), id))
	assert.NoDirExists(t, filepath.Join(c.dir, "tmp"))
}

// Scenario (issue #1705, D4): a missing tag proves nothing. A process left in the shim's session that does not carry
// the tag, as one that cleared its environment, still keeps the Dispatch; and on a node without scopes no tag scan
// that finds nothing proves a stop the strict rule does not.
func TestAMissingTagProvesNothing(t *testing.T) {
	t.Parallel()

	id := platform.NewID("dsp")
	c := newProofCaseFor(t, id, true)
	c.identity(t, "Cgroup", c.scope)
	c.sup.Tagged = TaggedProcesses

	err := c.sup.CleanTemp(t.Context(), id)
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	assert.Contains(t, err.Error(), "the shim, its group or its session still has a live process")
	assert.DirExists(t, filepath.Join(c.dir, "tmp"))

	off := newProofCaseFor(t, platform.NewID("dsp"), false)
	off.sup.Tagged = TaggedProcesses
	off.scopes.off = true
	err = off.sup.CleanTemp(t.Context(), filepath.Base(off.dir))
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	assert.Contains(t, err.Error(), strictReason)
}

// Scenario (issue #1705, check 5): the cleanup's dry run counts what non-live Dispatches of this node left: the
// processes of each verified scope's subtree and the tagged processes outside it, each pid once, an adopted worker's
// holder left out. Live Dispatches and Dispatches with no run directory under this node's home, as another node's
// or a test's, are left out. It stops nothing and writes nothing: every leftover still runs after it.
func TestTheCountListsALeftoverOnceAndStopsNothing(t *testing.T) {
	t.Parallel()

	ended, adopted, live := platform.NewID("dsp"), platform.NewID("dsp"), platform.NewID("dsp")
	endedScope, adoptedScope, liveScope := fakeScope(t, ended, false), fakeScope(t, adopted, false),
		fakeScope(t, live, false)
	scopes := &fakeScopes{byID: map[string]string{ended: endedScope, live: liveScope}, dir: adoptedScope,
		heldVerified: true}
	sup := &Supervisor{Home: t.TempDir(), Logger: slog.New(slog.DiscardHandler), scopes: scopes, Tagged: TaggedProcesses}

	// The ended Dispatch's leftover is in its scope and carries its tag: it is listed once, as the scope's.
	endedDir := runDir(t, sup, ended, false)
	left := sleeper(t, ended)
	procs(t, endedScope, left)
	// A process of its that left the scope still carries the tag.
	outside := sleeper(t, ended)

	// An adopted worker's scope holds its holder and a process the worker left, which carries no tag.
	adoptedDir := runDir(t, sup, adopted, true)
	holder, err := memlimit.StartHolder(adoptedDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(holder.PID, syscall.SIGKILL) })
	child := sleeper(t, "")
	procs(t, adoptedScope, holder.PID, child)

	// A live Dispatch's process, and one of a Dispatch that has no run directory here.
	runDir(t, sup, live, false)
	liveProcess := sleeper(t, live)
	procs(t, liveScope, liveProcess)
	elsewhere := sleeper(t, platform.NewID("dsp"))

	count := sup.Leftovers(t.Context(), func(id string) bool { return id == live })

	got := map[string][]daemon.LeftoverProcess{}
	for _, d := range count.Dispatches {
		got[d.ID] = d.Processes
	}
	require.Len(t, got, 2, "only the ended and the adopted Dispatch: %+v", count.Dispatches)
	assert.ElementsMatch(t, []int{left, outside}, pidsOf(got[ended]), "each pid once")
	assert.Equal(t, []int{child}, pidsOf(got[adopted]), "the holder is left out")
	for _, p := range got[ended] {
		assert.Equal(t, p.PID == outside, p.Tagged, "only the process outside the scope is counted by its tag")
		assert.Equal(t, "sleep", p.Command)
		assert.False(t, p.Started.IsZero())
		assert.Positive(t, p.RSS)
	}
	require.NotEmpty(t, count.Uncounted)
	assert.Contains(t, count.Uncounted[0], "untagged processes outside a verified scope")

	for _, pid := range []int{left, outside, holder.PID, child, liveProcess, elsewhere} {
		assert.True(t, lives(pid), "the count stops nothing")
	}
	assert.Zero(t, scopes.killed())
	assert.NoFileExists(t, filepath.Join(endedDir, "stopped.json"), "the count writes nothing")
	assert.NoFileExists(t, filepath.Join(adoptedDir, "stopped.json"))

	sup.put(&Worker{id: ended})
	count = sup.Leftovers(t.Context(), func(string) bool { return false })
	for _, d := range count.Dispatches {
		assert.NotEqual(t, ended, d.ID, "a Dispatch the Supervisor follows is live")
	}
}

// killCase is a Dispatch that is not live, whose verified scope holds a leftover, beside another such Dispatch.
type killCase struct {
	sup          *Supervisor
	scopes       *fakeScopes
	id, other    string
	dir, scope   string
	left, tagged int
}

func newKillCase(t *testing.T) *killCase {
	t.Helper()

	id, other := platform.NewID("dsp"), platform.NewID("dsp")
	scope, otherScope := fakeScope(t, id, false), fakeScope(t, other, false)
	scopes := &fakeScopes{byID: map[string]string{id: scope, other: otherScope}}
	sup := &Supervisor{Home: t.TempDir(), Logger: slog.New(slog.DiscardHandler), scopes: scopes, Tagged: TaggedProcesses}
	c := &killCase{sup: sup, scopes: scopes, id: id, other: other, scope: scope}
	c.dir = runDir(t, sup, id, false)
	c.left = sleeper(t, "")
	procs(t, scope, c.left)
	require.NoError(t, os.WriteFile(filepath.Join(scope, "memory.events"), []byte("oom 2\noom_kill 2\n"), 0o600))
	c.tagged = sleeper(t, id)
	runDir(t, sup, other, false)
	procs(t, otherScope, sleeper(t, other))

	return c
}

func notLive(string) bool { return false }

// Scenario (issue #1705, the owner's command): it refuses a Dispatch that is live on this node, whether the node's
// state holds it or the Supervisor follows it, and kills nothing.
func TestTheOwnersCommandRefusesALiveDispatch(t *testing.T) {
	t.Parallel()

	c := newKillCase(t)
	_, err := c.sup.KillScope(t.Context(), c.id, func(id string) bool { return id == c.id }, true)
	require.ErrorContains(t, err, "live on this node")

	c.sup.put(&Worker{id: c.id})
	_, err = c.sup.KillScope(t.Context(), c.id, notLive, true)
	require.ErrorContains(t, err, "live on this node")

	assert.Zero(t, c.scopes.killed())
	assert.NoFileExists(t, filepath.Join(c.dir, "stopped.json"))
}

// Scenario (issue #1705, the owner's command): a scope that is not the Dispatch's own in the workers' slice
// (memlimit.OwnScope) is refused, as is a node without scopes, an id that is not a Dispatch's and one with no run
// directory here; nothing is killed.
func TestTheOwnersCommandRefusesAScopeThatIsNotItsOwn(t *testing.T) {
	t.Parallel()

	c := newKillCase(t)
	c.scopes.byID[c.id] = c.scopes.byID[c.other]
	_, err := c.sup.KillScope(t.Context(), c.id, notLive, true)
	require.ErrorContains(t, err, "not the Dispatch's own scope")

	outside := filepath.Join(t.TempDir(), "hypomnema-worker-"+c.id+".scope")
	require.NoError(t, os.MkdirAll(outside, 0o700))
	c.scopes.byID[c.id] = outside
	_, err = c.sup.KillScope(t.Context(), c.id, notLive, true)
	require.ErrorContains(t, err, "not the Dispatch's own scope")

	c.scopes.off = true
	_, err = c.sup.KillScope(t.Context(), c.other, notLive, true)
	require.ErrorContains(t, err, "memory scopes")
	c.scopes.off = false

	_, err = c.sup.KillScope(t.Context(), "../"+c.other, notLive, true)
	require.ErrorContains(t, err, "not a Dispatch id")
	_, err = c.sup.KillScope(t.Context(), platform.NewID("dsp"), notLive, true)
	require.ErrorContains(t, err, "no run directory")

	assert.Zero(t, c.scopes.killed())
	assert.True(t, lives(c.left))
}

// Scenario (issue #1705, the owner's command): without --yes it says what it would kill, as the dry run counts it,
// and kills and writes nothing.
func TestTheOwnersCommandWithoutYesKillsNothing(t *testing.T) {
	t.Parallel()

	c := newKillCase(t)
	plan, err := c.sup.KillScope(t.Context(), c.id, notLive, false)
	require.NoError(t, err)

	assert.False(t, plan.Killed)
	assert.Equal(t, "hypomnema-worker-"+c.id+".scope", plan.Scope)
	assert.Equal(t, []int{c.left}, pidsOf(plan.Processes))
	assert.Equal(t, []int{c.tagged}, pidsOf(plan.Tagged), "tagged outside the scope: listed, never killed")
	assert.Zero(t, c.scopes.killed())
	assert.NoFileExists(t, filepath.Join(c.dir, "stopped.json"))
	assert.True(t, lives(c.left))
}

// Scenario (issue #1705, the owner's command): with --yes it reads the scope's kills for memory first, kills the
// named Dispatch's verified scope and no other, waits for it to be empty and keeps the proof in the stop record, as
// every kill of a scope does (emptyScope); the tagged process outside the scope is not killed, and a process the daemon
// ran outside every scope is neither listed nor killed.
func TestTheOwnersCommandKillsOnlyTheNamedScope(t *testing.T) {
	t.Parallel()

	c := newKillCase(t)
	// A process the daemon started, as nodeexec's background command or the emulator: no tag, in no Dispatch's scope.
	background := sleeper(t, "")
	done, err := c.sup.KillScope(t.Context(), c.id, notLive, true)
	require.NoError(t, err)
	assert.NotContains(t, append(pidsOf(done.Processes), pidsOf(done.Tagged)...), background)

	assert.True(t, done.Killed)
	assert.Equal(t, int64(2), done.OOMKills)
	assert.Empty(t, done.OOMError)
	assert.Equal(t, []int{c.left}, pidsOf(done.Processes))
	assert.Equal(t, proofScopeEmptied, done.Proof)
	assert.Equal(t, []string{c.scope}, c.scopes.killedDirs, "only the named Dispatch's scope")
	assert.Equal(t, proofScopeEmptied, proofIn(c.dir))
	assert.NoFileExists(t, filepath.Join(c.sup.dir(c.other), "stopped.json"))
	assert.True(t, lives(c.tagged), "a tag never kills")
}

// Scenario (issue #1705, the owner's command): on a machine whose user manager delegates memory, a real scope of the
// test's own, named for a Dispatch made for the test, holds a process; the command kills it and the stop record says
// the scope was emptied. It runs only when HYPOMNEMA_TEST_SYSTEMD_SCOPE is set: it starts a transient unit of the
// user's systemd. A process outside the scope, as a background command the daemon ran, survives it.
func TestTheOwnersCommandKillsARealScope(t *testing.T) {
	if os.Getenv("HYPOMNEMA_TEST_SYSTEMD_SCOPE") == "" {
		t.Skip("set HYPOMNEMA_TEST_SYSTEMD_SCOPE=1 to start a real systemd scope")
	}

	limit := memlimit.Probe(t.Context())
	if !limit.On() {
		t.Skip("no delegated systemd user scope here: " + limit.Reason)
	}

	sup := &Supervisor{Home: t.TempDir(), Logger: slog.New(slog.DiscardHandler), Memory: limit}
	id := platform.NewID("dsp")
	dir := runDir(t, sup, id, false)

	// A process the daemon started, as nodeexec's background command or the emulator: no tag, in no Dispatch's scope.
	background := sleeper(t, "")
	argv := append(limit.Scope(id, 0), "sleep", "60")
	left := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the test's own scope
	require.NoError(t, left.Start())
	t.Cleanup(func() { _ = left.Process.Kill() })
	require.Eventually(t, func() bool {
		_, err := limit.ScopeDir(t.Context(), id)
		return err == nil
	}, 10*time.Second, 50*time.Millisecond)

	plan, err := sup.KillScope(t.Context(), id, notLive, false)
	require.NoError(t, err)
	require.NotEmpty(t, plan.Processes)

	done, err := sup.KillScope(t.Context(), id, notLive, true)
	require.NoError(t, err)
	assert.True(t, done.Killed)

	exited := make(chan error, 1)
	go func() { exited <- left.Wait() }()
	select {
	case err := <-exited:
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, "the scope's process was killed")
	case <-time.After(10 * time.Second):
		t.Fatal("the scope's process was not killed")
	}
	assert.Equal(t, proofScopeEmptied, proofIn(dir))
	assert.True(t, lives(background), "only the scope's processes are killed")
}

// Scenario (review round 1 of PR #1743, P1): a worker's end is reported while a process of its is still in its
// verified scope, and the node then kills that scope by itself (issue #1705, D2a). While that kill is pending or
// running, the count leaves the Dispatch out, saying so, and the owner's command refuses it: the owner is never shown
// as a leftover, to stop by hand, what the node is about to stop itself (the owner's decision 3, 2026-12-02).
func TestReviewD5LeavesCountedScopeForOwner(t *testing.T) {
	t.Parallel()

	id := platform.NewID("dsp")
	scope := fakeScope(t, id, false)
	entered, release := make(chan struct{}), make(chan struct{})
	// Only the end's own lookup waits; the count's and the command's go on.
	var first atomic.Bool
	scopes := &fakeScopes{dir: scope, gone: true}
	scopes.finding = func() {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	sup := &Supervisor{Home: t.TempDir(), Logger: slog.New(slog.DiscardHandler), scopes: scopes}
	t.Cleanup(sup.settle)
	var released sync.Once
	letGo := func() { released.Do(func() { close(release) }) }
	t.Cleanup(letGo) // before settle, as cleanups run last first, should the test stop early
	dir := runDir(t, sup, id, false)
	_, left := deadShim(t, dir, "group")
	procs(t, scope, left)
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":0}`), 0o600))

	r := newReporter()
	pid, err := shim.PID(dir)
	require.NoError(t, err)
	sup.watch(t.Context(), &Worker{id: id, dir: dir, socketDir: dir, pid: pid, r: r, turn: &fakeTurn{}, started: true})
	r.wait(t)
	<-entered

	count := sup.Leftovers(t.Context(), notLive)
	for _, d := range count.Dispatches {
		assert.NotEqual(t, id, d.ID, "a scope the node is still emptying after its end is no leftover")
	}
	assert.Contains(t, strings.Join(count.Uncounted, "\n"), id+": the node is emptying its scope after its end")
	_, err = sup.KillScope(t.Context(), id, notLive, true)
	require.ErrorContains(t, err, "the node is emptying its scope after its end")

	letGo()
	sup.settle()
	assert.Equal(t, 1, scopes.killed(), "the node's own kill after the end (D2a) is unchanged")
	assert.Empty(t, sup.Leftovers(t.Context(), notLive).Dispatches, "nothing is left once the node emptied it")
}

// Scenario (review round 1 of PR #1743, P1): the count's command is the kernel's name of the process
// (/proc/<pid>/comm, at most 15 bytes), never its arguments: a process whose 15-byte name is the start of a longer
// argv[0], as one that set its title, is listed by that name alone.
func TestReviewD5CommandUsesOnlyKernelProcessName(t *testing.T) {
	t.Parallel()

	sleep, err := exec.LookPath("sleep")
	require.NoError(t, err)
	link := filepath.Join(t.TempDir(), "hypomnema-worker")
	require.NoError(t, os.Symlink(sleep, link))
	cmd := exec.Command(link, "60") //nolint:noctx,gosec // the test's own link to sleep; it must outlive the call
	cmd.Args[0] = "hypomnema-worker synthetic-tail"
	require.NoError(t, cmd.Start())
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "comm"))
	require.NoError(t, err)
	require.Equal(t, "hypomnema-worke", strings.TrimSpace(string(comm)))

	p, ok := describe(cmd.Process.Pid)
	require.True(t, ok)
	assert.Equal(t, "hypomnema-worke", p.Command)
}
