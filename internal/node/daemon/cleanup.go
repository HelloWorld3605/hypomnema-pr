package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const cleanupEvery = 5 * time.Minute

type Maintenance struct {
	NodeHome string
	Binary   string
	ShimRoot string
	// Stopped says whether a Dispatch's worker is proven stopped: nil, or a diskguard.ErrInUse, which is a
	// diskguard.ErrStopUnproven saying why for an ended Dispatch whose stop is not proven (issue #1705).
	Stopped       func(id string, missingOK bool) error
	CleanTemp     func(ctx context.Context, id string) error
	CleanWorktree func(ctx context.Context, path string, hasRepo bool, stopped func() bool) error
	// TrimCaches frees room on the worktree volume and reports whether it is still below its floor.
	TrimCaches func(ctx context.Context, whileIdle func(func())) (blocked bool)
	// CacheAges measures the build caches by age, for the record of a pass that left the node blocked or of a
	// dry run (issue #1472, section 6).
	CacheAges func(ctx context.Context) *diskguard.CacheAges
	// ProcessesUsing says which of the directories a process uses, and whether that could be known, in one scan;
	// ProcessesUsingAny when nil.
	ProcessesUsing func(dirs []string) (inUse map[string]bool, known bool)
	// Leftovers counts what Dispatches that are not live left running, for a dry run only; live says the node holds a
	// Dispatch that has not ended (issue #1705, D5). Nil: nothing is counted.
	Leftovers func(ctx context.Context, live func(id string) bool) Leftovers
	// SettledRuns lists the run directories of settled Dispatches that may be freed, and TrimRun frees one, when the
	// worktree volume is still below its floor after the caches' trim (issue #2079). Nil: no run directory is freed.
	SettledRuns func() []SettledRun
	TrimRun     func(ctx context.Context, id string) error
}

// SettledRun is a settled Dispatch's run directory: its shim wrote its exit at Settled, and its journal was sent.
type SettledRun struct {
	ID      string
	Settled time.Time
}

func (d *Daemon) maintain(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck) {
	select {
	case d.maintenance <- struct{}{}:
		defer func() { <-d.maintenance }()
	case <-ctx.Done():
		return
	}

	ticker := time.NewTicker(cleanupEvery)
	defer ticker.Stop()

	for ctx.Err() == nil {
		d.saveReport(ctx, d.cleanupPass(ctx, out, acks))

		select {
		case <-ctx.Done():
			return
		case reply := <-d.dryRuns:
			reply <- d.cleanupPass(diskguard.WithDryRun(ctx), out, acks)
		case <-ticker.C:
		}
	}
}

// cleanupPass is one pass of the node's cleanup, and its record. A dry run runs every check, the control plane's
// included, and removes nothing (Hermes' `worktree prune --dry-run`, t3code's manual run, Orca's preview; issue
// #1472, section 7); it trims no cache, since a trim's decisions are what each removal leaves free.
func (d *Daemon) cleanupPass(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
) CleanupReport {
	r := CleanupReport{At: time.Now().UTC(), DryRun: diskguard.DryRun(ctx)}
	d.cleanWorktrees(ctx, out, acks, &r)
	ack, err := d.requestCleanup(ctx, out, acks, nil)
	if err == nil {
		var guarded context.Context
		guarded, err = d.cleanupProtection(ctx, ack)
		if err == nil {
			d.cleanTemps(guarded, &r)
			d.cleanConversationTemps(guarded, &r)
			if r.DryRun {
				r.notLookedAt(ClassGoCache, "a dry run trims no cache")
				r.notLookedAt(ClassRunDir, "a dry run frees no run directory")
				// What the last real trim found, which a heartbeat's recovery clears (issue #1517).
				d.diskMu.Lock()
				r.Blocked = d.diskBlocked
				d.diskMu.Unlock()
			} else {
				r.Blocked = d.trimCaches(guarded, &r)
			}
		}
	}
	if err != nil {
		d.cleanupWarning(ctx, d.cfg.WorktreeRoot, err)
		r.notLookedAt(ClassDispatchTemp, "no protections from the control plane")
		r.notLookedAt(ClassConversationTemp, "no protections from the control plane")
		r.notLookedAt(ClassGoCache, "no protections from the control plane")
		r.notLookedAt(ClassRunDir, "no protections from the control plane")
	}
	if r.DryRun {
		d.countLeftovers(ctx, &r)
	}
	if (r.Blocked || r.DryRun) && d.cfg.Maintenance.CacheAges != nil && ctx.Err() == nil {
		r.GoCache = d.cfg.Maintenance.CacheAges(ctx)
	}
	return r
}

// countLeftovers counts, for a dry run, what the Dispatches the node does not hold live left running (issue #1705, D5).
// It needs no control plane: a Dispatch is live while the node's state holds it and it has not ended.
func (d *Daemon) countLeftovers(ctx context.Context, r *CleanupReport) {
	if d.cfg.Maintenance.Leftovers == nil || ctx.Err() != nil {
		return
	}
	held, err := d.db.List(ctx)
	if err != nil {
		r.notLookedAt(ClassLeftovers, "the node's state could not be read")
		return
	}
	live := map[string]bool{}
	for _, h := range held {
		if h.State != statedb.StateEnded {
			live[h.ID] = true
		}
	}
	count := d.cfg.Maintenance.Leftovers(ctx, func(id string) bool { return live[id] })
	r.Leftovers = &count
}

// Live says the node holds the Dispatch and it has not ended; one whose state cannot be read is taken for live, so
// the owner's command kills nothing of it (issue #1705).
func (d *Daemon) Live(ctx context.Context, id string) bool {
	held, err := d.db.Get(ctx, id)
	if errors.Is(err, statedb.ErrNotFound) {
		return false
	}
	return err != nil || held.State != statedb.StateEnded
}

// trimCaches trims the caches and keeps whether the volume is still below its floor. A recovery a heartbeat saw while
// the trim ran clears what it says: a later drop is reported blocked only by a trim that ran after it (issue #1017).
func (d *Daemon) trimCaches(ctx context.Context, r *CleanupReport) bool {
	d.diskMu.Lock()
	before := d.diskRecoveries
	d.diskMu.Unlock()

	blocked := d.cfg.Maintenance.TrimCaches(ctx, func(prune func()) { d.whileIdle(ctx, prune, r) })
	if blocked && d.trimRuns(ctx, r) {
		blocked = !d.cfg.Disk(ctx).AllowsWork()
	}

	d.diskMu.Lock()
	d.diskBlocked = blocked && d.diskRecoveries == before
	d.diskMu.Unlock()
	return blocked
}

// trimRuns frees the run directories of settled Dispatches, oldest settled first, while the worktree volume is below
// its floor after the caches' trim, and stops as soon as it is not, as the trim stops at its target (issue #2079). A
// Dispatch the node's state still holds keeps its directory, as one the runner follows or whose stop is not proven
// does (TrimRun). It reports whether it freed any.
func (d *Daemon) trimRuns(ctx context.Context, r *CleanupReport) bool {
	m := d.cfg.Maintenance
	if m.SettledRuns == nil || m.TrimRun == nil || d.cfg.Disk == nil {
		return false
	}
	below := func() bool {
		space := d.cfg.Disk(ctx)
		return ctx.Err() == nil && space.FreeBytes != nil && *space.FreeBytes < space.FloorBytes
	}
	root := m.ShimRoot
	if !below() || !diskguard.RealDir(root) || !diskguard.SameVolume(root, diskguard.ExistingDir(d.cfg.WorktreeRoot)) {
		return false
	}
	held, err := d.db.List(ctx)
	if err != nil {
		r.notLookedAt(ClassRunDir, "the node's state could not be read")
		return false
	}
	runs := m.SettledRuns()
	slices.SortFunc(runs, func(a, b SettledRun) int {
		return cmp.Or(a.Settled.Compare(b.Settled), cmp.Compare(a.ID, b.ID))
	})
	freed := false
	for _, run := range runs {
		if !below() {
			break
		}
		if slices.ContainsFunc(held, func(h statedb.Dispatch) bool { return h.ID == run.ID }) {
			r.kept(ClassRunDir, run.ID, KeepInUse)
			continue
		}
		path := filepath.Join(root, run.ID)
		_, bytes := diskguard.TreeSize(ctx, path)
		err := m.TrimRun(ctx, run.ID)
		d.outcome(ctx, r, ClassRunDir, run.ID, path, bytes, err)
		freed = freed || err == nil
	}
	return freed
}

func (d *Daemon) cleanWorktrees(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	r *CleanupReport,
) {
	root := d.worktreeScanRoot()
	if !diskguard.RealDir(root) {
		return
	}

	var batch []nodeproto.WorktreePath
	for _, run := range listedDirs(root, "run") {
		runDir := filepath.Join(root, run)
		if !diskguard.SameVolume(root, runDir) {
			continue
		}

		for _, task := range listedDirs(runDir, "tsk") {
			batch = append(batch, nodeproto.WorktreePath{
				RunID: run, TaskID: task, Path: filepath.Join(d.cfg.WorktreeRoot, run, task),
			})
			if len(batch) == nodeproto.CleanupBatchSize {
				if err := d.cleanBatch(ctx, out, acks, batch, r); err != nil {
					d.cleanupWarning(ctx, root, err)
					r.notLookedAt(ClassWorktree, "no answer from the control plane")
					return
				}
				batch = batch[:0]
			}
		}
	}

	if len(batch) > 0 {
		if err := d.cleanBatch(ctx, out, acks, batch, r); err != nil {
			d.cleanupWarning(ctx, root, err)
			r.notLookedAt(ClassWorktree, "no answer from the control plane")
		}
	}
}

func (d *Daemon) worktreeScanRoot() string {
	root := filepath.Clean(d.cfg.WorktreeRoot)
	if filepath.Base(root) == "worktrees" {
		if parent, err := filepath.EvalSymlinks(filepath.Dir(root)); err == nil && parent == d.cfg.Maintenance.NodeHome {
			return filepath.Join(parent, "worktrees")
		}
	}
	return root
}

func (d *Daemon) cleanBatch(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	paths []nodeproto.WorktreePath, r *CleanupReport,
) error {
	if len(paths) == 0 {
		return nil
	}
	ack, err := d.requestCleanup(ctx, out, acks, paths)
	if err != nil {
		return err
	}
	if ack.Split {
		if len(paths) == 1 {
			d.cleanupWarning(ctx, paths[0].Path, errors.New("the cleanup confirmation exceeds the node message limit"))
			r.Failed = append(r.Failed, ReportItem{Class: ClassWorktree, ID: worktreeID(paths[0]),
				Reason: "the cleanup confirmation exceeds the node message limit"})
			return nil
		}
		middle := len(paths) / 2
		return errors.Join(d.cleanBatch(ctx, out, acks, paths[:middle], r),
			d.cleanBatch(ctx, out, acks, paths[middle:], r))
	}
	ctx, err = d.cleanupProtection(ctx, ack)
	if err != nil {
		return err
	}
	home := d.cfg.Maintenance.NodeHome
	allowed := filepath.Join(home, "worktrees")
	root := d.worktreeScanRoot()
	if !diskguard.RealDir(root) {
		return nil
	}
	for _, path := range paths {
		confirmed := slices.ContainsFunc(ack.Worktrees, func(tree nodeproto.CleanupWorktree) bool {
			return tree.WorktreePath == path && len(tree.Accepted) > 0
		})
		if !confirmed {
			r.kept(ClassWorktree, worktreeID(path), KeepOpenRun)
		}
	}
	for _, tree := range ack.Worktrees {
		if ctx.Err() != nil || len(tree.Accepted) == 0 || !slices.Contains(paths, tree.WorktreePath) {
			continue
		}
		id := worktreeID(tree.WorktreePath)
		tree.Path = filepath.Join(root, tree.RunID, tree.TaskID)

		stopped := func() bool {
			return d.worktreeStopped(ctx, tree) == nil
		}
		if err := d.worktreeStopped(ctx, tree); errors.Is(err, diskguard.ErrStopUnproven) {
			d.stopUnproven(ctx, r, ClassWorktree, id, err)
			continue
		} else if err != nil {
			r.kept(ClassWorktree, id, KeepInUse)
			continue
		}
		_, bytes := diskguard.TreeSize(ctx, tree.Path)
		err := d.cfg.Maintenance.CleanWorktree(ctx, tree.Path, tree.HasRepo, stopped)
		d.outcome(ctx, r, ClassWorktree, id, tree.Path, bytes, err)
		if err != nil || r.DryRun {
			continue
		}
		runDir := filepath.Dir(tree.Path)
		if ctx.Err() == nil {
			_ = diskguard.RemoveEmptyChild(ctx, runDir, home, allowed)
		}
	}

	return nil
}

func (d *Daemon) requestCleanup(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	paths []nodeproto.WorktreePath,
) (nodeproto.CleanupAck, error) {
	check := nodeproto.CleanupCheck{ID: d.newID("cln"), Paths: paths}
	msg, err := nodeproto.Encode(nodeproto.TypeCleanupCheck, check)
	if err != nil {
		return nodeproto.CleanupAck{}, err
	}
	return awaitCleanup(ctx, out, acks, msg, check.ID)
}

func (d *Daemon) cleanupProtection(ctx context.Context, ack nodeproto.CleanupAck) (context.Context, error) {
	if ack.Protected == nil {
		return ctx, fmt.Errorf("the control plane did not identify protected worktrees")
	}
	paths := slices.Clone(*ack.Protected)
	if d.cfg.Maintenance.Binary != "" {
		paths = append(paths, d.cfg.Maintenance.Binary)
	}
	held, err := d.db.List(ctx)
	if err != nil {
		return ctx, err
	}
	for _, dispatch := range held {
		if dispatch.State != statedb.StateEnded && dispatch.Offer.Worktree != "" {
			paths = append(paths, dispatch.Offer.Worktree)
		}
	}
	return diskguard.WithProtection(ctx, paths...), nil
}

func awaitCleanup(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	msg nodeproto.Message, id string,
) (nodeproto.CleanupAck, error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()

	select {
	case out <- msg:
	case <-ctx.Done():
		return nodeproto.CleanupAck{}, ctx.Err()
	}

	for {
		select {
		case ack := <-acks:
			if ack.ID == id {
				return ack, nil
			}
		case <-ctx.Done():
			return nodeproto.CleanupAck{}, ctx.Err()
		}
	}
}

// worktreeStopped says whether every Dispatch of a worktree is proven stopped: nil, or why not, as Maintenance's
// Stopped says it.
func (d *Daemon) worktreeStopped(ctx context.Context, tree nodeproto.CleanupWorktree) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	held, err := d.db.List(ctx)
	if err != nil {
		return err
	}
	var paths []string
	for _, h := range held {
		if h.State == statedb.StateEnded {
			continue
		}
		if slices.Contains(tree.Dispatches, h.ID) {
			return diskguard.ErrInUse
		}
		if h.Offer.Worktree != "" {
			paths = append(paths, h.Offer.Worktree)
		}
	}
	if len(paths) > 0 && diskguard.Protect(diskguard.WithProtection(ctx, paths...), tree.Path, "", "") != nil {
		return diskguard.ErrInUse
	}
	for _, id := range tree.Dispatches {
		if !platform.IsID("dsp", id) {
			return diskguard.ErrInUse
		}
		if err := d.cfg.Maintenance.Stopped(id, !slices.Contains(tree.Accepted, id)); err != nil {
			return err
		}
	}

	return ctx.Err()
}

func (d *Daemon) cleanTemps(ctx context.Context, r *CleanupReport) {
	held, err := d.db.List(ctx)
	if err != nil {
		d.cleanupWarning(ctx, d.cfg.Maintenance.ShimRoot, err)
		r.notLookedAt(ClassDispatchTemp, "the node's state could not be read")
		return
	}
	for _, id := range listedDirs(d.cfg.Maintenance.ShimRoot, "dsp") {
		if ctx.Err() != nil {
			return
		}
		path := filepath.Join(d.cfg.Maintenance.ShimRoot, id, "tmp")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if slices.ContainsFunc(held, func(h statedb.Dispatch) bool { return h.ID == id && h.State != statedb.StateEnded }) {
			r.kept(ClassDispatchTemp, id, KeepInUse)
			continue
		}
		_, bytes := diskguard.TreeSize(ctx, path)
		d.outcome(ctx, r, ClassDispatchTemp, id, path, bytes, d.cfg.Maintenance.CleanTemp(ctx, id))
	}
}

// worktreeID is a worktree's ids, <run>/<task>, as the record names it.
func worktreeID(path nodeproto.WorktreePath) string {
	return path.RunID + "/" + path.TaskID
}

// whileIdle runs the pnpm store's prune only while no worker runs: no Dispatch is live and every one's worker is
// proven stopped. One whose stop is not proven goes in the report r, with why (issue #1705).
func (d *Daemon) whileIdle(ctx context.Context, prune func(), r *CleanupReport) {
	if !d.diskWorkers.TryLock() {
		return
	}
	defer d.diskWorkers.Unlock()

	held, err := d.db.List(ctx)
	if err != nil || slices.ContainsFunc(held, func(h statedb.Dispatch) bool { return h.State != statedb.StateEnded }) {
		return
	}
	root := d.cfg.Maintenance.ShimRoot
	if _, err := os.Lstat(root); !os.IsNotExist(err) && !diskguard.RealDir(root) {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	for _, entry := range entries {
		if !platform.IsID("dsp", entry.Name()) {
			continue
		}
		if err := d.cfg.Maintenance.Stopped(entry.Name(), false); err != nil {
			if errors.Is(err, diskguard.ErrStopUnproven) {
				d.stopUnproven(ctx, r, ClassPnpmStore, entry.Name(), err)
			}
			return
		}
	}
	if ctx.Err() == nil {
		prune()
	}
}

func listedDirs(root, prefix string) []string {
	if !diskguard.RealDir(root) {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() && platform.IsID(prefix, entry.Name()) {
			dirs = append(dirs, entry.Name())
		}
	}
	return dirs
}

func (d *Daemon) cleanupWarning(ctx context.Context, path string, err error) {
	if ctx.Err() == nil {
		d.logger.WarnContext(ctx, "keeping a managed directory", slog.String("event", "node.cleanup_kept"),
			slog.String("path", path), slog.String("reason", err.Error()))
	}
}

func deliverCleanup(ctx context.Context, payload json.RawMessage, acks chan<- nodeproto.CleanupAck) error {
	if acks == nil {
		return nil
	}
	var ack nodeproto.CleanupAck
	if err := json.Unmarshal(payload, &ack); err != nil {
		return fmt.Errorf("decoding cleanup confirmation: %w", err)
	}
	select {
	case acks <- ack:
	case <-ctx.Done():
	default:
	}
	return nil
}
