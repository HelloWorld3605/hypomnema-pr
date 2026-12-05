//go:build linux

package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// unproven is what the runner says of a Dispatch whose worker's stop is not proven (issue #1705, D3).
const unproven = "no memory scope: a stop cannot be proven (strict rule)"

// Scenario (issue #1705, D3, the users of Stopped): an ended Dispatch whose worker's stop is not proven keeps the
// worktree of its finished Run, and the cleanup's report says why.
func TestAnUnprovenStopKeepsItsWorktreeWithTheReason(t *testing.T) {
	t.Parallel()
	w := newSweepWorld(t)
	w.d.cfg.Maintenance.Stopped = func(string, bool) error {
		return fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, unproven)
	}

	r := w.pass(t, t.Context())

	assert.DirExists(t, w.finished)
	assert.Contains(t, r.Kept, ReportItem{
		Class: ClassWorktree, ID: w.runID + "/" + w.finishedTask, Reason: KeepStopUnproven + ": " + unproven,
	})
}

// Scenario: no Dispatch is live, and a legacy/ended dsp_* reports ErrStopUnproven. The pnpm prune is not wedged
// by historical stop-unproven directories, while an actively running worker (ErrInUse without ErrStopUnproven)
// still blocks pnpm prune and records ClassPnpmStore as kept (act_runner runner.go:207-225,254-289).
func TestUnprovenStopDoesNotBlockPnpmPruneWhileActiveInUseDoes(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	run := filepath.Join(home, "run")
	kept := platform.NewID("dsp")
	require.NoError(t, os.MkdirAll(filepath.Join(run, kept), 0o700))
	stopErr := fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, unproven)
	goTrimmed, pruned := false, false
	d := New(Config{Maintenance: &Maintenance{
		NodeHome: home, ShimRoot: run,
		Stopped: func(string, bool) error { return stopErr },
		TrimCaches: func(_ context.Context, whileIdle func(func())) bool {
			goTrimmed = true
			whileIdle(func() { pruned = true })
			return false
		},
	}}, openState(t), nil, slog.New(slog.DiscardHandler))

	var r CleanupReport
	d.trimCaches(t.Context(), &r)

	assert.True(t, goTrimmed, "the Go cache trim runs")
	assert.True(t, pruned, "stop-unproven legacy dsp_* does not wedge pnpm prune")
	assert.Empty(t, r.Kept)

	// An actively running worker (ErrInUse without ErrStopUnproven) still blocks pnpm prune.
	pruned = false
	stopErr = diskguard.ErrInUse
	r = CleanupReport{}
	d.trimCaches(t.Context(), &r)

	assert.False(t, pruned, "an active worker blocks pnpm prune")
	assert.Equal(t, []ReportItem{{Class: ClassPnpmStore, ID: kept, Reason: KeepInUse}}, r.Kept)
}
