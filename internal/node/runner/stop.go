package runner

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// stopShim asks the worker's shim to stop it (shim.StopWith), with what its scope may prove.
func (s *Supervisor) stopShim(ctx context.Context, w *Worker, reason string) error {
	return shim.StopWith(ctx, w.socketDir, reason, s.proof(w.dir, w.adopted))
}

// Stop sends the turn's interrupt and closes the worker's input; one still
// alive after stopGrace is killed. A turn with no interrupt is killed at once.
func (s *Supervisor) Stop(id string) {
	if bridgeDir := bridge.Dir(s.dir(id)); bridge.AskHoldEnabled(bridgeDir) {
		bridge.WithdrawOpen(bridgeDir)
	}

	w := s.get(id)
	if w == nil {
		_ = shim.RevokeLaunch(s.dir(id))
		return
	}

	w.mu.Lock()
	already := w.stopping
	w.stopping = true
	confirming := w.confirming
	w.mu.Unlock()

	// A worker whose end is not confirmed is killed again at each stop asked (N1 of the joint design for issues
	// #1546 and #1548); the latch guards only the first interrupt.
	if confirming {
		s.confirmStop(w)

		return
	}

	if already {
		return
	}

	interrupt := w.turn.Interrupt()
	if interrupt == nil {
		w.Report(context.Background(), s.stopShim(context.Background(), w, "the worker was asked to stop"))

		return
	}

	_ = shim.Send(context.Background(), w.socketDir, interrupt, []byte(shim.CloseLine))

	time.AfterFunc(stopGrace, func() {
		if s.get(id) == w {
			w.Report(context.Background(), s.stopShim(context.Background(), w, "the worker did not exit after an interrupt"))
		}
	})
}

// confirmStop retries the stop of a worker whose end is not confirmed, away from the caller, one at a time. When
// the retried stop still cannot prove the worker gone, what is left in the Dispatch's verified scope is killed with
// cgroup.kill, the scope's count of kills for memory read first, and the stop is tried once more, which proves it
// once the scope is empty (N4 of the joint design for issues #1546 and #1548: t3code's AgentScope.kill,
// apps/server/src/process/agentScope.ts:371-428 at 4374266d290a; Nomad's process wrangler at a task's stop,
// client/lib/proclib/wrangler.go:67-86 at e69216abad09; runc reads the OOM count before it kills,
// libcontainer/process_linux.go:800-832 at 7403426c0f95). It runs only for a stop asked, never on Release.
func (s *Supervisor) confirmStop(w *Worker) {
	if !w.retrying.CompareAndSwap(false, true) {
		return
	}

	go func() {
		defer w.retrying.Store(false)

		ctx := context.Background()
		const reason = "the worker was asked to stop"

		w.Report(ctx, s.stopShim(ctx, w, reason))

		if exit, done, _ := shim.ReadExit(w.dir); (done && !exit.Unconfirmed) || s.get(w.id) != w {
			return
		}

		// The stop proves the scope empty with the scope found before the kill: the kill takes an adopted worker's
		// holder with it, after which no holder names the scope (review round 1 of PR #1731).
		if dir := s.killScope(ctx, w); dir != "" {
			w.Report(ctx, shim.StopWith(ctx, w.socketDir, reason, shim.Scope{On: true, Dir: dir}))
			s.keepProof(ctx, w, dir)
		}
	}()
}

// keepProof rewrites the stop record as scope-emptied once a stop that followed a kill of the verified scope dir is
// confirmed and finds that scope empty or gone: the scope may empty only after the kill's own wait, while the stop
// waits for its proof, and no holder names an adopted worker's scope any more (review round 2 of PR #1731).
func (s *Supervisor) keepProof(ctx context.Context, w *Worker, dir string) {
	if dir == "" {
		return
	}

	if exit, done, _ := shim.ReadExit(w.dir); !done || exit.Unconfirmed {
		return
	}

	if empty, err := memlimit.ScopeEmpty(dir, 0); err != nil || !empty {
		return
	}

	if err := writeStopRecord(w.dir, proofScopeEmptied); err != nil {
		s.Logger.WarnContext(ctx, "a confirmed stop found its scope empty, but its proof could not be kept",
			slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))
	}
}

// Release kills the worker and forgets it, reporting nothing. It returns once
// the worker's journal reader has, so nothing of the worker is reported
// after it (Omnara's closeOutputWatch cancels its reader and waits for it to
// be done). The reader never calls Release: its reports are queued, not
// answered. The shim is reached at its private socket, so a worker no daemon follows
// is killed too.
func (s *Supervisor) Release(id string) {
	w, emptying := s.dropForRelease(id)
	dir := s.dir(id)

	if bridgeDir := bridge.Dir(dir); bridge.AskHoldEnabled(bridgeDir) {
		bridge.WithdrawOpen(bridgeDir)
	}

	if w != nil {
		// A retried stop's kill in flight ends first; none starts once the worker is dropped (killScope).
		w.killMu.Lock()
		w.released.Store(true)
		if w.cancel != nil {
			w.cancel()
		}
		w.killMu.Unlock()
		if w.done != nil {
			<-w.done
		}
	}

	if emptying != nil && emptying != w {
		// D2a may still be looking up or killing the ended worker's scope: mark and cancel it under killMu so a kill
		// already being written finishes first and none starts after Release (issue #1734, I2).
		emptying.killMu.Lock()
		emptying.released.Store(true)
		if emptying.cancel != nil {
			emptying.cancel()
		}
		emptying.killMu.Unlock()
		if emptying.done != nil {
			<-emptying.done
		}
	}

	// A shim that listens is asked to stop its worker's whole tree; one that never did has its launch revoked.
	if _, err := os.Stat(filepath.Join(dir, shim.SocketFile)); err == nil {
		_ = shim.StopWith(context.Background(), s.socketDir(id), "the worker was released",
			s.proof(dir, w == nil || w.adopted))
	} else {
		_ = shim.RevokeLaunch(dir)
	}

	memlimit.StopHolder(dir)
}
