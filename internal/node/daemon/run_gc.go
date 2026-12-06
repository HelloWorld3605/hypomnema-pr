package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const (
	// defaultRunDirRetention is how long settled Dispatch run directories are kept before TTL eviction
	// (act_runner config.example.yaml:12-18,62-73; issue #2082).
	defaultRunDirRetention = 7 * 24 * time.Hour
	// defaultRunDirMaxBytes is the total size budget for settled Dispatch run directories before oldest-first
	// eviction (act_runner config.example.yaml:12-18; issue #2082).
	defaultRunDirMaxBytes int64 = 1 << 30
	// transcriptSentDone is internal/node/transcript's completion marker, so size-cap eviction does not
	// delete a recent Dispatch's journal before the forwarder finishes sending it.
	transcriptSentDone = transcript.SentFile
)

// FreedRunEntries are what a run directory the GC freed keeps (runner's CleanRunDir; issues #2099, #2112): its trim
// mark, which stands for its stop proof, and the journal's sent mark, which keeps the transcript forwarder away.
// exit.json is intentionally neither required nor kept: once statedb.End persists the final report and the Dispatch is
// no longer held live, no live reader needs it, and never-started or prior-boot crashed Dispatches have none.
func FreedRunEntries() []string { return []string{shim.TrimmedFile, transcriptSentDone} }

// trimmedRun says the run directory dir has a valid trim mark for id: its freeing began, after its worker was proven
// stopped (issues #2099, #2112).
func trimmedRun(dir, id string) bool {
	_, ok := shim.ReadTrimmed(dir, id)
	return ok
}

// freedRun says the run directory dir was freed already: it holds its trim mark and nothing but FreedRunEntries. One
// whose freeing stopped half-way still holds more, and the next pass finishes it (cleanRunDirs).
func freedRun(dir, id string) bool {
	if !trimmedRun(dir, id) {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !slices.Contains(FreedRunEntries(), entry.Name()) {
			return false
		}
	}
	return true
}

type runDirCandidate struct {
	id         string
	path       string
	modTime    time.Time
	bytes      int64
	unsentLogs bool
}

// cleanRunDirs removes settled Dispatch run directories (<nodeHome>/run/<dspID>) older than the retention TTL
// or exceeding the total size budget (oldest first), only for directories matching the dsp_* ID pattern whose
// worker is proven stopped and whose managed worktree is no longer on disk (act_runner runner.go:175-289,
// config.example.yaml:12-18,62-73; issue #2082).
func (d *Daemon) cleanRunDirs(ctx context.Context, r *CleanupReport, keptWorktreeDispatches map[string]struct{}) {
	if d.cfg.Maintenance.CleanRunDir == nil || d.cfg.Maintenance.ShimRoot == "" {
		return
	}
	held, err := d.db.List(ctx)
	if err != nil {
		d.cleanupWarning(ctx, d.cfg.Maintenance.ShimRoot, err)
		r.notLookedAt(ClassDispatchRun, "the node's state could not be read")
		return
	}
	retention := d.cfg.Maintenance.RunDirRetention
	if retention <= 0 {
		retention = defaultRunDirRetention
	}
	maxBytes := d.cfg.Maintenance.RunDirMaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultRunDirMaxBytes
	}
	now := time.Now()
	if d.cfg.Maintenance.Now != nil {
		now = d.cfg.Maintenance.Now()
	}

	// half are run directories whose freeing began and stopped half-way: their marks, written first, made them look
	// new, so neither the retention nor the size budget would pick them. They were chosen already: the pass finishes
	// them first, whatever their age, and counts them in no budget (review round 1 of PR #2090).
	var half, candidates []runDirCandidate
	for _, id := range listedDirs(d.cfg.Maintenance.ShimRoot, "dsp") {
		if ctx.Err() != nil {
			return
		}
		if slices.ContainsFunc(held, func(h statedb.Dispatch) bool {
			return h.ID == id && h.State != statedb.StateEnded
		}) {
			continue
		}
		if _, kept := keptWorktreeDispatches[id]; kept {
			continue
		}
		dir := filepath.Join(d.cfg.Maintenance.ShimRoot, id)
		if freedRun(dir, id) {
			continue
		}
		if trimmedRun(dir, id) {
			half = append(half, runDirCandidate{id: id, path: dir, bytes: runDirSize(ctx, dir)})
			continue
		}
		if d.runDirWorktreePresent(dir) {
			continue
		}
		modTime, ok := runDirModTime(dir)
		if !ok {
			continue
		}
		bytes := runDirSize(ctx, dir)
		candidates = append(candidates, runDirCandidate{
			id:         id,
			path:       dir,
			modTime:    modTime,
			bytes:      bytes,
			unsentLogs: hasUnsentJournal(dir),
		})
	}

	for _, c := range append(half, selectRunDirsToRemove(candidates, now, retention, maxBytes)...) {
		if ctx.Err() != nil {
			return
		}
		err := d.cfg.Maintenance.CleanRunDir(ctx, c.id)
		d.outcome(ctx, r, ClassDispatchRun, c.id, c.path, c.bytes, err)
	}
}

// selectRunDirsToRemove picks settled run directories to remove: first any older than retention, then the
// oldest remaining directories (whose transcripts have been sent) until total retained bytes fit maxBytes.
func selectRunDirsToRemove(
	candidates []runDirCandidate, now time.Time, retention time.Duration, maxBytes int64,
) []runDirCandidate {
	sorted := slices.Clone(candidates)
	slices.SortFunc(sorted, func(a, b runDirCandidate) int {
		if c := a.modTime.Compare(b.modTime); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})

	remove := make([]bool, len(sorted))
	var remainingBytes int64
	for i, c := range sorted {
		if now.Sub(c.modTime) > retention {
			remove[i] = true
			continue
		}
		remainingBytes += c.bytes
	}

	if remainingBytes > maxBytes {
		for i, c := range sorted {
			if remainingBytes <= maxBytes {
				break
			}
			if remove[i] || c.unsentLogs {
				continue
			}
			remove[i] = true
			remainingBytes -= c.bytes
		}
	}

	var out []runDirCandidate
	for i, c := range sorted {
		if remove[i] {
			out = append(out, c)
		}
	}
	return out
}

// runDirModTime returns the most recent modification time of dir and its immediate entries so an old
// directory whose journal or exit record was recently written is not misjudged as expired.
func runDirModTime(dir string) (time.Time, bool) {
	info, err := os.Lstat(dir)
	if err != nil {
		return time.Time{}, false
	}
	latest := info.ModTime()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return latest, true
	}
	for _, entry := range entries {
		if childInfo, err := entry.Info(); err == nil && childInfo.ModTime().After(latest) {
			latest = childInfo.ModTime()
		}
	}
	return latest, true
}

func hasUnsentJournal(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, shim.JournalFile)); errors.Is(err, os.ErrNotExist) {
		return false
	}
	_, err := os.Lstat(filepath.Join(dir, transcriptSentDone))
	return errors.Is(err, os.ErrNotExist)
}

func runDirSize(ctx context.Context, dir string) int64 {
	if entries, bytes := diskguard.TreeSize(ctx, dir); entries > 0 || bytes > 0 {
		return bytes
	}
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return filepath.SkipDir
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, err := entry.Info(); err == nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func keepDispatches(kept map[string]struct{}, ids []string) {
	if kept == nil {
		return
	}
	for _, id := range ids {
		kept[id] = struct{}{}
	}
}

// runDirWorktreePresent reports whether dir references a managed worktree (<WorktreeRoot>/<runID>/<taskID>) that
// still exists on disk. Preserving the run directory while its worktree remains on disk keeps its stop-proof files
// intact until cleanWorktrees removes the worktree. It reads durable worktree metadata that survives shim.Main
// (shim.WorktreeFile, then bridge/agent.json), falling back to spec.json for never-started pre-upgrade dirs
// (issue #2112).
func (d *Daemon) runDirWorktreePresent(dir string) bool {
	if d.cfg.WorktreeRoot == "" {
		return false
	}
	wtPath, ok := managedWorktreePath(runDirWorktreeDir(dir), d.cfg.WorktreeRoot, d.worktreeScanRoot())
	if !ok {
		return false
	}
	_, err := os.Lstat(wtPath)
	return !errors.Is(err, os.ErrNotExist)
}

func runDirWorktreeDir(dir string) string {
	wtPath := filepath.Join(dir, shim.WorktreeFile)
	if raw, err := os.ReadFile(wtPath); err == nil { //nolint:gosec // the daemon's own run directory
		if wt := strings.TrimSpace(string(raw)); wt != "" {
			return wt
		}
	}
	agentPath := filepath.Join(dir, "bridge", "agent.json")
	if raw, err := os.ReadFile(agentPath); err == nil { //nolint:gosec // the daemon's own run directory
		var agent struct {
			Worktree string `json:"worktree"`
		}
		if json.Unmarshal(raw, &agent) == nil && agent.Worktree != "" {
			return agent.Worktree
		}
	}
	specPath := filepath.Join(dir, shim.SpecFile)
	if raw, err := os.ReadFile(specPath); err == nil { //nolint:gosec // the daemon's own run directory
		var spec struct {
			Dir string `json:"dir"`
		}
		if json.Unmarshal(raw, &spec) == nil && spec.Dir != "" {
			return spec.Dir
		}
	}
	return ""
}

// managedWorktreePath returns the on-disk path of a managed worktree (<root>/<runID>/<taskID>) when specDir
// points to one under worktreeRoot or scanRoot. Custom worktrees outside the managed root return ("", false).
func managedWorktreePath(specDir, worktreeRoot, scanRoot string) (string, bool) {
	if specDir == "" || worktreeRoot == "" {
		return "", false
	}
	cleanSpec := filepath.Clean(specDir)
	for _, root := range []string{filepath.Clean(worktreeRoot), filepath.Clean(scanRoot)} {
		if root == "" || root == "." {
			continue
		}
		rel, err := filepath.Rel(root, cleanSpec)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) == 2 && platform.IsID("run", parts[0]) && platform.IsID("tsk", parts[1]) {
			return filepath.Join(scanRoot, parts[0], parts[1]), true
		}
	}
	return "", false
}
