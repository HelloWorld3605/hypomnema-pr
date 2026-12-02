package shim

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(tests *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "shim" && os.Args[2] == "--dir" {
		if err := Main(context.Background(), os.Args[3]); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == "shim-test-worker" {
		os.Exit(testWorker(os.Args[2]))
	}
	os.Exit(tests.Run())
}

func testWorker(mode string) int {
	switch mode {
	case "lasting":
		time.Sleep(60 * time.Second)
		return 0
	case "detached":
		time.Sleep(3 * time.Second)
		_ = os.WriteFile("survived", nil, 0o600)
		return 0
	case "orphan":
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat("exit-orphan"); err == nil {
				return 0
			}
			time.Sleep(20 * time.Millisecond)
		}
		return 1
	case "holder", "holder-stdin", "holder-lasting":
		return holderWorker(mode)
	case "holder-launcher":
		return launchHolder("lasting")
	case "ticker-launcher":
		return launchHolder("ticker")
	case "slow-lines", "slow-lines-holder", "ticking-lines":
		return slowLinesWorker(mode)
	case "ticker":
		// A holder of the worker's stdout that keeps writing, until it can no longer.
		for {
			if _, err := fmt.Fprintln(os.Stdout, "tick"); err != nil {
				return 0
			}
			time.Sleep(200 * time.Millisecond)
		}
	case "flood":
		line := strings.Repeat("x", 1023) + "\n"
		for range 1024 {
			if _, err := fmt.Fprint(os.Stdout, line); err != nil {
				return 1
			}
		}
		return 0
	case "parent", "orphan-parent", "launcher", "lasting-parent":
		exe, err := os.Executable()
		if err != nil {
			return 1
		}
		childMode := "detached"
		if mode == "lasting-parent" {
			childMode = "lasting"
		} else if mode == "orphan-parent" {
			childMode = "launcher"
		} else if mode == "launcher" {
			childMode = "orphan"
		}
		//nolint:noctx,gosec // this test launches itself to exercise the shim
		child := exec.Command(exe, "shim-test-worker", childMode)
		detach(child)
		if err := child.Start(); err != nil {
			return 1
		}
		if mode != "orphan-parent" {
			if err := os.WriteFile("child.pid", []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
				return 1
			}
		}
		if mode == "orphan-parent" {
			_ = child.Wait()
		}
		if mode == "launcher" {
			return 0
		}
		time.Sleep(15 * time.Second)
		return 0
	default:
		if worker, ok := platformWorkers[mode]; ok {
			return worker()
		}
		return 1
	}
}

// platformWorkers are the test workers of one operating system, by mode.
var platformWorkers = map[string]func() int{}

// holderLines is how many journal lines a holder worker writes before it ends.
const holderLines = 200

// holderWorker leaves a process holding its stdout: it double-forks a holder in a session of its own (the launcher
// calls setsid, starts the holder, which calls setsid again, and exits), writes its lines, and then ends by itself,
// after its stdin closes, or never (holder-lasting), with a last line that has no newline.
func holderWorker(mode string) int {
	exe, err := os.Executable()
	if err != nil {
		return 1
	}
	//nolint:noctx,gosec // this test launches itself to exercise the shim
	launcher := exec.Command(exe, "shim-test-worker", "holder-launcher")
	launcher.Stdout = os.Stdout
	detach(launcher)
	if err := launcher.Run(); err != nil {
		return 1
	}
	for line := range holderLines {
		_, _ = fmt.Fprintf(os.Stdout, `{"line":%d,"pad":"%s"}`+"\n", line, strings.Repeat("x", 80))
	}
	switch mode {
	case "holder-stdin":
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = fmt.Fprintln(os.Stdout, `{"stdin":"closed"}`)
	case "holder-lasting":
		time.Sleep(60 * time.Second)
	}
	_, _ = fmt.Fprint(os.Stdout, `{"last":true}`)
	return 0
}

// slowLinesWorker writes a line, and another once the first was read, then exits; slow-lines-holder first leaves a
// holder of its stdout, as holderWorker does, and ticking-lines one that writes a line every 200 ms.
func slowLinesWorker(mode string) int {
	if mode != "slow-lines" {
		exe, err := os.Executable()
		if err != nil {
			return 1
		}
		launcherMode := "holder-launcher"
		if mode == "ticking-lines" {
			launcherMode = "ticker-launcher"
		}
		//nolint:noctx,gosec // this test launches itself to exercise the shim
		launcher := exec.Command(exe, "shim-test-worker", launcherMode)
		launcher.Stdout = os.Stdout
		detach(launcher)
		if err := launcher.Run(); err != nil {
			return 1
		}
	}
	_, _ = fmt.Fprintln(os.Stdout, "first line")
	time.Sleep(300 * time.Millisecond)
	_, _ = fmt.Fprintln(os.Stdout, "second line")
	return 0
}

// launchHolder is the middle of the double fork: it starts the holder in mode with this stdout, says its pid, and
// exits.
func launchHolder(mode string) int {
	exe, err := os.Executable()
	if err != nil {
		return 1
	}
	//nolint:noctx,gosec // this test launches itself to exercise the shim
	holder := exec.Command(exe, "shim-test-worker", mode)
	holder.Stdout = os.Stdout
	detach(holder)
	if err := holder.Start(); err != nil {
		return 1
	}
	if err := os.WriteFile("holder.pid", []byte(strconv.Itoa(holder.Process.Pid)), 0o600); err != nil {
		return 1
	}
	return 0
}

func shimTestDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hy-") //nolint:usetesting // The test name in t.TempDir can exceed the socket limit.
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })
	realDir, err := filepath.EvalSymlinks(dir) // a shim runs only in a real directory
	require.NoError(t, err)

	return realDir
}

func startTestShim(t *testing.T, mode string) (string, int, int) {
	t.Helper()
	return startShimUntil(t, mode, "child.pid")
}

// startShimUntil starts a shim over the test worker in mode and waits for the pid the worker's tree writes in file.
func startShimUntil(t *testing.T, mode, file string) (string, int, int) {
	t.Helper()
	dir := shimTestDir(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	// The race detector sleeps a second as each of the worker's processes exits; a worker here does not.
	env := append(os.Environ(), "GORACE="+strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	require.NoError(t, WriteSpec(dir, Spec{Argv: []string{exe, "shim-test-worker", mode}, Dir: dir, Env: env}))
	pid, err := Start(exe, dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = Stop(t.Context(), dir, "test cleanup") })
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	var child int
	require.Eventually(t, func() bool {
		raw, err := root.ReadFile(file)
		if err != nil {
			return false
		}
		child, err = strconv.Atoi(string(raw))
		return err == nil
	}, 4*time.Second, 20*time.Millisecond)
	return dir, pid, child
}

func TestStopKillsDetachedDescendant(t *testing.T) {
	t.Parallel()
	dir, _, child := startTestShim(t, "parent")
	require.NoError(t, Stop(t.Context(), dir, "test timeout"))
	exit, found, err := ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, killSignal(), exit.Signal)
	if runtime.GOOS == "windows" {
		assert.Equal(t, 1, exit.Code)
	}
	assert.Eventually(t, func() bool { return !Alive(child) }, 3*time.Second, 20*time.Millisecond,
		"detached child %d survived", child)
	assert.NoFileExists(t, filepath.Join(dir, "survived"))
}

// Scenario: a run directory where no shim ever recorded its PID. The shim records it before it may claim its launch,
// so none ran: the stop is confirmed as never started (proof (c) of the joint design for issues #1546 and #1548), and
// nothing was signaled.
func TestAnAbsentShimIsNotReportedAsSignaled(t *testing.T) {
	t.Parallel()
	dir := shimTestDir(t)
	require.NoError(t, Stop(t.Context(), dir, "shim missing"))
	exit, found, err := ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.Empty(t, exit.Signal)
	assert.False(t, exit.Unconfirmed)
	assert.Equal(t, -1, exit.Code)
}

func TestStopDoesNotTrustAReusedPID(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix PID reuse regression")
	}
	other := exec.CommandContext(t.Context(), "sleep", "60")
	detach(other)
	require.NoError(t, other.Start())
	done := make(chan struct{})
	go func() { _ = other.Wait(); close(done) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-done })
	dir := shimTestDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, PIDFile), []byte(strconv.Itoa(other.Process.Pid)), 0o600))
	require.NoError(t, Stop(t.Context(), dir, "stale dispatch"))
	select {
	case <-done:
		t.Error("an unrelated process was stopped using the stale PID file")
	case <-time.After(150 * time.Millisecond):
	}

	// The identity the earlier shim recorded names an older process with the same PID.
	boot, err := bootID()
	require.NoError(t, err)
	stale, err := json.Marshal(processIdentity{PID: other.Process.Pid, Started: 1, Dir: dir, BootID: boot})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, identityFile), stale, 0o600))
	require.NoError(t, os.Remove(filepath.Join(dir, ExitFile)))
	require.NoError(t, Stop(t.Context(), dir, "stale dispatch"))
	select {
	case <-done:
		t.Error("an unrelated process was stopped using a stale shim identity")
	case <-time.After(150 * time.Millisecond):
	}
	exit, found, err := ReadExit(dir)
	require.NoError(t, err)
	require.True(t, found)
	assert.True(t, exit.Unconfirmed)
	assert.Empty(t, exit.Signal)
}

// Scenario: the copy hands the journal a line split over several reads, and the worker's last line has no newline.
// The journal holds whole lines only, and the last one is ended when the output closes.
func TestTheJournalHoldsWholeLines(t *testing.T) {
	t.Parallel()
	file, err := os.Create(filepath.Join(t.TempDir(), JournalFile))
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	out := &journalWriter{file: file}

	for _, chunk := range []string{`{"a":`, `1}` + "\n" + `{"b"`, `:2}` + "\n" + `{"c":3}`} {
		_, err := out.Write([]byte(chunk))
		require.NoError(t, err)
		raw, err := os.ReadFile(file.Name())
		require.NoError(t, err)
		assert.True(t, len(raw) == 0 || raw[len(raw)-1] == '\n', "a part of a line reached the journal: %q", raw)
	}
	require.NoError(t, out.close())

	raw, err := os.ReadFile(file.Name())
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`+"\n"+`{"b":2}`+"\n"+`{"c":3}`+"\n", string(raw))
}
