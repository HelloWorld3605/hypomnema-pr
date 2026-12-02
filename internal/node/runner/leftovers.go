package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// DispatchTag is the variable each worker's environment carries with its Dispatch's id (issue #1705, D4), set in the
// worker's spec only, as GitHub's runner sets its tracking id in each step's environment
// (src/Runner.Worker/JobExtension.cs:589-593 at a5af204a8578), Gitea's act_runner in each host step's
// (act/container/host_environment.go:269-274 at ff4f626) and omp in each process it spawns
// (session-processes.ts:4-15 at 211e18d957be). Every process the worker starts inherits it, unless it clears its
// environment. It works one way only: a live process that carries it keeps the Dispatch's temp directory (I3) and
// is counted with what the Dispatch left (D5); a process without it proves nothing, as `env -i`, a clean exec or a
// worker an older node started drops or never had it. Nothing is killed by it: the references kill by their tag, the
// node only keeps.
const DispatchTag = "HYPOMNEMA_DISPATCH_ID"

// tagEnv is env with the Dispatch's tag, once, in place of any the node's or a git host's environment had.
func tagEnv(env []string, id string) []string {
	env = slices.DeleteFunc(env, func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return key == DispatchTag
	})

	return append(env, DispatchTag+"="+id)
}

// tagged lists the live processes that carry the tag of each of ids, with the Supervisor's Tagged; none without it.
func (s *Supervisor) tagged(ids ...string) map[string][]int {
	if s.Tagged == nil || len(ids) == 0 {
		return nil
	}

	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}

	return s.Tagged(set)
}

// uncountedReason is what the count of leftovers cannot see (issue #1705, D5).
const uncountedReason = "untagged processes outside a verified scope: those of a worker an older node started, " +
	"of an adopted worker whose holder is gone, or of one that cleared " + DispatchTag + " from its environment"

// emptyingReason is why a Dispatch whose end the node is still following up is neither counted nor killed by hand:
// the node kills what is left in its scope by itself (D2a).
const emptyingReason = "the node is emptying its scope after its end"

// Leftovers counts what the Dispatches that are not live left running (issue #1705, D5), for the cleanup's dry run.
// Only Dispatches whose run directory is under this node's home are counted, so another node's on the same machine
// and a test's are left out; a Dispatch the Supervisor follows, or that live says the node holds and has not ended,
// is live. A Dispatch whose scope the node may still kill by itself after its end (emptyAfterEnd) is not counted,
// and the count says so: it is no leftover for the owner to stop. For each, the processes of its verified scope and every cgroup under it, its holder left out, and the live
// processes outside the scope that carry its tag, each pid once. It only reads: it never signals and never writes.
func (s *Supervisor) Leftovers(ctx context.Context, live func(id string) bool) daemon.Leftovers {
	count := daemon.Leftovers{Uncounted: []string{uncountedReason}}

	on := s.scopeOps().on()
	if !on {
		count.Uncounted = append(count.Uncounted,
			"processes in scopes: the node runs its workers without memory scopes, so only tagged ones are counted")
	}

	var ids []string
	for _, id := range runDirs(filepath.Join(s.Home, "run")) {
		switch {
		case s.get(id) != nil || live(id):
		case s.isEmptying(id):
			count.Uncounted = append(count.Uncounted, id+": "+emptyingReason)
		default:
			ids = append(ids, id)
		}
	}

	tagged := s.tagged(ids...)
	for _, id := range ids {
		if ctx.Err() != nil {
			count.Uncounted = append(count.Uncounted, "the rest: the count was canceled")

			break
		}

		left := daemon.DispatchLeftovers{ID: id}
		var inScope []daemon.LeftoverProcess
		if on {
			scope, holder, err := s.verifiedScopeOf(ctx, id, s.dir(id), !freshLaunch(s.dir(id)))
			if err == nil {
				left.Scope = filepath.Base(scope)
				inScope, err = scopeProcesses(scope, holder)
				if err != nil {
					count.Uncounted = append(count.Uncounted, fmt.Sprintf("the scope of %s: it cannot be read: %s", id,
						diskguard.FailureReason(err)))
				}
			}
		}

		left.Processes = append(inScope, taggedOutside(inScope, tagged[id])...)
		if len(left.Processes) > 0 {
			count.Dispatches = append(count.Dispatches, left)
		}
	}

	return count
}

// runDirs are the Dispatch ids of the run directories under root, a real directory: each a directory, not a link.
func runDirs(root string) []string {
	if !diskguard.RealDir(root) {
		return nil
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}

	var ids []string
	for _, entry := range entries {
		if entry.IsDir() && platform.IsID("dsp", entry.Name()) {
			ids = append(ids, entry.Name())
		}
	}

	return ids
}

// scopeProcesses describes the live processes of a verified scope and every cgroup under it, but its holder, by pid.
func scopeProcesses(scope string, holder int) ([]daemon.LeftoverProcess, error) {
	pids, err := memlimit.ScopeProcs(scope)
	if err != nil {
		return nil, err
	}

	slices.Sort(pids)

	var out []daemon.LeftoverProcess
	for _, pid := range pids {
		if pid == holder {
			continue
		}

		if p, ok := describe(pid); ok {
			out = append(out, p)
		}
	}

	return out, nil
}

// taggedOutside describes the tagged processes that are not among those of the scope, by pid.
func taggedOutside(inScope []daemon.LeftoverProcess, tagged []int) []daemon.LeftoverProcess {
	tagged = slices.Clone(tagged)
	slices.Sort(tagged)

	var out []daemon.LeftoverProcess
	for _, pid := range slices.Compact(tagged) {
		if slices.ContainsFunc(inScope, func(p daemon.LeftoverProcess) bool { return p.PID == pid }) {
			continue
		}

		if p, ok := describe(pid); ok {
			p.Tagged = true
			out = append(out, p)
		}
	}

	return out
}

// describe is what the count says of a live process; false for one that is gone.
func describe(pid int) (daemon.LeftoverProcess, bool) {
	proc, err := process.NewProcess(int32(pid)) //nolint:gosec // an operating-system process id fits int32
	if err != nil {
		return daemon.LeftoverProcess{}, false
	}

	out := daemon.LeftoverProcess{PID: pid, Command: kernelName(pid)}

	if ms, err := proc.CreateTime(); err == nil && ms > 0 {
		out.Started = time.UnixMilli(ms).UTC()
	}

	if mem, err := proc.MemoryInfo(); err == nil {
		out.RSS = mem.RSS
	}

	return out, true
}

// ScopeKill is what the owner's command found and did in one Dispatch's verified scope (issue #1705).
type ScopeKill struct {
	ID string `json:"id"`
	// Scope is the verified scope's unit; Holder says an adopted worker's holder is in it, left out of Processes, and
	// is killed with it.
	Scope  string `json:"scope"`
	Holder bool   `json:"holder,omitempty"`
	// Processes are the scope's, listed before the kill; Tagged are those outside it that carry the Dispatch's tag,
	// which the command lists and never kills.
	Processes []daemon.LeftoverProcess `json:"processes"`
	Tagged    []daemon.LeftoverProcess `json:"tagged,omitempty"`
	Killed    bool                     `json:"killed"`
	// OOMKills is the scope's count of kills for memory, read before the kill; OOMError why it could not be read.
	OOMKills int64  `json:"oom_kills"`
	OOMError string `json:"oom_error,omitempty"`
	// Proof is what the stop record says after the kill: scope-emptied once the scope was seen empty or gone.
	Proof string `json:"proof,omitempty"`
	// Cleanup is whether the cleanup now takes the Dispatch's stop as proven, and why not.
	Cleanup string `json:"cleanup,omitempty"`
}

// KillScope is the owner's command on one Dispatch (issue #1705; the owner's decision 3, 2026-12-02): it kills the
// Dispatch's verified scope, the one found by its unit's name and checked as its own in the workers' slice
// (memlimit.OwnScope), or an adopted worker's holder's (memlimit.Held), and nothing else. It refuses a Dispatch that
// is live on this node (the Supervisor follows it, or live says the node holds it and it has not ended), one whose
// scope the node may still kill by itself after its end, one with no run directory under this node's home, and one
// with no verified scope. Without yes it says what it would kill and does nothing. With yes it reads the scope's
// kills for memory, then kills the scope with the one kill every caller uses (emptyScope, which reads them again
// first, as runc does, and keeps the proof in the stop record), and says the proof and whether the cleanup now takes
// the stop as proven. Nothing in the daemon calls it: only the owner, by hand.
func (s *Supervisor) KillScope(ctx context.Context, id string, live func(id string) bool, yes bool) (ScopeKill, error) {
	if !platform.IsID("dsp", id) {
		return ScopeKill{}, fmt.Errorf("%q is not a Dispatch id", id)
	}

	if s.get(id) != nil || live(id) {
		return ScopeKill{}, fmt.Errorf("the Dispatch %s is live on this node: its scope is not killed", id)
	}

	if s.isEmptying(id) {
		return ScopeKill{}, fmt.Errorf("%s: %s; its scope is not killed by hand", id, emptyingReason)
	}

	dir := s.dir(id)
	if !diskguard.RealDir(dir) {
		return ScopeKill{}, fmt.Errorf("no run directory of the Dispatch %s under this node's home", id)
	}

	if !s.scopeOps().on() {
		return ScopeKill{}, errors.New("the node runs its workers without memory scopes: there is no verified scope " +
			"to kill")
	}

	adopted := !freshLaunch(dir)
	scope, holder, err := s.verifiedScopeOf(ctx, id, dir, adopted)
	if err != nil {
		return ScopeKill{}, fmt.Errorf("no verified scope of the Dispatch %s: %w", id, err)
	}

	inScope, err := scopeProcesses(scope, holder)
	if err != nil {
		return ScopeKill{}, fmt.Errorf("the scope of the Dispatch %s cannot be read: %w", id, err)
	}

	kill := ScopeKill{
		ID: id, Scope: filepath.Base(scope), Holder: holder > 0, Processes: inScope,
		Tagged: taggedOutside(inScope, s.tagged(id)[id]),
	}
	if !yes {
		return kill, nil
	}

	kill.OOMKills, err = memlimit.ScopeOOMKills(scope)
	if err != nil {
		kill.OOMError = diskguard.FailureReason(err)
	}

	w := &Worker{id: id, dir: dir, adopted: adopted, logger: s.Logger}
	mine := func() bool { return s.get(id) == nil && !s.isEmptying(id) && !live(id) }
	if !s.emptyScope(context.WithoutCancel(ctx), w, scope, "a Dispatch the owner's command named", mine) {
		return kill, errors.New("the scope was not killed: the Dispatch became live, or its stop record or the kill " +
			"could not be written; the node's log says which")
	}

	kill.Killed = true
	if record, err := readStopRecord(dir); err == nil {
		kill.Proof = record.Proof
	}

	kill.Cleanup = "the stop is proven: the next cleanup removes what the Dispatch used"
	if err := s.CheckStopped(id, false); err != nil {
		kill.Cleanup = "still kept: " + strings.TrimPrefix(err.Error(), diskguard.ErrStopUnproven.Error()+": ")
	}

	return kill, nil
}
