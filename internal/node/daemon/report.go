package daemon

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
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// The classes of what a cleanup pass looks at, and the reasons it keeps one. The reasons are Hermes' keep-* words
// (hermes_cli/worktree_sweep.py:213,290; issue #1472, section 7).
const (
	ClassDispatchTemp     = "dispatch-temp"
	ClassWorktree         = "worktree"
	ClassConversationTemp = "conversation-temp"
	ClassGoCache          = "go-cache"
	// ClassPnpmStore is the pnpm store's prune, which waits for every Dispatch's worker to be proven stopped.
	ClassPnpmStore = "pnpm-store"
	// ClassLeftovers is the dry run's count of what Dispatches that are not live left running (issue #1705, D5).
	ClassLeftovers = "leftovers"
	// ClassRunDir is a settled Dispatch's run directory, its journal with it, freed while the volume is below its
	// floor (issue #2079).
	ClassRunDir = "run-dir"

	KeepInUse   = "in-use"
	KeepOpenRun = "open-run"
	KeepDirty   = "dirty"
	// KeepStopUnproven keeps what an ended Dispatch used, its temp directory, its worktree or the pnpm store, while
	// its worker's stop is not proven (issue #1705); the report's reason says why after it (stopUnproven).
	KeepStopUnproven = "stop-unproven"
)

// ReportFile is the record of the last real pass, in the node's home.
const ReportFile = "cleanup-report.json"

// CleanupReport is the record of one cleanup pass: what it removed (or, in a dry run, would remove), what it kept
// and why, what failed and what it did not look at. Paths are given as classes and ids, never file names.
type CleanupReport struct {
	At     time.Time `json:"at"`
	DryRun bool      `json:"dry_run,omitempty"`
	// Error says why a requested dry run did not run.
	Error       string         `json:"error,omitempty"`
	Removed     []RemovedClass `json:"removed"`
	Kept        []ReportItem   `json:"kept"`
	Failed      []ReportItem   `json:"failed"`
	NotLookedAt []ReportItem   `json:"not_looked_at"`
	// Blocked says the volume was still below its floor after the pass; GoCache is then the build caches by age.
	Blocked bool                 `json:"blocked,omitempty"`
	GoCache *diskguard.CacheAges `json:"go_cache_by_age,omitempty"`
	// Leftovers is what Dispatches that are not live left running, which a dry run counts (issue #1705, D5).
	Leftovers *Leftovers `json:"leftovers,omitempty"`
}

// Leftovers is the count of what Dispatches that are not live left running (issue #1705, D5): only Dispatches whose
// run directory is under this node's home, the processes of each one's verified scope and every cgroup under it, an
// adopted worker's holder left out, and the processes outside it that carry its tag, each pid once. Counting stops
// nothing: the owner's command `hypomnema-node cleanup kill-scope` kills one scope (the owner's decision of
// 2026-12-02). Uncounted says what cannot be counted.
type Leftovers struct {
	Dispatches []DispatchLeftovers `json:"dispatches"`
	Uncounted  []string            `json:"uncounted,omitempty"`
}

// DispatchLeftovers is what one Dispatch left: Scope is its verified scope's unit, empty when it has none.
type DispatchLeftovers struct {
	ID        string            `json:"id"`
	Scope     string            `json:"scope,omitempty"`
	Processes []LeftoverProcess `json:"processes"`
}

// LeftoverProcess is one process a Dispatch left: its pid and command, the process's name as GitHub's runner names the
// processes it finds by its tag (src/Runner.Worker/JobExtension.cs:926 at a5af204a8578, ProcessName); here the
// kernel's name alone, /proc/<pid>/comm, at most 15 bytes, never read from its arguments, which may hold a token
// (empty off Linux), its start (omp's session-processes.ts:36-42 at 211e18d957be) and its RSS
// (Nomad's procstats, client/lib/procstats/getstats.go:86-99 at e69216abad09). Tagged says it was found by its tag,
// outside the Dispatch's verified scope.
type LeftoverProcess struct {
	PID     int       `json:"pid"`
	Command string    `json:"command"`
	Started time.Time `json:"started,omitzero"`
	RSS     uint64    `json:"rss_bytes"`
	Tagged  bool      `json:"tagged,omitempty"`
}

type RemovedClass struct {
	Class string `json:"class"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes"`
}

// ReportItem is one folder of a class, by its ids, with the reason it was kept, failed or not looked at.
type ReportItem struct {
	Class  string `json:"class"`
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason"`
}

func (r *CleanupReport) removed(class string, bytes int64) {
	index := slices.IndexFunc(r.Removed, func(c RemovedClass) bool { return c.Class == class })
	if index < 0 {
		r.Removed = append(r.Removed, RemovedClass{Class: class})
		index = len(r.Removed) - 1
	}
	r.Removed[index].Count++
	r.Removed[index].Bytes += bytes
}

func (r *CleanupReport) kept(class, id, reason string) {
	r.Kept = append(r.Kept, ReportItem{Class: class, ID: id, Reason: reason})
}

func (r *CleanupReport) notLookedAt(class, reason string) {
	r.NotLookedAt = append(r.NotLookedAt, ReportItem{Class: class, Reason: reason})
}

// outcome records what removing one folder came to; a failure is also logged, one line a folder, with the reason
// and no file names, so a folder that stays is not silent (issue #1472, section 5).
func (d *Daemon) outcome(ctx context.Context, r *CleanupReport, class, id, path string, bytes int64, err error) {
	switch {
	case err == nil:
		r.removed(class, bytes)
	case ctx.Err() != nil:
	case errors.Is(err, diskguard.ErrStopUnproven):
		d.stopUnproven(ctx, r, class, id, err)
	case errors.Is(err, diskguard.ErrInUse):
		r.kept(class, id, KeepInUse)
	case errors.Is(err, diskguard.ErrDirty):
		r.kept(class, id, KeepDirty)
	default:
		reason := diskguard.FailureReason(err)
		r.Failed = append(r.Failed, ReportItem{Class: class, ID: id, Reason: reason})
		d.logger.WarnContext(ctx, "could not remove a managed directory", slog.String("event", "node.cleanup_failed"),
			slog.String("class", class), slog.String("path", path), slog.String("reason", reason),
			slog.Bool("dry_run", r.DryRun))
	}
}

// stopUnproven records what an ended Dispatch's unproven stop keeps, with why: the reason names what was found or
// what cannot be proven, never a file (issue #1705). id is the folder's ids: the Dispatch's, or its worktree's.
func (d *Daemon) stopUnproven(ctx context.Context, r *CleanupReport, class, id string, err error) {
	why := strings.TrimPrefix(err.Error(), diskguard.ErrStopUnproven.Error())
	r.kept(class, id, KeepStopUnproven+why)
	d.logger.WarnContext(ctx, "keeping what an ended Dispatch used: its worker's stop is not proven",
		slog.String("event", "node.cleanup_kept"), slog.String("class", class), slog.String("id", id),
		slog.String("reason", err.Error()), slog.Bool("dry_run", r.DryRun))
}

// saveReport keeps the record of a real pass where `hypomnema-node cleanup` reads it, and says it in the log.
func (d *Daemon) saveReport(ctx context.Context, r CleanupReport) {
	attrs := []any{slog.String("event", "node.cleanup_report"), slog.Bool("dry_run", r.DryRun),
		slog.Int("kept", len(r.Kept)), slog.Int("failed", len(r.Failed))}
	for _, c := range r.Removed {
		attrs = append(attrs, slog.Group(c.Class, slog.Int("count", c.Count), slog.Int64("bytes", c.Bytes)))
	}
	if r.GoCache != nil {
		attrs = append(attrs, slog.Any("go_cache_by_age", *r.GoCache))
	}
	d.logger.InfoContext(ctx, "cleanup pass", attrs...)
	if r.DryRun || d.cfg.Maintenance.NodeHome == "" {
		return
	}
	if err := writeReport(d.cfg.Maintenance.NodeHome, r); err != nil {
		d.logger.WarnContext(ctx, "could not save the cleanup record", slog.Any("error", err))
	}
}

func writeReport(home string, r CleanupReport) error {
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(home, "."+ReportFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(home, ReportFile))
}

// ReadReport is the record of the node's last real pass.
func ReadReport(home string) (CleanupReport, error) {
	raw, err := os.ReadFile(filepath.Join(home, ReportFile)) //nolint:gosec // the node's own record
	if err != nil {
		return CleanupReport{}, err
	}
	var r CleanupReport
	if err := json.Unmarshal(raw, &r); err != nil {
		return CleanupReport{}, fmt.Errorf("reading the cleanup record: %w", err)
	}
	return r, nil
}

var errNotConnected = errors.New(
	"the node is not connected to the control plane, which says which worktrees' Runs ended")

// DryRunCleanup asks the session's maintenance loop for a pass that runs every check and removes nothing. It needs
// a connected session, since only the control plane says which worktrees' Runs ended.
func (d *Daemon) DryRunCleanup(ctx context.Context) (CleanupReport, error) {
	if len(d.maintenance) == 0 {
		return CleanupReport{}, errNotConnected
	}
	reply := make(chan CleanupReport, 1)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	select {
	case d.dryRuns <- reply:
	case <-ctx.Done():
		return CleanupReport{}, errors.New("the node's cleanup is busy; try again")
	}
	select {
	case r := <-reply:
		return r, nil
	case <-ctx.Done():
		return CleanupReport{}, errors.New("the dry run did not finish in time")
	}
}
