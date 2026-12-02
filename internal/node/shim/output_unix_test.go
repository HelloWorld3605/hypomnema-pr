//go:build unix

package shim

import (
	"errors"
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

// startTestOutput starts the test worker in mode in dir, its stdout going to journal through an output, as the shim
// starts its worker; the test process is the worker's parent and no subreaper, so a holder the worker leaves is
// outside any tree the test drains.
func startTestOutput(t *testing.T, mode, dir string, journal syncWriter) (*exec.Cmd, *output) {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	worker := exec.CommandContext(t.Context(), exe, "shim-test-worker", mode) //nolint:gosec // the test binary
	worker.Dir = dir
	out, err := newOutput(worker, journal)
	require.NoError(t, err)
	startErr := worker.Start()
	out.started()
	require.NoError(t, startErr)
	return worker, out
}

// killHolder kills the holder the worker left in dir, which the test started.
func killHolder(t *testing.T, dir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "holder.pid")) //nolint:gosec // the test's own directory
	require.NoError(t, err)
	holder, err := strconv.Atoi(string(raw))
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(holder, syscall.SIGKILL) })
}

// Scenario (issue #1705, review of PR 1, round 2): the worker exits and leaves, outside the tree the shim drains (as
// launchd adopts it on macOS), a holder of its stdout that writes a line every 200 ms and never stops. The holder
// cannot keep the output open: finish returns within one bound of outputWait after it is called, and the worker's
// own lines are in the journal.
func TestAHolderOutsideTheTreeCannotHoldTheOutputOpen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, err := os.Create(filepath.Join(dir, JournalFile)) //nolint:gosec // the test's own directory
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	worker, out := startTestOutput(t, "ticking-lines", dir, file)
	_ = worker.Wait()
	killHolder(t, dir)

	began := time.Now()
	finished := make(chan error, 1)
	go func() { finished <- out.finish() }()
	select {
	case err := <-finished:
		require.NoError(t, err)
	case <-time.After(5 * outputWait):
		t.Fatalf("the output was still open %s after finish, held by a writer outside the tree", 5*outputWait)
	}
	assert.Less(t, time.Since(began), 3*outputWait)

	raw, err := os.ReadFile(file.Name())
	require.NoError(t, err)
	assert.Contains(t, string(raw), "first line\n")
	assert.Contains(t, string(raw), "second line\n")
}

// brokenJournal is a journal file that cannot be written, as on a full disk.
type brokenJournal struct{}

func (brokenJournal) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func (brokenJournal) Sync() error { return nil }

// Scenario (issue #1705, review of PR 1, round 2): the journal cannot be written and the worker writes more than its
// pipe holds. The copy stops and closes the pipe, so the worker gets a write error and exits instead of blocking on
// a full pipe, and finish reports the journal's error.
func TestAJournalErrorDoesNotBlockTheWorker(t *testing.T) {
	t.Parallel()
	worker, out := startTestOutput(t, "flood", t.TempDir(), brokenJournal{})
	waited := make(chan struct{})
	go func() { _ = worker.Wait(); close(waited) }()
	finished := false
	t.Cleanup(func() {
		if !finished {
			_ = out.finish()
			<-waited
		}
	})

	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker was blocked writing to its stdout after the journal failed")
	}
	finished = true
	require.ErrorContains(t, out.finish(), "no space left on device")
}
