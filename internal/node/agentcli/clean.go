package agentcli

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// Clean removes a CLI's versions that nothing may use any more.
func (m *Manager) Clean(ctx context.Context, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.clean(ctx, name)
}

// clean keeps the current and the previous versions, as Orca keeps the release launches resolve to and the one
// running chats may still use, and any other that a held Dispatch's worker names, that a process uses
// (OpenMausBot's check for live processes; the node's own, issue #1472) or that the node holds for itself. It
// removes only folders of versions and leftover downloads under the CLI's own folder, through #859's removal
// (diskguard.RemoveManagedTree): never through a link, never another file, and nothing while the record cannot
// be read or which process uses a folder cannot be known. Before the node has a copy of its own, it removes only
// leftover downloads: a version folder is then an older node's copy, which may be the one in use.
func (m *Manager) clean(ctx context.Context, name string) {
	dir := root(m.Home, name)
	if m.InUse == nil || !diskguard.RealDir(dir) {
		return
	}

	st, err := readState(dir)
	if err != nil {
		return
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	for _, entry := range entries {
		folder := filepath.Join(dir, entry.Name())
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !m.removable(st, entry.Name()) {
			continue
		}

		unused := func() bool {
			if named(m.held(), folder) || (m.Keep != nil && named(m.Keep(), folder)) {
				return false
			}

			inUse, known := m.InUse(folder)

			return known && !inUse
		}

		if !unused() {
			continue
		}

		if err := diskguard.RemoveManagedTree(ctx, folder, m.Home, folder, unused); err != nil {
			m.logger().WarnContext(ctx, "an agent CLI's old version was not removed", slog.String("cli", name),
				slog.String("folder", folder), slog.Any("error", err))
		}
	}
}

// removable says a folder of a CLI's may go when nothing uses it: a leftover download or a moved-aside version, or
// a version that is neither current nor previous once the node has a copy of its own.
func (m *Manager) removable(st state, name string) bool {
	if strings.HasPrefix(name, stagingPrefix) || strings.HasPrefix(name, replacedPrefix) {
		return true
	}

	return st.Current != "" && versionPattern.MatchString(name) && name != st.Current && name != st.Previous
}

// held are the arguments of every worker the node holds: its shim's spec, kept in run/<dispatch>/ until the
// Dispatch is released, names the CLI's command, under bubblewrap too.
func (m *Manager) held() []string {
	specs, _ := filepath.Glob(filepath.Join(m.Home, "run", "*", shim.SpecFile))

	var out []string

	for _, file := range specs {
		raw, err := os.ReadFile(file) //nolint:gosec // a spec the node wrote
		if err != nil {
			continue
		}

		var spec shim.Spec
		if json.Unmarshal(raw, &spec) != nil {
			continue
		}

		out = append(out, spec.Argv...)
	}

	return out
}
