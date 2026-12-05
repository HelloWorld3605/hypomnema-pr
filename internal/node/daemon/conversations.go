package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
)

// regenerableConversationDirs are the folders of a Conversation's CLI home the node may remove: what the CLI makes
// again when it needs it. Codex's .tmp held its plugins' copy, which it no longer reads since plugins are off for
// workers (internal/node/codex/runner.go, features.plugins=false). Legacy per-Conversation build/package caches
// under agy/ and opencode/ (accumulated before shared caches) are also regenerable (issue #2082). A CLI's auth
// and session history (.gemini, .config, .local/state, opencode/config, opencode/state, codex/sessions), which
// resuming needs, are never removed (issue #1472, section 3).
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
