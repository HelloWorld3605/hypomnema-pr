package daemon

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestCleanRunDirsTTLSizeCapAndSafety(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	shimRoot := filepath.Join(root, "run")
	require.NoError(t, os.MkdirAll(shimRoot, 0o700))

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	makeDir := func(name string, age time.Duration, size int, journal, sentDone bool) string {
		dir := filepath.Join(shimRoot, name)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		ts := now.Add(-age)
		if size > 0 {
			f := filepath.Join(dir, "stderr.log")
			require.NoError(t, os.WriteFile(f, bytes.Repeat([]byte("a"), size), 0o600))
			require.NoError(t, os.Chtimes(f, ts, ts))
		}
		if journal {
			f := filepath.Join(dir, shim.JournalFile)
			require.NoError(t, os.WriteFile(f, []byte("{}\n"), 0o600))
			require.NoError(t, os.Chtimes(f, ts, ts))
		}
		if sentDone {
			f := filepath.Join(dir, transcriptSentDone)
			require.NoError(t, os.WriteFile(f, []byte("ok"), 0o600))
			require.NoError(t, os.Chtimes(f, ts, ts))
		}
		require.NoError(t, os.Chtimes(dir, ts, ts))
		return dir
	}

	// 1. Live dispatch (old & large) -> MUST be skipped.
	liveID := platform.NewID("dsp")
	makeDir(liveID, 10*24*time.Hour, 4096, true, true)
	added, err := db.AddOffer(t.Context(), nodeproto.Offer{DispatchID: liveID}, nodeproto.Report{
		ReportID: platform.NewID("rep"), Kind: nodeproto.ReportAccept, DispatchID: liveID,
	})
	require.NoError(t, err)
	require.True(t, added)

	// 2. Non-matching sibling directory (old & large) -> MUST NEVER be touched.
	makeDir("shared-cache", 30*24*time.Hour, 4096, false, false)

	// 3. Expired settled dispatch (> 7d) -> removed by TTL even with unsent journal.
	expiredID := platform.NewID("dsp")
	makeDir(expiredID, 8*24*time.Hour, 500, true, false)

	// 4. Settled dispatch with unsent journal (< 7d) -> skipped by size-cap eviction.
	unsentID := platform.NewID("dsp")
	makeDir(unsentID, 3*24*time.Hour, 64<<10, true, false)

	// 5. Two settled dispatches within TTL whose combined size with unsentID exceeds maxBytes (160 KiB):
	//    olderCapID should be evicted first; newerKeptID should stay (on both logical-size and 4 KiB block FS).
	olderCapID := platform.NewID("dsp")
	makeDir(olderCapID, 2*24*time.Hour, 64<<10, true, true)

	newerKeptID := platform.NewID("dsp")
	makeDir(newerKeptID, 1*time.Hour, 64<<10, true, true)

	// 6. Settled dispatch whose worker stop is unproven -> recorded as KeepStopUnproven.
	unprovenID := platform.NewID("dsp")
	makeDir(unprovenID, 9*24*time.Hour, 500, false, false)

	var removedOrder []string
	d := New(Config{
		WorktreeRoot: filepath.Join(root, "worktrees"),
		Maintenance: &Maintenance{
			NodeHome:        root,
			ShimRoot:        shimRoot,
			RunDirRetention: 7 * 24 * time.Hour,
			RunDirMaxBytes:  160 << 10,
			Now:             func() time.Time { return now },
			CleanRunDir: func(ctx context.Context, id string) error {
				if id == unprovenID {
					return errors.Join(diskguard.ErrStopUnproven, errors.New("scope still has a process"))
				}
				removedOrder = append(removedOrder, id)
				if diskguard.DryRun(ctx) {
					return nil
				}
				return os.RemoveAll(filepath.Join(shimRoot, id))
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	// Dry run first: reports what would be removed without deleting anything.
	var dry CleanupReport
	dry.DryRun = true
	d.cleanRunDirs(diskguard.WithDryRun(t.Context()), &dry, nil)
	assert.Equal(t, []string{expiredID, olderCapID}, removedOrder)
	assert.DirExists(t, filepath.Join(shimRoot, expiredID))
	assert.DirExists(t, filepath.Join(shimRoot, olderCapID))
	require.Len(t, dry.Removed, 1)
	assert.Equal(t, ClassDispatchRun, dry.Removed[0].Class)
	assert.Equal(t, 2, dry.Removed[0].Count)

	// Real pass: deletes expiredID and olderCapID, keeps liveID, shared-cache, unsentID, newerKeptID, unprovenID.
	removedOrder = nil
	var realReport CleanupReport
	d.cleanRunDirs(t.Context(), &realReport, nil)
	assert.Equal(t, []string{expiredID, olderCapID}, removedOrder)
	assert.NoDirExists(t, filepath.Join(shimRoot, expiredID))
	assert.NoDirExists(t, filepath.Join(shimRoot, olderCapID))
	assert.DirExists(t, filepath.Join(shimRoot, liveID))
	assert.DirExists(t, filepath.Join(shimRoot, "shared-cache"))
	assert.DirExists(t, filepath.Join(shimRoot, unsentID))
	assert.DirExists(t, filepath.Join(shimRoot, newerKeptID))
	assert.DirExists(t, filepath.Join(shimRoot, unprovenID))
	require.Len(t, realReport.Removed, 1)
	assert.Equal(t, ClassDispatchRun, realReport.Removed[0].Class)
	assert.Equal(t, 2, realReport.Removed[0].Count)
	require.Len(t, realReport.Kept, 1)
	assert.Equal(t, ClassDispatchRun, realReport.Kept[0].Class)
	assert.Equal(t, unprovenID, realReport.Kept[0].ID)
	assert.Contains(t, realReport.Kept[0].Reason, KeepStopUnproven)
}

func TestOfferDeclinesWithReportLowDiskWhenInodesLow(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	plentyBytes := int64(50 << 30)
	lowInodes := uint64(10_000)
	d := New(Config{
		Disk: func(context.Context) nodeproto.DiskSpace {
			return nodeproto.DiskSpace{
				FreeBytes:   &plentyBytes,
				FloorBytes:  5 << 30,
				TrimBytes:   15 << 30,
				FreeInodes:  &lowInodes,
				FloorInodes: diskguard.DefaultFloorInodes,
			}
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	offer := nodeproto.Offer{DispatchID: platform.NewID("dsp")}
	require.NoError(t, d.offered(t.Context(), offer))

	outbox, err := db.Pending(t.Context())
	require.NoError(t, err)
	require.Len(t, outbox, 1)
	assert.Equal(t, nodeproto.ReportLowDisk, outbox[0].Kind)
}

func TestCleanRunDirsPreservesDispatchesReferencedByWorktrees(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	shimRoot := filepath.Join(root, "run")
	wtRoot := filepath.Join(root, "worktrees")
	require.NoError(t, os.MkdirAll(shimRoot, 0o700))
	require.NoError(t, os.MkdirAll(wtRoot, 0o700))

	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	expiredAt := now.Add(-10 * 24 * time.Hour)

	makeExpiredRun := func(id, worktreeDir string) string {
		dir := filepath.Join(shimRoot, id)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		if worktreeDir != "" {
			require.NoError(t, shim.WriteSpec(dir, shim.Spec{Dir: worktreeDir}))
			require.NoError(t, os.Chtimes(filepath.Join(dir, shim.SpecFile), expiredAt, expiredAt))
		}
		require.NoError(t, os.Chtimes(dir, expiredAt, expiredAt))
		return dir
	}

	// 1. Expired dispatch whose managed worktree still exists on disk (e.g. open Run or dirty worktree) -> skipped.
	wtPath := filepath.Join(wtRoot, platform.NewID("run"), platform.NewID("tsk"))
	require.NoError(t, os.MkdirAll(wtPath, 0o700))
	wtHeldID := platform.NewID("dsp")
	makeExpiredRun(wtHeldID, wtPath)

	// 2. Expired dispatch whose managed worktree was already removed -> removed.
	goneWT := filepath.Join(wtRoot, platform.NewID("run"), platform.NewID("tsk"))
	wtGoneID := platform.NewID("dsp")
	makeExpiredRun(wtGoneID, goneWT)

	// 3. Expired dispatch whose spec.Dir is a custom worktree outside WorktreeRoot -> removed.
	customWT := filepath.Join(root, "custom-repo")
	require.NoError(t, os.MkdirAll(customWT, 0o700))
	customID := platform.NewID("dsp")
	makeExpiredRun(customID, customWT)

	// 4. Expired dispatch without spec.json, but passed via keptWorktreeDispatches -> skipped.
	keptByMapID := platform.NewID("dsp")
	makeExpiredRun(keptByMapID, "")

	var removed []string
	d := New(Config{
		WorktreeRoot: wtRoot,
		Maintenance: &Maintenance{
			NodeHome:        root,
			ShimRoot:        shimRoot,
			RunDirRetention: 7 * 24 * time.Hour,
			Now:             func() time.Time { return now },
			CleanRunDir: func(_ context.Context, id string) error {
				removed = append(removed, id)
				return os.RemoveAll(filepath.Join(shimRoot, id))
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	kept := map[string]struct{}{keptByMapID: {}}
	var firstReport CleanupReport
	d.cleanRunDirs(t.Context(), &firstReport, kept)

	assert.ElementsMatch(t, []string{wtGoneID, customID}, removed)
	assert.DirExists(t, filepath.Join(shimRoot, wtHeldID))
	assert.DirExists(t, filepath.Join(shimRoot, keptByMapID))
	assert.NoDirExists(t, filepath.Join(shimRoot, wtGoneID))
	assert.NoDirExists(t, filepath.Join(shimRoot, customID))

	// Once the managed worktree is removed from disk, the next pass removes its run dir.
	require.NoError(t, os.RemoveAll(wtPath))
	removed = nil
	var secondReport CleanupReport
	d.cleanRunDirs(t.Context(), &secondReport, nil)

	assert.ElementsMatch(t, []string{wtHeldID, keptByMapID}, removed)
	assert.NoDirExists(t, filepath.Join(shimRoot, wtHeldID))
	assert.NoDirExists(t, filepath.Join(shimRoot, keptByMapID))
}
