package shim

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// record is exit.json as the daemon reads it, with the Reaped diagnostic of issue #1705's D1.
type record struct {
	Code   int    `json:"code"`
	Signal string `json:"signal"`
	Error  string `json:"error"`
	Reaped bool   `json:"reaped"`
}

// requireSubreaper skips where the kernel cannot make the shim its worker's subreaper (PR_SET_CHILD_SUBREAPER).
func requireSubreaper(t *testing.T) {
	t.Helper()
	var flag int32
	//nolint:gosec // PR_GET_CHILD_SUBREAPER writes the flag through this pointer
	if err := unix.Prctl(unix.PR_GET_CHILD_SUBREAPER, uintptr(unsafe.Pointer(&flag)), 0, 0, 0); err != nil {
		t.Skipf("no child subreaper on this kernel: %v", err)
	}
}

// bystander is a process the test starts outside every shim's tree, in a group of its own, as the daemon starts a
// background command (nodeexec) or the emulator: the shim's kill and drain must leave it alone.
func bystander(t *testing.T) (int, <-chan struct{}) {
	t.Helper()
	other := exec.CommandContext(t.Context(), "sleep", "60")
	detach(other)
	require.NoError(t, other.Start())
	done := make(chan struct{})
	go func() { _ = other.Wait(); close(done) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-done })
	return other.Process.Pid, done
}

// journalLines is what a holder worker's journal must hold: every line it wrote, and its last line given a newline
// when it ended by itself.
func journalLines(mode string) string {
	var want strings.Builder
	for line := range holderLines {
		_, _ = fmt.Fprintf(&want, `{"line":%d,"pad":"%s"}`+"\n", line, strings.Repeat("x", 80))
	}
	switch mode {
	case "holder-stdin":
		want.WriteString(`{"stdin":"closed"}` + "\n" + `{"last":true}` + "\n")
	case "holder":
		want.WriteString(`{"last":true}` + "\n")
	}
	return want.String()
}

// awaitRecord reads exit.json as soon as it appears, within limit, with the journal as it was at that moment.
func awaitRecord(t *testing.T, dir string, limit time.Duration) (record, string) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		raw, err := os.ReadFile(filepath.Join(dir, ExitFile)) //nolint:gosec // the test's own directory
		if err == nil {
			journal, err := os.ReadFile(filepath.Join(dir, JournalFile)) //nolint:gosec // the test's own directory
			require.NoError(t, err)
			var exit record
			require.NoError(t, json.Unmarshal(raw, &exit))
			return exit, string(journal)
		}
		require.ErrorIs(t, err, os.ErrNotExist)
		if !time.Now().Before(deadline) {
			t.Fatalf("no %s within %s of the worker's exit", ExitFile, limit)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// gone says the kernel has no process with pid: it was killed and reaped, not left a zombie or alive.
func gone(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

// Scenario (issue #1705, acceptance check 1): the worker double-forks a holder that calls setsid and keeps the
// worker's stdout open, writes its lines, and ends by itself or when its stdin is closed. The holder cannot hide the
// exit: within 3 s exit.json is there, written after the shim killed and reaped its whole tree (Reaped, the holder
// gives ESRCH) and after every journal line, the last one completed, was on disk. A process the shim did not start
// (a background command's or the emulator's stand-in) is untouched.
func TestAWorkersExitIsRecordedAfterItsTreeIsReaped(t *testing.T) {
	t.Parallel()
	requireSubreaper(t)
	for _, mode := range []string{"holder", "holder-stdin"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			other, otherDone := bystander(t)
			dir, _, holder := startShimUntil(t, mode, "holder.pid")
			if mode == "holder-stdin" {
				require.NoError(t, Send(t.Context(), dir, []byte(CloseLine)))
			}

			exit, journal := awaitRecord(t, dir, 3*time.Second)

			assert.Equal(t, 0, exit.Code)
			assert.Empty(t, exit.Signal)
			assert.Empty(t, exit.Error)
			assert.True(t, exit.Reaped, "the record was written before the drain reached ECHILD")
			assert.True(t, gone(holder), "holder %d outlived the record", holder)
			assert.Equal(t, journalLines(mode), journal)
			select {
			case <-otherDone:
				t.Errorf("process %d, which the shim did not start, was stopped", other)
			default:
				assert.True(t, Alive(other))
			}
		})
	}
}

// Scenario: a stop of a worker whose double-forked holder keeps its stdout. The stopping branch drains the same way:
// the stop's record is written after the holder was reaped, with every line the worker wrote before it.
func TestAStopRecordsTheExitAfterTheTreeIsReaped(t *testing.T) {
	t.Parallel()
	requireSubreaper(t)
	other, otherDone := bystander(t)
	dir, _, holder := startShimUntil(t, "holder-lasting", "holder.pid")
	require.Eventually(t, func() bool {
		journal, err := os.ReadFile(filepath.Join(dir, JournalFile)) //nolint:gosec // the test's own directory
		return err == nil && string(journal) == journalLines("holder-lasting")
	}, 3*time.Second, 10*time.Millisecond)

	require.NoError(t, Stop(t.Context(), dir, "test stop"))

	exit, journal := awaitRecord(t, dir, 0)
	assert.Equal(t, killSignal(), exit.Signal)
	assert.True(t, exit.Reaped, "the record was written before the drain reached ECHILD")
	assert.True(t, gone(holder), "holder %d outlived the record", holder)
	assert.Equal(t, journalLines("holder-lasting"), journal)
	select {
	case <-otherDone:
		t.Errorf("process %d, which the shim did not start, was stopped", other)
	default:
		assert.True(t, Alive(other))
	}
}
