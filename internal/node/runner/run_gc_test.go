package runner

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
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

	// Real pass frees the dispatch run dir down to its trim markers (issue #2099).
	require.NoError(t, s.CleanRunDir(t.Context(), id))
	assert.NoDirExists(t, filepath.Join(dir, "tmp"))
	assert.NoFileExists(t, filepath.Join(dir, "stderr.log"))
}

// Scenario: issue #2099. The settled run-directory GC (#2082) frees a Dispatch's journal and temp directory, and a
// later check of the same Dispatch still finds its worker stopped: a worktree's removal asks it with missingOK false
// for every Dispatch the control plane accepted there (daemon worktreeStopped), and before the fix the whole
// directory was gone, so the worktree was kept as in use on every pass, forever. A trimmed directory holds only its
// markers, and the journal's sent mark keeps the transcript forwarder from reading it again.
func TestARunDirectoryTheGCFreedStillProvesItsStop(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("RemoveManagedTree requires Unix mount table")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	id := platform.NewID("dsp")
	dir := filepath.Join(home, "run", id)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp", "go-build"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmp", "go-build", "entry"), make([]byte, 4096), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, neverStartedFile), nil, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.JournalFile), make([]byte, 64<<10), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":0}`), 0o600))

	s := newTestSupervisor(t, &Supervisor{
		Home:   home,
		Logger: slog.New(slog.DiscardHandler),
		Tagged: func(map[string]bool) map[string][]int { return nil },
	})
	require.NoError(t, s.CheckStopped(id, false), "proven stopped before the GC")

	require.NoError(t, s.CleanRunDir(t.Context(), id))

	assert.NoFileExists(t, filepath.Join(dir, shim.JournalFile), "the journal is freed")
	assert.NoDirExists(t, filepath.Join(dir, "tmp"), "the temp directory is freed")
	require.NoError(t, s.CheckStopped(id, false), "still proven stopped, so its worktree can go")
	assert.FileExists(t, filepath.Join(dir, "sent.done"), "the forwarder does not read the freed journal again")

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.ElementsMatch(t, []string{"trimmed", "sent.done"}, names)

	require.NoError(t, s.CleanRunDir(t.Context(), id), "freeing it again changes nothing")
	require.NoError(t, s.CheckStopped(id, false))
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

// Scenario: issue #2112. A hand-placed regular file named "trimmed" (empty, mismatched dispatch ID, missing sent.done,
// or symlink) in a node-managed run dir without other stop proof must not be trusted by CheckStopped or CleanRunDir.
func TestHandPlacedTrimmedMarkerIsNotTrusted(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	s := newTestSupervisor(t, &Supervisor{
		Home:   home,
		Logger: slog.New(slog.DiscardHandler),
		Tagged: func(map[string]bool) map[string][]int { return nil },
	})

	cases := []struct {
		name  string
		setup func(t *testing.T, dir, id string)
	}{
		{
			name: "empty regular file",
			setup: func(t *testing.T, dir, _ string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(dir, transcript.SentFile), nil, 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, shim.TrimmedFile), nil, 0o600))
			},
		},
		{
			name: "mismatched dispatch id",
			setup: func(t *testing.T, dir, _ string) {
				t.Helper()
				raw, err := json.Marshal(shim.Trimmed{DispatchID: platform.NewID("dsp")})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, transcript.SentFile), nil, 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, shim.TrimmedFile), raw, 0o600))
			},
		},
		{
			name: "missing sent.done",
			setup: func(t *testing.T, dir, id string) {
				t.Helper()
				raw, err := json.Marshal(shim.Trimmed{DispatchID: id})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, shim.TrimmedFile), raw, 0o600))
			},
		},
		{
			name: "symlink to valid record",
			setup: func(t *testing.T, dir, id string) {
				t.Helper()
				if runtime.GOOS == "windows" {
					t.Skip("symlinks require elevated privilege on Windows")
				}
				raw, err := json.Marshal(shim.Trimmed{DispatchID: id})
				require.NoError(t, err)
				target := filepath.Join(dir, "other")
				require.NoError(t, os.WriteFile(target, raw, 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, transcript.SentFile), nil, 0o600))
				require.NoError(t, os.Symlink(target, filepath.Join(dir, shim.TrimmedFile)))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id := platform.NewID("dsp")
			dir := filepath.Join(home, "run", id)
			require.NoError(t, os.MkdirAll(dir, 0o700))
			journal := filepath.Join(dir, shim.JournalFile)
			require.NoError(t, os.WriteFile(journal, []byte("{\"ok\":true}\n"), 0o600))
			tc.setup(t, dir, id)

			require.ErrorIs(t, s.CheckStopped(id, false), diskguard.ErrInUse)
			if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
				require.ErrorIs(t, s.CleanRunDir(t.Context(), id), diskguard.ErrInUse)
				assert.FileExists(t, journal, "journal must not be deleted without valid stop proof")
			}
		})
	}
}
