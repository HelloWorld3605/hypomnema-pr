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

// Scenario (issue #1705, D3, the users of Stopped): no Dispatch is live, but one's stop is not proven. The pnpm prune,
// which waits for no worker to run, does not run, and the report says which Dispatch kept it and why; the Go and
// golangci-lint cache trims, which do not wait for that, still run.
func TestAnUnprovenStopBlocksThePnpmPruneButNotTheGoTrim(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	run := filepath.Join(home, "run")
	kept := platform.NewID("dsp")
	require.NoError(t, os.MkdirAll(filepath.Join(run, kept), 0o700))
	stopped := false
	goTrimmed, pruned := false, false
	d := New(Config{Maintenance: &Maintenance{
		NodeHome: home, ShimRoot: run,
		Stopped: func(id string, _ bool) error {
			if stopped {
				return nil
			}
			return fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, unproven)
		},
		TrimCaches: func(_ context.Context, whileIdle func(func())) bool {
			goTrimmed = true
			whileIdle(func() { pruned = true })
			return false
		},
	}}, openState(t), nil, slog.New(slog.DiscardHandler))

	var r CleanupReport
	d.trimCaches(t.Context(), &r)

	assert.True(t, goTrimmed, "the Go cache trim runs")
	assert.False(t, pruned, "the pnpm prune waits for the stop's proof")
	assert.Equal(t, []ReportItem{{Class: ClassPnpmStore, ID: kept, Reason: KeepStopUnproven + ": " + unproven}}, r.Kept)

	stopped = true
	r = CleanupReport{}
	d.trimCaches(t.Context(), &r)

	assert.True(t, pruned, "once the stop is proven the prune runs")
	assert.Empty(t, r.Kept)
}
