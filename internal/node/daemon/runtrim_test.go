package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// runVolume is a node whose worktree volume is a counter: freeing a run directory adds its size to the free space.
type runVolume struct {
	free    int64
	sizes   map[string]int64
	trimmed []string
}

func newRunTrimDaemon(t *testing.T, v *runVolume, runs []SettledRun, held ...string) *Daemon {
	t.Helper()

	ctx := t.Context()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	shimRoot := filepath.Join(home, "run")
	for _, run := range runs {
		require.NoError(t, os.MkdirAll(filepath.Join(shimRoot, run.ID), 0o700))
	}
	db, err := statedb.Open(ctx, filepath.Join(home, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	for _, id := range held {
		accept := nodeproto.Report{ReportID: "rep_" + id, Kind: nodeproto.ReportAccept, DispatchID: id}
		added, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: id}, accept)
		require.NoError(t, err)
		require.True(t, added)
	}

	const floor = 100
	space := func(context.Context) nodeproto.DiskSpace {
		free := v.free
		return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: 150}
	}

	return New(Config{
		WorktreeRoot: filepath.Join(home, "worktrees"),
		Disk:         space,
		Maintenance: &Maintenance{
			NodeHome: home, ShimRoot: shimRoot,
			TrimCaches:  func(ctx context.Context, _ func(func())) bool { return !space(ctx).AllowsWork() },
			SettledRuns: func() []SettledRun { return runs },
			TrimRun: func(_ context.Context, id string) error {
				v.trimmed = append(v.trimmed, id)
				v.free += v.sizes[id]
				return nil
			},
		},
	}, db, nil, slog.New(slog.DiscardHandler))
}

// Scenario: issue #2079. A node whose worktree volume is below its floor after the caches' trim frees the run
// directories of settled Dispatches, oldest settled first, and stops as soon as it is above the floor: the newest
// keeps its journal. A Dispatch the node's state still holds keeps its directory, however old.
func TestSettledRunDirectoriesAreFreedOldestFirstUnderTheFloor(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC)
	runs := []SettledRun{
		{ID: "dsp_newest", Settled: at.Add(3 * time.Hour)},
		{ID: "dsp_oldest", Settled: at},
		{ID: "dsp_held", Settled: at.Add(time.Minute)},
		{ID: "dsp_middle", Settled: at.Add(time.Hour)},
	}
	v := &runVolume{free: 40, sizes: map[string]int64{"dsp_oldest": 30, "dsp_middle": 40, "dsp_newest": 50}}
	d := newRunTrimDaemon(t, v, runs, "dsp_held")

	var r CleanupReport
	blocked := d.trimCaches(t.Context(), &r)

	assert.Equal(t, []string{"dsp_oldest", "dsp_middle"}, v.trimmed, "oldest first, until above the floor")
	assert.False(t, blocked, "the volume is above its floor again")
	assert.Contains(t, r.Kept, ReportItem{Class: ClassRunDir, ID: "dsp_held", Reason: KeepInUse})
	require.Len(t, r.Removed, 1)
	assert.Equal(t, ClassRunDir, r.Removed[0].Class)
	assert.Equal(t, 2, r.Removed[0].Count)
}

// Scenario: issue #2079. Above the floor, no run directory is freed, however many there are: they go only when the
// node would take no new work otherwise.
func TestNoRunDirectoryIsFreedAboveTheFloor(t *testing.T) {
	t.Parallel()

	runs := []SettledRun{{ID: "dsp_old", Settled: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}}
	v := &runVolume{free: 120, sizes: map[string]int64{"dsp_old": 30}}
	d := newRunTrimDaemon(t, v, runs)

	var r CleanupReport
	assert.False(t, d.trimCaches(t.Context(), &r))
	assert.Empty(t, v.trimmed)
	assert.Empty(t, r.Removed)
}
