package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestCleanConversationTempsSkipsActiveAndBusyAndDeduplicatesKept(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	convs := filepath.Join(root, "conversations")

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	liveConv := platform.NewID("cnv")
	busyConv := platform.NewID("cnv")
	liveDispatch := platform.NewID("dsp")
	added, err := db.AddOffer(t.Context(), nodeproto.Offer{
		DispatchID: liveDispatch, ConversationID: liveConv,
	}, nodeproto.Report{
		ReportID: platform.NewID("rep"), Kind: nodeproto.ReportAccept, DispatchID: liveDispatch,
	})
	require.NoError(t, err)
	require.True(t, added)

	// Populate multiple legacy cache dirs + auth state in both liveConv and busyConv, plus a non-cnv sibling.
	for _, id := range []string{liveConv, busyConv, "not-a-conversation"} {
		for _, rel := range []string{
			filepath.Join("agy", ".cache", "go-build"),
			filepath.Join("agy", "go", "pkg", "mod"),
			filepath.Join("agy", ".npm"),
			filepath.Join("agy", ".gemini"),
			filepath.Join("opencode", "cache", "go-build"),
			filepath.Join("opencode", "config"),
		} {
			dir := filepath.Join(convs, id, rel)
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), []byte("data"), 0o600))
		}
	}

	busyPath := filepath.Join(convs, busyConv)
	d := New(Config{
		Maintenance: &Maintenance{
			NodeHome: root,
			ProcessesUsing: func(dirs []string) (map[string]bool, bool) {
				return map[string]bool{busyPath: true}, true
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	var report CleanupReport
	d.cleanConversationTemps(t.Context(), &report)

	// Both liveConv and busyConv must be kept once each, and none of their files deleted.
	assert.ElementsMatch(t, []ReportItem{
		{Class: ClassConversationTemp, ID: liveConv, Reason: KeepInUse},
		{Class: ClassConversationTemp, ID: busyConv, Reason: KeepInUse},
	}, report.Kept)
	assert.Empty(t, report.Removed)
	assert.FileExists(t, filepath.Join(convs, liveConv, "agy", ".cache", "go-build", "file"))
	assert.FileExists(t, filepath.Join(convs, busyConv, "agy", ".npm", "file"))
	assert.FileExists(t, filepath.Join(convs, "not-a-conversation", "agy", ".cache", "go-build", "file"))
}

func TestSelectConversationDirsToRemoveTTLAndHighWater(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	candidates := []conversationDirCandidate{
		{id: "cnv_expired", modTime: now.Add(-15 * 24 * time.Hour), bytes: 100},
		{id: "cnv_old1", modTime: now.Add(-5 * 24 * time.Hour), bytes: 300},
		{id: "cnv_old2", modTime: now.Add(-4 * 24 * time.Hour), bytes: 300},
		{id: "cnv_mid", modTime: now.Add(-2 * 24 * time.Hour), bytes: 300},
		{id: "cnv_new", modTime: now.Add(-1 * 24 * time.Hour), bytes: 300},
	}

	// Remaining after TTL: 4 * 300 = 1200 > maxBytes (1000).
	// High-water is 80% of 1000 = 800, so oldest two (old1, old2) must be evicted to reach 600 <= 800.
	got := selectConversationDirsToRemove(candidates, now, 14*24*time.Hour, 1000)
	ids := make([]string, len(got))
	for i, c := range got {
		ids[i] = c.id
	}
	assert.Equal(t, []string{"cnv_expired", "cnv_old1", "cnv_old2"}, ids)
}
