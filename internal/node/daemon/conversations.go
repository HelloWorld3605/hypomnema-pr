package daemon

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
)

const (
	// defaultConversationRetention is how long inactive Conversation directories (<nodeHome>/conversations/cnv_*)
	// are kept before TTL eviction (OpenClaw store-maintenance.ts:26-34,82-120; Hermes session_reaper.py:217-272).
	defaultConversationRetention = 14 * 24 * time.Hour
	// defaultConversationMaxBytes is the total physical disk budget for inactive Conversation directories before
	// oldest-first eviction down to 80% high-water (OpenClaw store-maintenance.ts:26-34,82-120).
	defaultConversationMaxBytes int64 = 4 << 30
)

// regenerableConversationDirs are the folders of a Conversation's CLI home the node may remove: what the CLI makes
// again when it needs it. Codex's .tmp held its plugins' copy, which it no longer reads since plugins are off for
// workers (internal/node/codex/runner.go, features.plugins=false). Legacy per-Conversation build/package caches
// under agy/ and opencode/ (accumulated before shared caches) are also regenerable (issue #2082). A CLI's auth
// and session history (.gemini, .config, .local/state, opencode/config, opencode/state, codex/sessions), which
// resuming needs, are never removed by cleanConversationTemps (issue #1472, section 3); whole inactive cnv_*
// directories are evicted later by cleanConversationDirs under retention/budget limits (#2119).
var regenerableConversationDirs = []string{
	filepath.Join("codex", ".tmp"),
	filepath.Join("agy", ".cache", "go-build"),
	filepath.Join("agy", ".cache", "golangci-lint"),
	filepath.Join("agy", ".cache", "ms-playwright"),
	filepath.Join("agy", "go", "pkg", "mod"),
	filepath.Join("agy", ".npm"),
	filepath.Join("agy", ".local", "share", "pnpm", "store"),
	filepath.Join("opencode", "cache", "go-build"),
	filepath.Join("opencode", "cache", "golangci-lint"),
	filepath.Join("opencode", "cache", "ms-playwright"),
	filepath.Join("opencode", "data", "pnpm", "store"),
}

// cleanConversationTemps removes the regenerable folders of Conversations that no live Dispatch and no process
// uses: the two checks of the by-hand cleanup (issue #1472, section 3A; Hermes prunes its terminal temp_dir,
// hermes_cli/config_defaults.py:294-296; orca workspace-cleanup-evaluation.ts:9-87). The processes are read once
// for all the Conversations, and again for each folder right before it goes (issue #1517).
func (d *Daemon) cleanConversationTemps(ctx context.Context, r *CleanupReport) {
	home := d.cfg.Maintenance.NodeHome
	if home == "" {
		return
	}
	root := filepath.Join(home, "conversations")
	using := d.cfg.Maintenance.ProcessesUsing
	if using == nil {
		using = ProcessesUsingAny
	}
	type candidate struct{ id, conversation, path string }
	var candidates []candidate
	for _, id := range listedDirs(root, "cnv") {
		for _, name := range regenerableConversationDirs {
			path := filepath.Join(root, id, name)
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				candidates = append(candidates, candidate{id: id, conversation: filepath.Join(root, id), path: path})
			}
		}
	}
	if len(candidates) == 0 {
		return
	}
	live := func(id string) bool {
		held, err := d.db.List(ctx)
		return err != nil || slices.ContainsFunc(held, func(h statedb.Dispatch) bool {
			return h.State != statedb.StateEnded && h.Offer.ConversationID == id
		})
	}
	seenDirs := make(map[string]bool, len(candidates))
	var dirs []string
	for _, c := range candidates {
		if !seenDirs[c.conversation] {
			seenDirs[c.conversation] = true
			dirs = append(dirs, c.conversation)
		}
	}
	inUse, known := using(dirs)
	keptInUse := map[string]bool{}
	for _, c := range candidates {
		if ctx.Err() != nil {
			return
		}
		if !known || inUse[c.conversation] || live(c.id) {
			if !keptInUse[c.id] {
				keptInUse[c.id] = true
				r.kept(ClassConversationTemp, c.id, KeepInUse)
			}
			continue
		}
		unused := func() bool {
			if live(c.id) {
				return false
			}
			inUse, known := using([]string{c.conversation})
			return known && !inUse[c.conversation]
		}
		_, bytes := diskguard.TreeSize(ctx, c.path)
		err := diskguard.RemoveManagedTree(ctx, c.path, home, c.path, unused)
		d.outcome(ctx, r, ClassConversationTemp, c.id, c.path, bytes, err)
	}
}

type conversationDirCandidate struct {
	id      string
	path    string
	modTime time.Time
	bytes   int64
}

// cleanConversationDirs removes inactive Conversation directories (<nodeHome>/conversations/cnv_*)
// older than the retention TTL (default 14 days) or exceeding the physical disk budget (default 4 GiB,
// trimming oldest-first down to 80% high-water). Any cnv_* referenced by an active Dispatch in state.db
// or in use by a live process is strictly skipped, non-cnv_* dirs are never touched, and removal goes
// through diskguard.RemoveManagedTree (which checks /proc/self/mountinfo nested mounts on Linux and
// supports dry-run reporting) (OpenClaw store-maintenance.ts:26-34,82-120; Hermes session_reaper.py:217-272;
// Codex codex-rs/arg0/src/lib.rs:361-379).
func (d *Daemon) cleanConversationDirs(ctx context.Context, r *CleanupReport) {
	home := d.cfg.Maintenance.NodeHome
	if home == "" {
		return
	}
	root := filepath.Join(home, "conversations")
	dirs := listedDirs(root, "cnv")
	if len(dirs) == 0 {
		return
	}
	held, err := d.db.List(ctx)
	if err != nil {
		d.cleanupWarning(ctx, root, err)
		r.notLookedAt(ClassConversationDir, "the node's state could not be read")
		return
	}

	retention := d.cfg.Maintenance.ConversationRetention
	if retention <= 0 {
		retention = defaultConversationRetention
	}
	maxBytes := d.cfg.Maintenance.ConversationMaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultConversationMaxBytes
	}
	now := time.Now()
	if d.cfg.Maintenance.Now != nil {
		now = d.cfg.Maintenance.Now()
	}

	active := make(map[string]bool)
	for _, h := range held {
		if h.State != statedb.StateEnded && h.Offer.ConversationID != "" {
			active[h.Offer.ConversationID] = true
		}
	}

	var candidates []conversationDirCandidate
	for _, id := range dirs {
		if ctx.Err() != nil {
			return
		}
		if active[id] {
			continue
		}
		path := filepath.Join(root, id)
		modTime, bytes, ok := conversationDirStats(ctx, path)
		if !ok {
			continue
		}
		candidates = append(candidates, conversationDirCandidate{
			id:      id,
			path:    path,
			modTime: modTime,
			bytes:   bytes,
		})
	}
	if len(candidates) == 0 {
		return
	}

	selected := selectConversationDirsToRemove(candidates, now, retention, maxBytes)
	if len(selected) == 0 {
		return
	}

	using := d.cfg.Maintenance.ProcessesUsing
	if using == nil {
		using = ProcessesUsingAny
	}
	selectedPaths := make([]string, len(selected))
	for i, c := range selected {
		selectedPaths[i] = c.path
	}
	inUse, known := using(selectedPaths)

	live := func(id string) bool {
		current, err := d.db.List(ctx)
		return err != nil || slices.ContainsFunc(current, func(h statedb.Dispatch) bool {
			return h.State != statedb.StateEnded && h.Offer.ConversationID == id
		})
	}

	for _, c := range selected {
		if ctx.Err() != nil {
			return
		}
		if !known || inUse[c.path] || live(c.id) {
			r.kept(ClassConversationDir, c.id, KeepInUse)
			continue
		}
		unused := func() bool {
			if live(c.id) {
				return false
			}
			nowInUse, nowKnown := using([]string{c.path})
			return nowKnown && !nowInUse[c.path]
		}
		err := diskguard.RemoveManagedTree(ctx, c.path, home, c.path, unused)
		d.outcome(ctx, r, ClassConversationDir, c.id, c.path, c.bytes, err)
	}
}

// selectConversationDirsToRemove picks inactive conversation directories to remove: first any whose
// latest mtime is older than retention, then oldest-first down to 80% of maxBytes when remaining bytes
// exceed maxBytes (OpenClaw store-maintenance.ts:26-34,82-120).
func selectConversationDirsToRemove(
	candidates []conversationDirCandidate, now time.Time, retention time.Duration, maxBytes int64,
) []conversationDirCandidate {
	sorted := slices.Clone(candidates)
	slices.SortFunc(sorted, func(a, b conversationDirCandidate) int {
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
		highWater := maxBytes * 4 / 5
		for i, c := range sorted {
			if remainingBytes <= highWater {
				break
			}
			if remove[i] {
				continue
			}
			remove[i] = true
			remainingBytes -= c.bytes
		}
	}

	var out []conversationDirCandidate
	for i, c := range sorted {
		if remove[i] {
			out = append(out, c)
		}
	}
	return out
}

// conversationDirStats returns the latest modification time across dir and its non-symlink
// descendants and its physical disk usage in bytes.
func conversationDirStats(ctx context.Context, dir string) (time.Time, int64, bool) {
	info, err := os.Lstat(dir)
	if err != nil {
		return time.Time{}, 0, false
	}
	latest := info.ModTime()
	var walkBytes int64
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
		if fi, infoErr := entry.Info(); infoErr == nil {
			if fi.ModTime().After(latest) {
				latest = fi.ModTime()
			}
			if !fi.IsDir() {
				walkBytes += fi.Size()
			}
		}
		return nil
	})
	if entries, treeBytes := diskguard.TreeSize(ctx, dir); entries > 0 || treeBytes > 0 {
		return latest, treeBytes, true
	}
	return latest, walkBytes, true
}
