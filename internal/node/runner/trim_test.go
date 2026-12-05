//go:build linux || darwin

package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// runFixture writes a run directory for id under sup: a journal, a temp directory with a file, and the named markers.
func runFixture(t *testing.T, sup *Supervisor, id string, markers ...string) string {
	t.Helper()

	dir := sup.dir(id)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp", "go-build"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tmp", "go-build", "entry"), make([]byte, 4096), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.JournalFile), make([]byte, 64<<10), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.SpecFile), []byte(`{}`), 0o600))
	for _, name := range markers {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(`{"code":0}`), 0o600))
	}

	return dir
}

func entries(t *testing.T, dir string) []string {
	t.Helper()

	list, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, entry := range list {
		names = append(names, entry.Name())
	}

	return names
}

// Scenario: issue #2079. A settled Dispatch's run directory (its exit written, its journal sent, its worker proven
// stopped) is listed for the disk guard and trimmed to its markers, its journal and temp directory gone; a later
// check of the same Dispatch, as its worktree's removal makes, still finds it stopped. A Dispatch the Supervisor
// follows, one without exit.json, one whose journal is not sent and one whose stop is not proven are not listed or
// keep everything.
func TestASettledRunDirectoryIsTrimmedToItsMarkers(t *testing.T) {
	t.Parallel()

	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	sup := newTestSupervisor(t, &Supervisor{Home: home})

	ids := map[string]string{}
	for _, name := range []string{"settled", "live", "noexit", "unsent", "unproven"} {
		ids[name] = platform.NewID("dsp")
	}
	settled := runFixture(t, sup, ids["settled"], shim.ExitFile, transcript.SentFile, neverStartedFile)
	live := runFixture(t, sup, ids["live"], shim.ExitFile, transcript.SentFile, neverStartedFile)
	require.True(t, sup.put(&Worker{id: ids["live"]}))
	noExit := runFixture(t, sup, ids["noexit"], transcript.SentFile, neverStartedFile)
	unsent := runFixture(t, sup, ids["unsent"], shim.ExitFile, neverStartedFile)
	unproven := runFixture(t, sup, ids["unproven"], shim.ExitFile, transcript.SentFile, shim.LaunchingFile)

	var listed []string
	for _, run := range sup.SettledRuns() {
		listed = append(listed, run.ID)
	}
	assert.ElementsMatch(t, []string{ids["settled"], ids["unproven"]}, listed)

	require.NoError(t, sup.TrimRun(t.Context(), ids["settled"]))
	assert.ElementsMatch(t, []string{shim.ExitFile, transcript.SentFile, trimmedFile}, entries(t, settled))
	require.NoError(t, sup.CheckStopped(ids["settled"], false), "the trimmed Dispatch is still proven stopped")
	for _, run := range sup.SettledRuns() {
		assert.NotEqual(t, ids["settled"], run.ID, "a trimmed directory is not listed again")
	}

	for id, dir := range map[string]string{
		ids["live"]: live, ids["noexit"]: noExit, ids["unsent"]: unsent, ids["unproven"]: unproven,
	} {
		before := entries(t, dir)
		require.ErrorIs(t, sup.TrimRun(t.Context(), id), diskguard.ErrInUse, id)
		assert.Equal(t, before, entries(t, dir), id)
		assert.FileExists(t, filepath.Join(dir, shim.JournalFile), id)
	}
}
