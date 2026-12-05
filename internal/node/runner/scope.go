package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// scopeOps is how a stop proves a worker ended in its scope (N3 (b) of the joint design for issues #1546 and #1548)
// and kills what is left there (N4): the host's cgroups, or a test's.
type scopeOps interface {
	// on says the node runs its workers in scopes of the workers' slice.
	on() bool
	// held is the scope an adopted worker's holder is in, and the holder's pid (memlimit.Held).
	held(dir string) (string, int)
	// named is the cgroup of the Dispatch's scope, found by its unit's name (memlimit.Limit.ScopeDir).
	named(ctx context.Context, id string) (string, error)
	// kill kills every process of the scope (memlimit.KillScope).
	kill(dir string) error
}

// hostScopes are the host's scopes, as the Supervisor's Memory makes them.
type hostScopes struct{ limit memlimit.Limit }

func (h hostScopes) on() bool { return h.limit.On() }

func (hostScopes) held(dir string) (string, int) { return memlimit.Held(dir) }

func (h hostScopes) named(ctx context.Context, id string) (string, error) {
	return h.limit.ScopeDir(ctx, id)
}

func (hostScopes) kill(dir string) error { return memlimit.KillScope(dir) }

func (s *Supervisor) scopeOps() scopeOps {
	if s.scopes != nil {
		return s.scopes
	}

	return hostScopes{limit: s.Memory}
}

// proof is what a stop of the worker in dir may take as proof from its scope that it ended: none on a node without
// scopes (the owner's strict rule, 2026-12-02); an adopted worker's holder's scope (memlimit.Held); else the scope its
// shim recorded.
func (s *Supervisor) proof(dir string, adopted bool) shim.Scope {
	ops := s.scopeOps()
	if !ops.on() {
		return shim.Scope{}
	}

	scope := shim.Scope{On: true}
	if adopted {
		scope.Dir, scope.Holder = ops.held(dir)
	}

	return scope
}

// killScope kills every process left in the worker's verified scope (verifiedScope) and returns that scope; empty
// when it found none or killed nothing. Without such a scope, nothing is killed, and the owner's command ends the
// stop.
func (s *Supervisor) killScope(ctx context.Context, w *Worker) string {
	if !s.scopeOps().on() {
		return ""
	}

	dir, err := s.verifiedScope(ctx, w)
	if err != nil {
		s.Logger.WarnContext(ctx, "a stop that could not be confirmed found no scope of the Dispatch to kill",
			slog.String("event", "node.stop_unconfirmed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))

		return ""
	}

	// A release after the lookup wins: once Release dropped the worker no scope is killed for it, and Release waits
	// for a kill already being written.
	if !s.emptyScope(ctx, w, dir, "a stop that could not be confirmed", func() bool { return s.get(w.id) == w }) {
		return ""
	}

	return dir
}

// verifiedScope is the worker's verified scope: for an adopted worker the one its holder is in (memlimit.Held), else
// the one named for its Dispatch (memlimit.Limit.ScopeDir), and either only when it is the Dispatch's own in the
// workers' slice (memlimit.OwnScope); never a path a file recorded (N4 of the joint design for issues #1546 and
// #1548).
func (s *Supervisor) verifiedScope(ctx context.Context, w *Worker) (string, error) {
	dir, _, err := s.verifiedScopeOf(ctx, w.id, w.dir, w.adopted)

	return dir, err
}

// verifiedScopeOf is verifiedScope for the Dispatch id whose run directory is runDir, adopted or not, with the pid
// of the holder in it, 0 for none.
func (s *Supervisor) verifiedScopeOf(ctx context.Context, id, runDir string, adopted bool) (string, int, error) {
	ops := s.scopeOps()

	var dir string
	var holder int
	var err error
	if adopted {
		dir, holder = ops.held(runDir)
	} else {
		dir, err = ops.named(ctx, id)
	}

	switch {
	case err != nil:
		return "", 0, err
	case dir == "":
		return "", 0, errors.New("no holder keeps the scope of the Dispatch")
	case !memlimit.OwnScope(dir, id):
		return "", 0, fmt.Errorf("%s is not the Dispatch's own scope", dir)
	}

	return dir, holder, nil
}

// scopeEmptyWait bounds the wait, after a scope's kill, for the scope to be empty: as long as a stop waits for its
// proof after its own kill (the shim's proofWait).
const scopeEmptyWait = 2 * time.Second

// emptyScope is the one kill of a Dispatch's verified scope dir, for every caller (N4 of the joint design for issues
// #1546 and #1548, which issue #1705 reuses for D2a and D2c): the scope's count of kills for memory is read first, as
// the kill may take the scope away (runc, libcontainer/process_linux.go:800-832 at 7403426c0f95), then every process
// of the scope and its descendants is killed with cgroup.kill (t3code's AgentScope.kill,
// apps/server/src/process/agentScope.ts:371-428 at 4374266d290a; Nomad's process wrangler,
// client/lib/proclib/wrangler.go:67-86 at e69216abad09), and the scope is waited on until its subtree reads
// "populated 0" or it is gone. That proof is kept in the run directory's stop record (writeStopRecord); before the
// kill, the record says the scope was killed and not yet seen empty, so a kill whose proof never follows, a scope
// still populated past the wait or a node stopped before the proof, keeps the Dispatch's temp directory rather than
// let a later cleanup take the shim's group for proof (review round 1 of PR #1731). A kill whose record cannot be
// written is not made. mine says, under the worker's killMu, that the kill is still the caller's to write; why names
// the caller in the log. It says whether the kill was written.
func (s *Supervisor) emptyScope(ctx context.Context, w *Worker, dir, why string, mine func() bool) bool {
	ops := s.scopeOps()

	w.killMu.Lock()
	if !mine() {
		w.killMu.Unlock()

		return false
	}

	if err := writeStopRecord(w.dir, proofScopeKilled); err != nil {
		w.killMu.Unlock()
		s.Logger.WarnContext(ctx, "the scope of "+why+" is not killed: its stop record could not be written",
			slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))

		return false
	}

	s.readScope(w, dir)
	err := ops.kill(dir)
	w.killMu.Unlock()

	// A scope already gone has nothing left to kill: systemd removes a scope with its last process.
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.Logger.WarnContext(ctx, "could not kill the scope of "+why,
			slog.String("event", "node.scope_kill_failed"), slog.String("dispatch_id", w.id),
			slog.String("cgroup", dir), slog.String("error", err.Error()))

		return false
	}

	s.Logger.InfoContext(ctx, "killed the scope of "+why,
		slog.String("event", "node.scope_killed"), slog.String("dispatch_id", w.id), slog.String("cgroup", dir))

	if !scopeEmptied(dir) {
		s.Logger.WarnContext(ctx, "the scope of "+why+" still holds a process after its kill; no proof is kept",
			slog.String("event", "node.scope_not_empty"), slog.String("dispatch_id", w.id), slog.String("cgroup", dir))

		return true
	}

	// An interruption or a failed rename here leaves the record of the kill alone: a later cleanup keeps the
	// Dispatch's temp directory and says why (the design's P2 note).
	if err := writeStopRecord(w.dir, proofScopeEmptied); err != nil {
		s.Logger.WarnContext(ctx, "the scope of "+why+" was emptied, but its proof could not be kept",
			slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))
	}

	return true
}

// scopeEmptied waits, up to scopeEmptyWait, for a killed scope to hold no live process over its whole subtree, or to
// be gone (memlimit.ScopeEmpty with no holder: the kill killed the holder too).
func scopeEmptied(dir string) bool {
	deadline := time.Now().Add(scopeEmptyWait)

	for {
		if empty, err := memlimit.ScopeEmpty(dir, 0); err == nil && empty {
			return true
		}

		if !time.Now().Before(deadline) {
			return false
		}

		time.Sleep(25 * time.Millisecond)
	}
}

// heldScope is the scope an adopted worker's holder is in, and the holder's pid, while the holder runs; empty and 0
// for any other worker.
func (s *Supervisor) heldScope(w *Worker) (string, int) {
	if !w.adopted || !s.scopeOps().on() {
		return "", 0
	}

	return s.scopeOps().held(w.dir)
}

// emptyAfterEnd kills what is left in the verified scope of a worker whose end is confirmed and reported: processes
// that left the shim's tree, or that an older shim, which did not drain its tree, left behind (issue #1705, D2a). The
// report is not held back for it (the owner's decision I1 of 2026-12-02, as t3code stops a run's scope after its exit
// without blocking, apps/server/src/process/agentScope.ts:371-388 at 4374266d290a; Nomad kills a task's cgroup at
// its stop, client/lib/proclib/wrangler.go:83-84 at e69216abad09). held is an adopted worker's scope and holder its
// holder's pid: a scope where only the holder is left over the whole subtree is not killed, and the holder is left
// for the cleanup that proves it (D3 (b2) and I4). A worker released before its end was read kills nothing: a release
// is no proof.
func (s *Supervisor) emptyAfterEnd(ctx context.Context, w *Worker, held string, holder int) {
	if !s.scopeOps().on() || ctx.Err() != nil || w.spared() {
		s.setEmptying(w, false)

		return
	}

	s.ending.Go(func() {
		defer s.setEmptying(w, false)

		lookup := context.WithoutCancel(ctx)

		dir := held
		if !w.adopted {
			dir, _ = s.scopeOps().named(lookup, w.id)
			holder = 0
		}

		// A scope already gone, as systemd removes one with its last process, leaves nothing to kill.
		if dir == "" || !memlimit.OwnScope(dir, w.id) || ctx.Err() != nil || w.spared() {
			return
		}

		// Only a scope still populated after the end is killed, as t3code stops only such a scope; an empty one, as
		// after a stop's kill, gives its proof as it is. One where only the adopted worker's holder is left keeps it:
		// the cleanup proves it and stops the holder (I4).
		if empty, err := memlimit.ScopeEmpty(dir, 0); err == nil && empty {
			if err := writeStopRecord(w.dir, proofScopeEmptied); err != nil {
				s.Logger.WarnContext(lookup, "the scope of an ended worker is empty, but its proof could not be kept",
					slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
					slog.String("error", err.Error()))
			}

			return
		}

		if alone, err := memlimit.ScopeEmpty(dir, holder); holder > 0 && err == nil && alone {
			return
		}

		s.emptyScope(lookup, w, dir, "an ended worker", func() bool { return ctx.Err() == nil && !w.spared() })
	})
}

// scopeEvery is how often a worker's scope's memory.events is read while it runs.
const scopeEvery = time.Second

// watchScope keeps a worker in its scope of the workers' slice and reads that scope's kills for memory while it runs
// (issue #1313). A worker an earlier daemon started outside the slice, before the node limited its workers or before
// it updated itself, is moved into its own scope there (memlimit.Limit.Adopt), so no worker runs outside the
// ceiling; one this daemon started is already in it. A move that fails is logged and not tried again.
func (s *Supervisor) watchScope(ctx context.Context, w *Worker) {
	if !s.Memory.On() {
		return
	}

	w.mu.Lock()
	pid, tried, dir, due := w.pid, w.scopeTried, w.scope, time.Since(w.scopeRead) >= scopeEvery
	w.mu.Unlock()

	if pid <= 0 {
		return
	}

	if !tried {
		var err error
		if w.adopted {
			dir, err = s.adoptScope(ctx, w, pid)
		} else {
			dir, err = memlimit.ScopeOf(pid)
		}

		switch {
		case err != nil && w.adopted:
			// An adopted worker that could not be put under the ceiling, or was left frozen, does not run on: it is
			// stopped and fails, saying why (review round 3).
			s.Logger.ErrorContext(ctx, "could not put an adopted worker in its scope of the workers' slice; stopping it",
				slog.String("event", "node.memory_scope_failed"), slog.String("dispatch_id", w.id),
				slog.String("error", err.Error()))

			w.mu.Lock()
			w.uncontained = err.Error()
			w.mu.Unlock()

			w.Report(ctx, s.stopShim(ctx, w, "the worker could not be moved into the workers' slice"))
		case err != nil:
			s.Logger.WarnContext(ctx, "could not put a worker in its scope of the workers' slice",
				slog.String("event", "node.memory_scope_failed"), slog.String("dispatch_id", w.id),
				slog.String("error", err.Error()))
		case w.adopted:
			s.Logger.InfoContext(ctx, "moved an adopted worker into its scope of the workers' slice",
				slog.String("event", "node.memory_scope_adopted"), slog.String("dispatch_id", w.id),
				slog.String("cgroup", dir))
		}

		w.mu.Lock()
		w.scopeTried, w.scope = true, dir
		w.mu.Unlock()
	}

	if dir != "" && (due || !tried) {
		s.readScope(w, dir)
	}
}

// adoptScope moves a worker an earlier daemon started into its scope, with a holder that keeps the scope until the
// cleanup proves the worker's stop (memlimit.Holder; issue #1705, I4): its shim may not count kills for memory
// itself, and the scope is the proof of its stop. The recorded holder, if
// still alive, is included in the move so adoption can resume after a daemon dies.
func (s *Supervisor) adoptScope(ctx context.Context, w *Worker, pid int) (string, error) {
	holder, err := memlimit.StartHolder(w.dir)
	if err != nil {
		s.Logger.WarnContext(ctx, "could not start the holder of an adopted worker's scope",
			slog.String("event", "node.memory_scope_holder_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))
	}

	tree := func() []int {
		pids := shim.Tree(pid)
		if holder.PID > 0 && len(pids) > 0 {
			pids = append(pids, holder.PID)
		}

		return pids
	}

	dir, err := s.Memory.Adopt(ctx, w.id, w.offer.MemoryLimit, tree)
	if dir == "" {
		memlimit.StopHolder(w.dir)
	}

	return dir, err
}

// readScope reads the kills for memory in a worker's scope, keeping the largest count seen.
func (s *Supervisor) readScope(w *Worker, dir string) {
	n, err := memlimit.ScopeOOMKills(dir)

	w.mu.Lock()
	defer w.mu.Unlock()

	w.scopeRead = time.Now()
	if err == nil && n > w.oomKills {
		w.oomKills = n
	}
}

// scopeKills is the kills for memory read in the worker's scope, read once more as it ended: an adopted worker's
// scope is kept by its holder past this read, so a kill its shim did not count is not lost when the worker's last
// process exits (issue #1313, review round 2). The holder is stopped by the cleanup that proves the worker's stop
// (issue #1705, I4), or by a release.
func (s *Supervisor) scopeKills(w *Worker) int64 {
	w.mu.Lock()
	dir := w.scope
	w.mu.Unlock()

	if dir == "" {
		dir = memlimit.HeldScope(w.dir)
	}

	if dir != "" {
		s.readScope(w, dir)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	return w.oomKills
}
