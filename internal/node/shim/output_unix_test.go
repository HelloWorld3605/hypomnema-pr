//go:build unix

package shim

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowJournal is a journal file whose first sync takes delay, as a disk under load may.
type slowJournal struct {
	*os.File
	delay time.Duration
	once  sync.Once
}

func (j *slowJournal) Sync() error {
	j.once.Do(func() { time.Sleep(j.delay) })
	return j.File.Sync()
}

// Scenario (issue #1705, review of PR 1): the worker writes a line, and while the journal syncs it for longer than
// outputWait, writes another and exits, by itself or leaving a holder of its stdout. A slow copy is not a held pipe:
// every line the worker wrote reaches the journal before the output is finished.
func TestASlowJournalKeepsEveryLineTheWorkerWrote(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	require.NoError(t, err)
	for _, mode := range []string{"slow-lines", "slow-lines-holder"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			file, err := os.Create(filepath.Join(dir, JournalFile)) //nolint:gosec // the test's own directory
			require.NoError(t, err)
			t.Cleanup(func() { _ = file.Close() })
			worker := exec.CommandContext(t.Context(), exe, "shim-test-worker", mode) //nolint:gosec // the test binary
			worker.Dir = dir
			out, err := newOutput(worker, &slowJournal{File: file, delay: 2 * outputWait})
			require.NoError(t, err)
			startErr := worker.Start()
			out.started()
			require.NoError(t, startErr)
			_ = worker.Wait()
			if mode == "slow-lines-holder" {
				raw, err := os.ReadFile(filepath.Join(dir, "holder.pid")) //nolint:gosec // the test's own directory
				require.NoError(t, err)
				holder, err := strconv.Atoi(string(raw))
				require.NoError(t, err)
				t.Cleanup(func() { _ = syscall.Kill(holder, syscall.SIGKILL) })
			}

			finished := make(chan error, 1)
			go func() { finished <- out.finish() }()
			select {
			case err := <-finished:
				require.NoError(t, err)
			case <-time.After(10 * time.Second):
				t.Fatal("the output was not finished")
			}

			raw, err := os.ReadFile(file.Name())
			require.NoError(t, err)
			assert.Equal(t, "first line\nsecond line\n", string(raw))
		})
	}
}
