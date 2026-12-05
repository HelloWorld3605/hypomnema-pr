//go:build linux || darwin

package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestCleanConversationTempsRemovesLegacyCachesAndKeepsAuthState(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	convs := filepath.Join(root, "conversations")

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	idleConv := platform.NewID("cnv")
	removedDirs := []string{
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
	keptDirs := []string{
		filepath.Join("agy", ".gemini", "antigravity-cli"),
		filepath.Join("agy", ".config"),
		filepath.Join("agy", ".local", "state"),
		filepath.Join("opencode", "config"),
		filepath.Join("opencode", "state"),
		filepath.Join("opencode", "data", "opencode"),
	}
	for _, rel := range append(removedDirs, keptDirs...) {
		dir := filepath.Join(convs, idleConv, rel)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), []byte("data"), 0o600))
	}
	// Simulate read-only Go module cache directory (0500).
	modDir := filepath.Join(convs, idleConv, "agy", "go", "pkg", "mod")
	require.NoError(t, os.Chmod(modDir, 0o500))       //nolint:gosec // read-only directory test fixture
	t.Cleanup(func() { _ = os.Chmod(modDir, 0o700) }) //nolint:gosec // restore temp dir permissions for cleanup

	d := New(Config{
		Maintenance: &Maintenance{
			NodeHome: root,
			ProcessesUsing: func([]string) (map[string]bool, bool) {
				return map[string]bool{}, true
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	var report CleanupReport
	d.cleanConversationTemps(t.Context(), &report)

	require.Empty(t, report.Failed)
	require.Empty(t, report.Kept)
	require.Len(t, report.Removed, 1)
	assert.Equal(t, ClassConversationTemp, report.Removed[0].Class)
	assert.Equal(t, len(removedDirs), report.Removed[0].Count)

	for _, rel := range removedDirs {
		assert.NoDirExists(t, filepath.Join(convs, idleConv, rel))
	}
	for _, rel := range keptDirs {
		assert.FileExists(t, filepath.Join(convs, idleConv, rel, "file"))
	}
}

func TestCleanConversationDirsTTLBudgetActiveBusyAndDryRun(t *testing.T) {
	t.Parallel()

	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	convs := filepath.Join(root, "conversations")

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	now := time.Now()
	liveConv := platform.NewID("cnv")
	busyConv := platform.NewID("cnv")
	expiredConv := platform.NewID("cnv")
	nestedRecentConv := platform.NewID("cnv")
	nonConv := "other-dir"

	liveDispatch := platform.NewID("dsp")
	added, err := db.AddOffer(t.Context(), nodeproto.Offer{
		DispatchID: liveDispatch, ConversationID: liveConv,
	}, nodeproto.Report{
		ReportID: platform.NewID("rep"), Kind: nodeproto.ReportAccept, DispatchID: liveDispatch,
	})
	require.NoError(t, err)
	require.True(t, added)

	makeConv := func(id string, age time.Duration) string {
		t.Helper()
		dir := filepath.Join(convs, id)
		nested := filepath.Join(dir, "agy", ".gemini", "antigravity", "brain")
		require.NoError(t, os.MkdirAll(nested, 0o700))
		f := filepath.Join(nested, "artifact.md")
		require.NoError(t, os.WriteFile(f, []byte("conversation-state"), 0o600))
		ts := now.Add(-age)
		for p := f; p != convs; p = filepath.Dir(p) {
			require.NoError(t, os.Chtimes(p, ts, ts))
		}
		return dir
	}

	makeConv(liveConv, 30*24*time.Hour)
	busyPath := makeConv(busyConv, 30*24*time.Hour)
	expiredPath := makeConv(expiredConv, 30*24*time.Hour)
	nestedRecentPath := makeConv(nestedRecentConv, 30*24*time.Hour)
	nonConvPath := makeConv(nonConv, 30*24*time.Hour)

	// Touch a nested file inside nestedRecentConv so its latest mtime is recent.
	recentFile := filepath.Join(nestedRecentPath, "agy", ".gemini", "antigravity", "brain", "recent.md")
	require.NoError(t, os.WriteFile(recentFile, []byte("fresh"), 0o600))

	d := New(Config{
		Maintenance: &Maintenance{
			NodeHome:              root,
			ConversationRetention: 14 * 24 * time.Hour,
			ConversationMaxBytes:  1 << 30,
			Now:                   func() time.Time { return now },
			ProcessesUsing: func(dirs []string) (map[string]bool, bool) {
				return map[string]bool{busyPath: true}, true
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	// Dry run reports expiredConv without deleting it, keeps busyConv, skips live/nestedRecent/nonConv.
	var dry CleanupReport
	d.cleanConversationDirs(diskguard.WithDryRun(t.Context()), &dry)
	require.Len(t, dry.Removed, 1)
	assert.Equal(t, ClassConversationDir, dry.Removed[0].Class)
	assert.Equal(t, 1, dry.Removed[0].Count)
	assert.Positive(t, dry.Removed[0].Bytes)
	assert.Equal(t, []ReportItem{{Class: ClassConversationDir, ID: busyConv, Reason: KeepInUse}}, dry.Kept)
	assert.DirExists(t, expiredPath, "dry run must not delete conversation dir")

	// Real pass deletes expiredConv and leaves liveConv, busyConv, nestedRecentConv, and nonConv intact.
	var realReport CleanupReport
	d.cleanConversationDirs(t.Context(), &realReport)
	require.Len(t, realReport.Removed, 1)
	assert.Equal(t, ClassConversationDir, realReport.Removed[0].Class)
	assert.Equal(t, 1, realReport.Removed[0].Count)
	assert.Equal(t, []ReportItem{{Class: ClassConversationDir, ID: busyConv, Reason: KeepInUse}}, realReport.Kept)
	assert.NoDirExists(t, expiredPath)
	assert.DirExists(t, filepath.Join(convs, liveConv), "active dispatch conversation must never be evicted")
	assert.DirExists(t, busyPath, "in-use conversation must be kept")
	assert.DirExists(t, nestedRecentPath, "conversation with recent nested file must not expire")
	assert.DirExists(t, nonConvPath, "non-cnv_* directory must never be touched")
}
