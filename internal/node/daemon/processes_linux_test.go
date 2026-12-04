//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// forkingProcess stands for a process the node's own process is starting: forked and not yet exec'd, it holds a
// copy of every descriptor the node has open. Like os/exec, it forks holding syscall.ForkLock for writing and lets
// the lock go only once the child is gone, as a vforked child lets it go by exec (syscall/exec_unix.go, forkExec).
// The child leaves when stop is called, or a second after scanning is: a scan that waits for the lock then goes on.
// The second counts from scanning, so a test delayed before its scan still scans while the child is there (issue
// #1555).
func forkingProcess(t *testing.T) (scanning, stop func()) {
	t.Helper()
	started, done := make(chan struct{}), make(chan struct{})
	var startOnce, stopOnce sync.Once
	scanning = func() { startOnce.Do(func() { close(started) }) }
	stop = func() { stopOnce.Do(func() { close(done) }) }
	t.Cleanup(stop)
	forked := make(chan int)
	go func() {
		syscall.ForkLock.Lock()
		defer syscall.ForkLock.Unlock()
		pid, _, errno := syscall.RawSyscall(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0)
		if errno == 0 && pid == 0 {
			// The child: no Go runtime, only raw system calls, until it is killed.
			// ppoll(NULL, 0, NULL, NULL, 0) blocks portably on amd64 and arm64
			// (SYS_PAUSE does not exist on arm64, issue #1744).
			for {
				_, _, _ = syscall.RawSyscall6(syscall.SYS_PPOLL, 0, 0, 0, 0, 0, 0)
			}
		}
		forked <- int(pid)
		if errno != 0 {
			return
		}
		select {
		case <-started:
			select {
			case <-done:
			case <-time.After(time.Second):
			}
		case <-done:
		}
		_ = syscall.Kill(int(pid), syscall.SIGKILL)
		_, _ = syscall.Wait4(int(pid), nil, 0, nil)
	}()
	require.Positive(t, <-forked, "fork")
	return scanning, stop
}

// Scenario: issue #1528. A folder only the node itself holds open is not in use, even while the node is starting a
// process: the child holds a copy of the node's descriptors between its fork and its exec, and a scan in that
// moment kept a free Conversation's codex/.tmp as in use.
func TestAFolderTheNodeHoldsIsNotInUseWhileItStartsAProcess(t *testing.T) {
	conversation := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(conversation, "codex", ".tmp"), 0o700))
	// As RemoveManagedTree holds the folder's parent open while it checks.
	held, err := os.Open(filepath.Join(conversation, "codex")) //nolint:gosec // the test's own directory
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })

	scanning, stop := forkingProcess(t)
	scanning()
	inUse, known := ProcessesUsing(conversation)
	stop()

	assert.True(t, known)
	assert.False(t, inUse, "only the node's own descriptors, copied into a child it is starting, name the folder")
}
