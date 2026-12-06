package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const neverStartedFile = "never-started"

func tempEnv(env []string, dir string) []string {
	env = slices.DeleteFunc(env, func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return key == "TMPDIR" || key == "TEMP" || key == "TMP" || key == "GOTMPDIR"
	})

	return append(env, "TMPDIR="+dir, "TEMP="+dir, "TMP="+dir, "GOTMPDIR="+dir)
}

// Stopped says the Dispatch's worker is proven stopped, so what it used may be removed.
func (s *Supervisor) Stopped(id string, missingOK bool) bool {
	return s.CheckStopped(id, missingOK) == nil
}

// CheckStopped is Stopped as the node's cleanup asks it: nil when the worker is proven stopped, else an
// diskguard.ErrInUse, a diskguard.ErrStopUnproven that says why when the Dispatch ended but its stop is not proven
// (issue #1705, D3).
func (s *Supervisor) CheckStopped(id string, missingOK bool) error {
	return stopErr(s.stopped(id, missingOK, false))
}

// stopErr is the error of what stopped found: nil for a proven stop, else ErrInUse, or ErrStopUnproven with why.
func stopErr(ok bool, why string, _ bool) error {
	switch {
	case ok:
		return nil
	case why != "":
		return fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, why)
	default:
		return diskguard.ErrInUse
	}
}

// stopped says, reading only, whether the Dispatch's worker is proven stopped, and why not when it ended but its stop
// is not proven; held says the proof is (b2), an adopted worker's verified holder found alone in its scope, which
// the real CleanTemp keeps in the stop record before it stops the holder (issue #1705, I4). withoutLaunching judges
// a Dispatch as if its launching marker were gone, as CleanTemp removes it from one that never started, for a dry
// run that removes nothing (issue #1472).
//
// A Dispatch whose shim recorded its PID is judged only by N3 of the joint design for issues #1546 and #1548, as
// issue #1705's D3 states it (shim.Proof): another boot; or, on a node with scopes, the shim, its group and its
// session gone and the Dispatch's verified scope empty or gone (b1), or holding only the adopted worker's verified
// holder over its whole subtree (b2). A stop record a kill of the verified scope kept stands for the scope part of
// (b), the rest still checked (stopProof). On a node without scopes nothing but another boot proves it (the owner's
// strict rule of 2026-12-02).
//
// Whatever proves the stop, a live process that carries the Dispatch's tag keeps it (issue #1705, D4 and I3); a
// process without the tag proves nothing.
func (s *Supervisor) stopped(id string, missingOK, withoutLaunching bool) (ok bool, why string, held bool) {
	ok, why, held = s.proven(id, missingOK, withoutLaunching)
	if !ok {
		return false, why, false
	}

	if pids := s.tagged(id)[id]; len(pids) > 0 {
		return false, fmt.Sprintf("a live process carries the Dispatch's tag (%s): pid %d", DispatchTag, pids[0]),
			false
	}

	return true, why, held
}

// proven is stopped without the look for the Dispatch's tag.
func (s *Supervisor) proven(id string, missingOK, withoutLaunching bool) (ok bool, why string, held bool) {
	if s.get(id) != nil {
		return false, "", false
	}

	dir := s.dir(id)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if !missingOK {
			return false, "run directory is missing", false
		}
		parent := filepath.Dir(dir)
		_, parentErr := os.Lstat(parent)

		return diskguard.RealDir(parent) || errors.Is(parentErr, os.ErrNotExist), "", false
	}

	if !diskguard.RealDir(dir) {
		return false, "", false
	}

	// A run directory the GC freed was proven stopped before its files went (CleanRunDir, issues #2099, #2112).
	if trimmedProof(dir, id) {
		return true, "", false
	}

	pidFile := filepath.Join(dir, shim.PIDFile)
	if info, err := os.Lstat(pidFile); err == nil && info.Mode().IsRegular() {
		scope := s.proof(dir, true)
		scope.Adopted = !freshLaunch(dir)
		proven, recorded, recordWhy := stopProof(dir, scope.On)
		if proven {
			return true, "", false
		}

		ok, why := shim.Proof(dir, scope)
		if ok {
			return true, "", scope.Holder > 0
		}

		// What the record says keeps it, when the live look finds no proof either: a kill never seen empty, say.
		if recorded {
			why = recordWhy
		}

		return false, why, false
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, "", false
	}

	info, err := os.Lstat(filepath.Join(dir, neverStartedFile))
	if err == nil && info.Mode().IsRegular() {
		return true, "", false
	}
	for _, name := range []string{shim.LaunchingFile, shim.ClaimedFile} {
		if name == shim.LaunchingFile && withoutLaunching {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return false, "", false
		}
	}
	info, err = os.Lstat(filepath.Join(dir, shim.PreparingFile))

	return err == nil && info.Mode().IsRegular(), "", false
}

// CleanTemp removes the Dispatch's temp directory once its worker is proven stopped (stopped). A dry run only reads.
// The real one, when the proof is (b2), keeps it first in the stop record, through a temporary file and a rename,
// then stops the verified holder, and only then removes the directory: a later check of the same Dispatch, as
// worktree removal or the pnpm prune makes, finds the proof in the record once the holder and its scope are gone
// (issue #1705, I4 and I5). A record it cannot keep stops nothing and removes nothing. A node stopped between the
// record and the holder's stop is finished by the next real call, which confirms from the record; stopping a holder
// already stopped does nothing.
func (s *Supervisor) CleanTemp(ctx context.Context, id string) error {
	return s.removeDispatchPath(ctx, id, filepath.Join(s.dir(id), "tmp"))
}

// CleanRunDir frees a settled Dispatch's run directory (<home>/run/<dspID>) once its worker is proven stopped, with
// the same stop proof, holder stop, mount safety and dry run as CleanTemp (act_runner runner.go:175-289; issue
// #2082). It keeps the directory with two marks (daemon.FreedRunEntries): the journal's sent mark, written when the
// forwarder had not, since a freed journal has nothing more to send, and shim.TrimmedFile, written synced right
// after the proof and before anything goes. exit.json is neither required nor kept: once statedb.End has persisted
// the final report and the Dispatch is no longer held live, no live reader needs it, and never-started or prior-boot
// crashed Dispatches have no exit.json yet must still be reclaimable (issue #2112). A later check of the same
// Dispatch reads the mark as its proof (proven): a worktree's removal checks every Dispatch the control plane
// accepted there and takes a missing run directory for one not proven stopped, so removing the whole directory kept
// the worktree forever (issue #2099). A live process with the Dispatch's tag still keeps it (stopped).
func (s *Supervisor) CleanRunDir(ctx context.Context, id string) error {
	if !platform.IsID("dsp", id) {
		return fmt.Errorf("not a Dispatch id: %q", id)
	}
	dir := s.dir(id)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	var why string
	var markErr error
	proven := false
	err := diskguard.RemoveManagedChildren(ctx, dir, s.Home, daemon.FreedRunEntries(), func() bool {
		if proven {
			return s.get(id) == nil
		}
		if !s.stoppedForRemoval(ctx, id, &why) {
			return false
		}
		if !diskguard.DryRun(ctx) {
			if markErr = markFreed(dir, id); markErr != nil {
				return false
			}
		}
		proven = true
		return true
	})
	switch {
	case markErr != nil:
		return markErr
	case why != "" && errors.Is(err, diskguard.ErrInUse):
		return fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, why)
	}

	return err
}

// trimmedProof says dir holds a valid trim mark written by CleanRunDir for id alongside its sent mark (issues #2099,
// #2112). A hand-placed empty file, symlink, or mismatched record is rejected. If shim.PIDFile is still present (a
// half-freed crash or forged marker), the mark is trusted only when the boot changed or the shim's session is gone.
func trimmedProof(dir, id string) bool {
	if !transcript.Sent(dir) {
		return false
	}
	record, ok := shim.ReadTrimmed(dir, id)
	if !ok {
		return false
	}
	if _, err := os.Lstat(filepath.Join(dir, shim.PIDFile)); !errors.Is(err, os.ErrNotExist) {
		if boot, err := shim.ProofBootID(); err == nil && boot != "" && record.BootID != "" && record.BootID != boot {
			return true
		}
		return shim.SessionGone(dir)
	}
	return true
}

// markFreed writes a freed run directory's marks, each synced through a temporary file and a rename: the journal's
// sent mark when the forwarder has not written it, then shim.TrimmedFile with the Dispatch's identity and boot.
func markFreed(dir, id string) error {
	if !transcript.Sent(dir) {
		if err := writeSynced(dir, transcript.SentFile, nil); err != nil {
			return err
		}
	}

	boot, _ := shim.ProofBootID()
	raw, err := json.Marshal(shim.Trimmed{DispatchID: id, BootID: boot})
	if err != nil {
		return err
	}

	return writeSynced(dir, shim.TrimmedFile, raw)
}

func (s *Supervisor) removeDispatchPath(ctx context.Context, id, path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	// why is what keeps a Dispatch whose stop is not proven, for the cleanup's report.
	var why string
	err := diskguard.RemoveManagedTree(ctx, path, s.Home, path, func() bool {
		return s.stoppedForRemoval(ctx, id, &why)
	})
	if why != "" && errors.Is(err, diskguard.ErrInUse) {
		return fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, why)
	}

	return err
}

// stoppedForRemoval says, right before what the Dispatch used goes, that its worker is proven stopped, and why not in
// why: a Dispatch that never started has its launching marker removed first (a dry run judges it as if gone), and a
// real call stops an adopted worker's verified holder left alone in its scope, its proof kept first (stopHolder).
func (s *Supervisor) stoppedForRemoval(ctx context.Context, id string, why *string) bool {
	dir, err := diskguard.OpenRealDir(s.dir(id))
	if err != nil {
		return false
	}
	defer dir.Close() //nolint:errcheck // directory handle
	withoutLaunching := false
	if info, err := dir.Lstat(shim.PreparingFile); err == nil && info.Mode().IsRegular() && s.get(id) == nil {
		if diskguard.DryRun(ctx) {
			withoutLaunching = true
		} else if err := dir.Remove(shim.LaunchingFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	var ok, held bool
	ok, *why, held = s.stopped(id, false, withoutLaunching)
	if !ok || diskguard.DryRun(ctx) {
		return ok
	}

	return s.stopHolder(ctx, id, held, why)
}

// stopHolder stops the verified holder of a Dispatch whose stop is proven, if it still runs: when held, the proof is
// (b2), kept first in the stop record; a record that cannot be kept stops nothing and says why.
func (s *Supervisor) stopHolder(ctx context.Context, id string, held bool, why *string) bool {
	dir := s.dir(id)
	if held {
		if err := writeStopRecord(dir, proofHolderOnly); err != nil {
			*why = "only the holder is left in the scope, but the proof cannot be kept: " + diskguard.FailureReason(err)
			s.Logger.WarnContext(ctx, "the holder of a stopped worker's scope is kept: its proof could not be kept",
				slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", id),
				slog.String("error", err.Error()))

			return false
		}
	}

	memlimit.StopHolder(dir)

	return true
}
