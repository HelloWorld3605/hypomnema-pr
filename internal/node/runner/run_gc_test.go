package runner

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestSupervisorCleanRunDirRejectsNonDispatchID(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	sibling := filepath.Join(home, "run", "shared-cache")
	require.NoError(t, os.MkdirAll(sibling, 0o700))

	s := newTestSupervisor(t, &Supervisor{Home: home, Logger: slog.New(slog.DiscardHandler)})
	err := s.CleanRunDir(t.Context(), "shared-cache")
	require.ErrorContains(t, err, "not a Dispatch id")
	assert.DirExists(t, sibling)
}

func TestSupervisorCleanRunDirRemovesStoppedDispatch(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("RemoveManagedTree requires Unix mount table")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	id := platform.NewID("dsp")
	dir := filepath.Join(home, "run", id)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, neverStartedFile), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "stderr.log"), []byte("log"), 0o600))

	s := newTestSupervisor(t, &Supervisor{
		Home:   home,
		Logger: slog.New(slog.DiscardHandler),
		Tagged: func(map[string]bool) map[string][]int { return nil },
	})

	// Dry run leaves directory intact.
	require.NoError(t, s.CleanRunDir(diskguard.WithDryRun(t.Context()), id))
	assert.DirExists(t, dir)

	// Real pass removes the entire dispatch run dir.
	require.NoError(t, s.CleanRunDir(t.Context(), id))
	assert.NoDirExists(t, dir)
}

func TestSupervisorCheckStoppedMissingRunDir(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(home, "run"), 0o700))

	s := newTestSupervisor(t, &Supervisor{
		Home:   home,
		Logger: slog.New(slog.DiscardHandler),
		Tagged: func(map[string]bool) map[string][]int { return nil },
	})

	id := platform.NewID("dsp")

	// Accepted dispatch whose run dir is missing -> ErrStopUnproven (not bare ErrInUse).
	err = s.CheckStopped(id, false)
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	require.ErrorIs(t, err, diskguard.ErrInUse)
	require.ErrorContains(t, err, "run directory is missing")
	assert.False(t, s.Stopped(id, false))

	// Unaccepted dispatch (missingOK=true) with missing run dir -> proven stopped.
	require.NoError(t, s.CheckStopped(id, true))
	assert.True(t, s.Stopped(id, true))
}
