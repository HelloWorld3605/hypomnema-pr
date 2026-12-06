package daemon

import (
	"bytes"
	"context"
	"encoding/json"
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
			require.NoError(t, os.Chtimes(filepath.Join(dir, shim.WorktreeFile), expiredAt, expiredAt))
		}
		require.NoError(t, os.Chtimes(dir, expiredAt, expiredAt))
		return dir
	}

	// 1. Expired dispatch whose managed worktree still exists on disk (e.g. open Run or dirty worktree) -> skipped,
	//    even after shim.Main deletes spec.json (issue #2112).
	wtPath := filepath.Join(wtRoot, platform.NewID("run"), platform.NewID("tsk"))
	require.NoError(t, os.MkdirAll(wtPath, 0o700))
	wtHeldID := platform.NewID("dsp")
	wtHeldDir := makeExpiredRun(wtHeldID, wtPath)
	require.NoError(t, os.Remove(filepath.Join(wtHeldDir, shim.SpecFile)))
	require.NoError(t, os.Chtimes(filepath.Join(wtHeldDir, shim.WorktreeFile), expiredAt, expiredAt))
	require.NoError(t, os.Chtimes(wtHeldDir, expiredAt, expiredAt))

	// 1b. Pre-upgrade expired dispatch without spec.json or worktree file, but with bridge/agent.json -> skipped.
	bridgeWTPath := filepath.Join(wtRoot, platform.NewID("run"), platform.NewID("tsk"))
	require.NoError(t, os.MkdirAll(bridgeWTPath, 0o700))
	bridgeHeldID := platform.NewID("dsp")
	bridgeHeldDir := makeExpiredRun(bridgeHeldID, "")
	require.NoError(t, os.MkdirAll(filepath.Join(bridgeHeldDir, "bridge"), 0o700))
	agentRaw, err := json.Marshal(struct {
		Worktree string `json:"worktree"`
	}{Worktree: bridgeWTPath})
	require.NoError(t, err)
	agentPath := filepath.Join(bridgeHeldDir, "bridge", "agent.json")
	require.NoError(t, os.WriteFile(agentPath, agentRaw, 0o600))
	require.NoError(t, os.Chtimes(agentPath, expiredAt, expiredAt))
	require.NoError(t, os.Chtimes(filepath.Join(bridgeHeldDir, "bridge"), expiredAt, expiredAt))
	require.NoError(t, os.Chtimes(bridgeHeldDir, expiredAt, expiredAt))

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
	assert.DirExists(t, filepath.Join(shimRoot, bridgeHeldID))
	assert.DirExists(t, filepath.Join(shimRoot, keptByMapID))
	assert.NoDirExists(t, filepath.Join(shimRoot, wtGoneID))
	assert.NoDirExists(t, filepath.Join(shimRoot, customID))

	// Once the managed worktrees are removed from disk, the next pass removes their run dirs.
	require.NoError(t, os.RemoveAll(wtPath))
	require.NoError(t, os.RemoveAll(bridgeWTPath))
	removed = nil
	var secondReport CleanupReport
	d.cleanRunDirs(t.Context(), &secondReport, nil)

	assert.ElementsMatch(t, []string{wtHeldID, bridgeHeldID, keptByMapID}, removed)
	assert.NoDirExists(t, filepath.Join(shimRoot, wtHeldID))
	assert.NoDirExists(t, filepath.Join(shimRoot, bridgeHeldID))
	assert.NoDirExists(t, filepath.Join(shimRoot, keptByMapID))
}

// Scenario: issue #2099. A run directory the GC already freed keeps only its markers ("trimmed" and the journal's
// sent mark); later passes leave it alone however old it is, so the record does not count it removed again.
func TestCleanRunDirsSkipsADirectoryAlreadyFreed(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	shimRoot := filepath.Join(root, "run")
	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour)
	freed := platform.NewID("dsp")
	dir := filepath.Join(shimRoot, freed)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	trimmedRaw, err := json.Marshal(shim.Trimmed{DispatchID: freed})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.TrimmedFile), trimmedRaw, 0o600))
	require.NoError(t, os.Chtimes(filepath.Join(dir, shim.TrimmedFile), old, old))
	require.NoError(t, os.WriteFile(filepath.Join(dir, transcriptSentDone), nil, 0o600))
	require.NoError(t, os.Chtimes(filepath.Join(dir, transcriptSentDone), old, old))
	require.NoError(t, os.Chtimes(dir, old, old))

	var called []string
	d := New(Config{
		WorktreeRoot: filepath.Join(root, "worktrees"),
		Maintenance: &Maintenance{
			NodeHome: root, ShimRoot: shimRoot, Now: func() time.Time { return now },
			CleanRunDir: func(_ context.Context, id string) error {
				called = append(called, id)
				return nil
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))

	var r CleanupReport
	d.cleanRunDirs(t.Context(), &r, nil)
	assert.Empty(t, called)
	assert.Empty(t, r.Removed)
}

// Scenario: review round 1 of PR #2090. Freeing a run directory stopped half-way (the node stopped or a removal
// failed): it has its trim mark, written at the start, and still holds its journal and temp directory, and the marks
// made its age look new. The next pass finishes it first, whatever its age, and it counts in no size budget, so the
// cap never evicts a newer directory in its place. A directory not trimmed keeps its age.
func TestCleanRunDirsFinishesAHalfFreedDirectoryFirst(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	setup := func(t *testing.T, maxBytes int64) (*Daemon, string, *[]string) {
		t.Helper()
		root, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		shimRoot := filepath.Join(root, "run")
		db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, db.Close()) })
		var called []string
		d := New(Config{
			WorktreeRoot: filepath.Join(root, "worktrees"),
			Maintenance: &Maintenance{
				NodeHome: root, ShimRoot: shimRoot, Now: func() time.Time { return now },
				RunDirRetention: 7 * 24 * time.Hour, RunDirMaxBytes: maxBytes,
				CleanRunDir: func(_ context.Context, id string) error {
					called = append(called, id)
					return nil
				},
			},
		}, db, nil, slog.New(slog.DiscardHandler))
		return d, shimRoot, &called
	}
	// runDir writes a run directory of size bytes whose entries and directory are age old; half adds the marks a
	// freeing that stopped half-way leaves, written just now.
	runDir := func(t *testing.T, shimRoot string, age time.Duration, size int, half bool) string {
		t.Helper()
		id := platform.NewID("dsp")
		dir := filepath.Join(shimRoot, id)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		ts := now.Add(-age)
		journal := filepath.Join(dir, shim.JournalFile)
		require.NoError(t, os.WriteFile(journal, bytes.Repeat([]byte("a"), size), 0o600))
		require.NoError(t, os.Chtimes(journal, ts, ts))
		sent := filepath.Join(dir, transcriptSentDone)
		require.NoError(t, os.WriteFile(sent, nil, 0o600))
		require.NoError(t, os.Chtimes(sent, ts, ts))
		if half {
			marked := now.Add(-time.Minute)
			require.NoError(t, os.WriteFile(filepath.Join(dir, transcriptSentDone), nil, 0o600))
			require.NoError(t, os.Chtimes(filepath.Join(dir, transcriptSentDone), marked, marked))
			trimmedRaw, err := json.Marshal(shim.Trimmed{DispatchID: id})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, shim.TrimmedFile), trimmedRaw, 0o600))
			require.NoError(t, os.Chtimes(filepath.Join(dir, shim.TrimmedFile), marked, marked))
			require.NoError(t, os.Chtimes(dir, marked, marked))
			return id
		}
		require.NoError(t, os.Chtimes(dir, ts, ts))
		return id
	}

	t.Run("under the retention", func(t *testing.T) {
		t.Parallel()
		d, shimRoot, called := setup(t, 1<<30)
		half := runDir(t, shimRoot, 8*24*time.Hour, 1024, true)
		young := runDir(t, shimRoot, time.Hour, 1024, false)

		var r CleanupReport
		d.cleanRunDirs(t.Context(), &r, nil)
		assert.Equal(t, []string{half}, *called, "the half-freed directory is finished; the young one keeps its age")
		assert.NotContains(t, *called, young)
	})

	t.Run("over the size budget", func(t *testing.T) {
		t.Parallel()
		d, shimRoot, called := setup(t, 160<<10)
		half := runDir(t, shimRoot, 3*24*time.Hour, 128<<10, true)
		newer := runDir(t, shimRoot, time.Hour, 128<<10, false)

		var r CleanupReport
		d.cleanRunDirs(t.Context(), &r, nil)
		assert.Equal(t, []string{half}, *called, "the half-freed directory goes, and the newer one fits the budget")
		assert.NotContains(t, *called, newer)
	})
}
