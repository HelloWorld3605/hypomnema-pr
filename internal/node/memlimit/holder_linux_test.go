package memlimit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// holderFixtureEnv names the run directory TestHolderFixture starts a holder in.
const holderFixtureEnv = "HYPOMNEMA_MEMLIMIT_HOLDER_FIXTURE_DIR"

// Scenario: a holder is started for an adopted worker. It runs on as a sleep after StartHolder returns, the record
// names it, and StopHolder stops it and forgets it.
func TestStartHolderKeepsARecordedHolderUntilStopped(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	h, err := StartHolder(dir)
	require.NoError(t, err)
	t.Cleanup(func() { StopHolder(dir) })

	assert.Eventually(t, func() bool {
		comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(h.PID), "comm"))
		return err == nil && strings.TrimSpace(string(comm)) == "sleep"
	}, 5*time.Second, 20*time.Millisecond, "the holder becomes a sleep")

	got, ok := readHolder(dir)
	require.True(t, ok, "the record names a live holder")
	assert.Equal(t, h, got)

	again, err := StartHolder(dir)
	require.NoError(t, err)
	assert.Equal(t, h, again, "a live recorded holder is reused")

	StopHolder(dir)
	assert.Eventually(t, func() bool { return !running(h) }, 5*time.Second, 20*time.Millisecond, "the holder stops")
	assert.NoFileExists(t, filepath.Join(dir, holderFile))
}

// Scenario: issue #1465. The daemon dies after it started a holder and before it recorded it. No later daemon can
// find that holder to stop it, so it must not outlive the daemon. The daemon runs in a child test binary, as
// os/exec's TestHelperProcess runs its helper. Its record is a FIFO: the child's first read of it finds no record,
// and its write then blocks, as no one reads it, so the child stays in that window until it is killed.
func TestAHolderDoesNotOutliveADaemonThatDiedBeforeRecordingIt(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fifo := filepath.Join(dir, holderFile)
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	go func() {
		// Opening a FIFO to write waits for its reader: the child, looking for a holder an earlier daemon recorded.
		if f, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil { //nolint:gosec // the test's own FIFO
			_, _ = f.WriteString("not a record")
			_ = f.Close()
		}
	}()
	t.Cleanup(func() {
		// A reader that comes and goes ends the open above if the child never read.
		if f, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil { //nolint:gosec // the same
			_ = f.Close()
		}
	})

	args := []string{"-test.run=^TestHolderFixture$", "-test.count=1"}
	child := exec.Command(os.Args[0], args...) //nolint:gosec,noctx // the test binary, killed below
	child.Env = append(os.Environ(), holderFixtureEnv+"="+dir)
	var out strings.Builder
	child.Stdout, child.Stderr = &out, &out
	require.NoError(t, child.Start())
	exited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(exited)
	}()
	t.Cleanup(func() { _ = child.Process.Kill(); <-exited })

	var holder Holder
	require.Eventually(t, func() bool {
		holder = childOf(child.Process.Pid)
		return holder.PID > 0
	}, 20*time.Second, 20*time.Millisecond, "the child starts a holder: %s", out.String())
	t.Cleanup(func() {
		if running(holder) {
			_ = syscall.Kill(holder.PID, syscall.SIGKILL)
		}
	})

	require.NoError(t, child.Process.Kill())
	<-exited

	assert.Eventually(t, func() bool { return !running(holder) }, 5*time.Second, 20*time.Millisecond,
		"the unrecorded holder outlived the daemon that started it")
}

// TestHolderFixture is the daemon of TestAHolderDoesNotOutliveADaemonThatDiedBeforeRecordingIt: it starts a holder
// and blocks while it records it, until the parent kills it.
func TestHolderFixture(t *testing.T) {
	dir := os.Getenv(holderFixtureEnv)
	if dir == "" {
		t.Skip("the child of TestAHolderDoesNotOutliveADaemonThatDiedBeforeRecordingIt")
	}

	_, _ = StartHolder(dir)
	t.Fatal("the record's FIFO is read by no one, so StartHolder never returns")
}

// childOf is the first process found whose parent is pid, with its start time; zero when there is none.
func childOf(pid int) Holder {
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		child, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		fields := statFields(child)
		if len(fields) < 20 || fields[1] != strconv.Itoa(pid) {
			continue
		}

		start, err := strconv.ParseUint(fields[19], 10, 64)
		if err == nil {
			return Holder{PID: child, Start: start}
		}
	}

	return Holder{}
}

// running reports whether the holder's process still runs: the same pid and start time, and not a zombie.
func running(h Holder) bool {
	fields := statFields(h.PID)

	return len(fields) >= 20 && fields[0] != "Z" && fields[19] == strconv.FormatUint(h.Start, 10)
}

// statFields is /proc/<pid>/stat from its third field, the state, on (proc(5)); nil when it cannot be read.
func statFields(pid int) []string {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil
	}

	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return nil
	}

	return strings.Fields(string(raw)[end+1:])
}
