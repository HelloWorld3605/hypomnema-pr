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
// workers (internal/node/codex/runner.go, features.plugins=false). A CLI's history, which resuming needs, is never
// one (issue #1472, section 3); a future feature turned off adds its own folder here in the same change.
var regenerableConversationDirs = []string{filepath.Join("codex", ".tmp")}

// cleanConversationTemps removes the regenerable folders of Conversations that no live Dispatch and no process
// uses: the two checks of the by-hand cleanup (issue #1472, section 3A; Hermes prunes its terminal temp_dir,
// hermes_cli/config_defaults.py:294-296).
func (d *Daemon) cleanConversationTemps(ctx context.Context, r *CleanupReport) {
	home := d.cfg.Maintenance.NodeHome
	if home == "" {
		return
	}
	root := filepath.Join(home, "conversations")
	ids := listedDirs(root, "cnv")
	if len(ids) == 0 {
		return
	}
	using := d.cfg.Maintenance.ProcessesUsing
	if using == nil {
		using = ProcessesUsing
	}
	for _, id := range ids {
		for _, name := range regenerableConversationDirs {
			if ctx.Err() != nil {
				return
			}
			path := filepath.Join(root, id, name)
			if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			}
			conversation := filepath.Join(root, id)
			unused := func() bool {
				held, err := d.db.List(ctx)
				if err != nil || slices.ContainsFunc(held, func(h statedb.Dispatch) bool {
					return h.State != statedb.StateEnded && h.Offer.ConversationID == id
				}) {
					return false
				}
				inUse, known := using(conversation)
				return known && !inUse
			}
			if !unused() {
				r.kept(ClassConversationTemp, id, KeepInUse)
				continue
			}
			_, bytes := diskguard.TreeSize(ctx, path)
			err := diskguard.RemoveManagedTree(ctx, path, home, path, unused)
			d.outcome(ctx, r, ClassConversationTemp, id, path, bytes, err)
		}
	}
}
