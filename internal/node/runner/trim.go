package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// trimmedFile marks a run directory the disk guard trimmed (issue #2079): its worker was proven stopped, then
// everything but its settled markers and this one went. It stands for the proof the removed files held, as
// neverStartedFile does for a Dispatch that never started, so a later check of the same Dispatch, as a worktree's
// removal makes for every Dispatch the control plane accepted, still finds it stopped; a live process with the
// Dispatch's tag still keeps it (stopped).
const trimmedFile = "trimmed"

// trimKept are the entries a trimmed run directory keeps: the shim's exit, the forwarder's mark that the journal was
// sent, which keeps the forwarder from reading it again, and the trim's own mark. Each is a few bytes.
var trimKept = []string{shim.ExitFile, transcript.SentFile, trimmedFile}

// settledRun says the run directory dir is settled and not trimmed yet: its shim wrote its exit, its transcript was
// sent, and it holds more than trimKept. The time is the exit's, when the Dispatch settled here.
func settledRun(dir string) (settled os.FileInfo, ok bool) {
	if !diskguard.RealDir(dir) || !transcript.Sent(dir) {
		return nil, false
	}
	exit, err := os.Lstat(filepath.Join(dir, shim.ExitFile))
	if err != nil || !exit.Mode().IsRegular() {
		return nil, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	for _, entry := range entries {
		if !slices.Contains(trimKept, entry.Name()) {
			return exit, true
		}
	}
	return nil, false
}

// SettledRuns are the run directories the disk guard may trim (issue #2079): each one's Dispatch is not one the
// Supervisor follows, its shim wrote exit.json and its journal was sent (sent.done), and it is not trimmed yet. The
// node's state, which the daemon reads, says which of them it still holds.
func (s *Supervisor) SettledRuns() []daemon.SettledRun {
	var runs []daemon.SettledRun
	for _, id := range runDirs(filepath.Join(s.Home, "run")) {
		if s.get(id) != nil {
			continue
		}
		if exit, ok := settledRun(s.dir(id)); ok {
			runs = append(runs, daemon.SettledRun{ID: id, Settled: exit.ModTime()})
		}
	}
	return runs
}

// TrimRun frees a settled Dispatch's run directory (issue #2079): once its worker is proven stopped, as CleanTemp
// proves it, it marks the directory trimmed, synced, and removes every entry but trimKept, its journal and its temp
// directory with the rest. A Dispatch the Supervisor follows, one whose directory is not settled, and one whose stop
// is not proven keep everything (diskguard.ErrInUse, or diskguard.ErrStopUnproven saying why). An adopted worker's
// holder left alone in its scope is stopped first, with its proof kept, as CleanTemp stops it.
func (s *Supervisor) TrimRun(ctx context.Context, id string) error {
	if !platform.IsID("dsp", id) || s.get(id) != nil {
		return diskguard.ErrInUse
	}
	dir := s.dir(id)
	if _, ok := settledRun(dir); !ok {
		return diskguard.ErrInUse
	}

	ok, why, held := s.stopped(id, false, false)
	if diskguard.DryRun(ctx) {
		return stopErr(ok, why, false)
	}
	if ok && held {
		if !s.stopHolder(ctx, id, held, &why) {
			return stopErr(false, why, false)
		}
		ok, why, held = s.stopped(id, false, false)
	}
	if !ok || held {
		return stopErr(false, why, false)
	}

	if err := writeSynced(dir, trimmedFile, nil); err != nil {
		return err
	}

	err := diskguard.RemoveManagedChildren(ctx, dir, s.Home, trimKept, func() bool {
		return s.get(id) == nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	return err
}
