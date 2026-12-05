package diskguard

import (
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestDiskPolicyValidation(t *testing.T) {
	t.Parallel()
	defaults := DefaultPolicy()
	assert.Equal(t, Policy{
		FloorBytes: 5 << 30, TrimPercent: 15, TargetPercent: 20, FloorInodes: DefaultFloorInodes,
	}, defaults)
	require.NoError(t, defaults.Validate())

	for _, policy := range []Policy{
		{FloorBytes: 0, TrimPercent: 15, TargetPercent: 20},
		{FloorBytes: 1, TrimPercent: 0, TargetPercent: 20},
		{FloorBytes: 1, TrimPercent: 20, TargetPercent: 20},
		{FloorBytes: 1, TrimPercent: 20, TargetPercent: 15},
		{FloorBytes: 1, TrimPercent: 15, TargetPercent: 101},
	} {
		assert.Error(t, policy.Validate())
	}
}

func TestDiskSpaceInodeWatermark(t *testing.T) {
	t.Parallel()
	plentyBytes := int64(50 << 30)
	lowInodes := uint64(100_000)
	okInodes := uint64(300_000)

	// Plenty of free bytes, but free inodes below floor -> blocks work.
	low := nodeproto.DiskSpace{
		FreeBytes:   &plentyBytes,
		FloorBytes:  5 << 30,
		TrimBytes:   15 << 30,
		FreeInodes:  &lowInodes,
		FloorInodes: DefaultFloorInodes,
	}
	assert.True(t, low.LowInodes())
	assert.False(t, low.AllowsWork())
	assert.True(t, low.Valid())

	// Free inodes at/above floor -> allows work.
	ok := low
	ok.FreeInodes = &okInodes
	assert.False(t, ok.LowInodes())
	assert.True(t, ok.AllowsWork())

	// Inodes not reported (e.g. Windows or Files == 0) -> allows work based on bytes.
	unreported := low
	unreported.FreeInodes = nil
	assert.False(t, unreported.LowInodes())
	assert.True(t, unreported.AllowsWork())

	// FloorInodes == 0 disables inode watermark.
	disabled := low
	disabled.FloorInodes = 0
	assert.False(t, disabled.LowInodes())
	assert.True(t, disabled.AllowsWork())
}

func TestCachesTrimTriggersAndBlocksOnLowInodes(t *testing.T) {
	t.Parallel()
	plentyBytes := int64(50 << 30)
	lowInodes := uint64(50_000)
	okInodes := uint64(300_000)

	t.Run("low inodes triggers trim and reports blocked when still low", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		caches := Caches{
			Policy:       DefaultPolicy(),
			WorktreeRoot: home,
			UserHome:     home,
			Logger:       slog.New(slog.DiscardHandler),
			measure: func(context.Context) (nodeproto.DiskSpace, int64) {
				return nodeproto.DiskSpace{
					FreeBytes:   &plentyBytes,
					FloorBytes:  5 << 30,
					TrimBytes:   15 << 30,
					FreeInodes:  &lowInodes,
					FloorInodes: DefaultFloorInodes,
				}, 20 << 30
			},
		}
		assert.True(t, caches.Trim(t.Context(), func(fn func()) { fn() }))
	})

	t.Run("inodes above floor does not trim or block", func(t *testing.T) {
		t.Parallel()
		home := t.TempDir()
		idleCalled := false
		caches := Caches{
			Policy:       DefaultPolicy(),
			WorktreeRoot: home,
			UserHome:     home,
			Logger:       slog.New(slog.DiscardHandler),
			measure: func(context.Context) (nodeproto.DiskSpace, int64) {
				return nodeproto.DiskSpace{
					FreeBytes:   &plentyBytes,
					FloorBytes:  5 << 30,
					TrimBytes:   15 << 30,
					FreeInodes:  &okInodes,
					FloorInodes: DefaultFloorInodes,
				}, 20 << 30
			},
		}
		assert.False(t, caches.Trim(t.Context(), func(fn func()) { idleCalled = true; fn() }))
		assert.False(t, idleCalled)
	})
}
