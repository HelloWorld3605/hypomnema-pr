package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// waitDone waits up to d for ch to close or receive, failing the test with its name on timeout.
func waitDone(t testing.TB, ch <-chan struct{}, d time.Duration, desc string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("%s: timed out after %s waiting for %s", t.Name(), d, desc)
	}
}

// waitErr waits up to d for an error result on ch, failing the test with its name on timeout.
func waitErr(t testing.TB, ch <-chan error, d time.Duration, desc string) error {
	t.Helper()

	select {
	case err := <-ch:
		return err
	case <-time.After(d):
		t.Fatalf("%s: timed out after %s waiting for %s", t.Name(), d, desc)
		return nil
	}
}

// waitGroup waits up to d for wg to reach zero, failing the test with its name on timeout.
func waitGroup(t testing.TB, wg *sync.WaitGroup, d time.Duration, desc string) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s: timed out after %s waiting for %s", t.Name(), d, desc)
	}
}

// waitCmd waits up to d for a started command to exit; on timeout it kills the child and fails the test with its name.
func waitCmd(t testing.TB, cmd *exec.Cmd, d time.Duration, desc string) error {
	t.Helper()

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return err
	case <-time.After(d):
		pid := 0
		if cmd.Process != nil {
			pid = cmd.Process.Pid
			_ = cmd.Process.Kill()
		}
		select {
		case err := <-done:
			t.Fatalf("%s: timed out after %s waiting for %s (pid %d; after kill: %v)", t.Name(), d, desc, pid, err)
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: timed out after %s waiting for %s (pid %d; did not exit after kill)", t.Name(), d, desc, pid)
		}
		return nil
	}
}

// killAndReapCmd kills a started command and waits up to d for it to be reaped, recording an error if it does not exit.
func killAndReapCmd(t testing.TB, cmd *exec.Cmd, d time.Duration, desc string) {
	t.Helper()

	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Kill()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Errorf("%s: timed out after %s waiting for %s (pid %d) to exit after kill", t.Name(), d, desc, pid)
	}
}

// runCmd runs name with args under a fixed deadline d and fails the test with its name if it hangs.
func runCmd(t testing.TB, d time.Duration, desc, name string, args ...string) (*exec.Cmd, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // test helper running the test's own binary
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("%s: timed out after %s waiting for %s", t.Name(), d, desc)
	}

	return cmd, err
}

// readLineBounded reads one newline-terminated line from r within d; on timeout or read error it kills and reaps cmd
// and fails the test.
func readLineBounded(t testing.TB, r *bufio.Reader, cmd *exec.Cmd, d time.Duration, desc string) string {
	t.Helper()

	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := r.ReadString('\n')
		ch <- result{line: line, err: err}
	}()

	reap := func(drainRead bool) (int, error, bool) {
		if cmd.Process == nil {
			return 0, nil, true
		}
		pid := cmd.Process.Pid
		_ = cmd.Process.Kill()
		if drainRead {
			select {
			case <-ch:
			case <-time.After(500 * time.Millisecond):
			}
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			return pid, err, true
		case <-time.After(2 * time.Second):
			return pid, nil, false
		}
	}

	select {
	case res := <-ch:
		if res.err != nil {
			_, _, _ = reap(false)
			require.NoError(t, res.err, "%s: reading %s", t.Name(), desc)
		}
		return res.line
	case <-time.After(d):
		pid, err, exited := reap(true)
		if exited {
			t.Fatalf("%s: timed out after %s waiting for %s (pid %d; after kill: %v)", t.Name(), d, desc, pid, err)
		}
		t.Fatalf("%s: timed out after %s waiting for %s (pid %d; did not exit after kill)", t.Name(), d, desc, pid)
		return ""
	}
}

// writeDelayedShim installs a wrapper around g.sup.Exe that records its pid and waits for "$3/proceed" before
// exec'ing the real shim. The loop exits if the run directory disappears or after 30s, and t.Cleanup releases and
// reaps the wrapper before socketTestHome removes the directory (preventing orphaned spinning wrappers).
func writeDelayedShim(t *testing.T, g *rig, dir string) string {
	t.Helper()

	realExe := g.sup.Exe
	wrapper := filepath.Join(g.sup.Home, "delayed-shim")
	proceed := filepath.Join(dir, "proceed")
	script := `#!/bin/sh
printf '%s' "$$" > "$3/wrapper.pid"
: > "$3/spawned"
i=0
while [ "$i" -lt 3000 ] && [ -d "$3" ] && [ ! -f "$3/proceed" ]; do
	/bin/sleep 0.01
	i=$((i + 1))
done
if [ -f "$3/proceed" ]; then
	exec "` + realExe + `" "$@"
fi
`
	require.NoError(t, platform.WriteExecutable(wrapper, script))
	g.sup.Exe = wrapper

	t.Cleanup(func() {
		_ = os.WriteFile(proceed, nil, 0o600)
		raw, err := os.ReadFile(filepath.Join(dir, "wrapper.pid")) //nolint:gosec // test run dir
		if err == nil {
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && pid > 1 {
				deadline := time.Now().Add(2 * time.Second)
				for shim.Alive(pid) && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if shim.Alive(pid) {
					_ = shim.Kill(pid)
					assert.Eventually(t, func() bool { return !shim.Alive(pid) }, 3*time.Second, 20*time.Millisecond,
						"%s: delayed-shim wrapper pid %d did not exit after kill", t.Name(), pid)
				}
			}
		}
		_ = shim.KillRecorded(dir)
	})

	return proceed
}

// captureFatalTB intercepts Fatalf from a bounded-wait helper running in a goroutine so unit tests can assert its
// message and post-timeout cleanup.
type captureFatalTB struct {
	testing.TB
	name  string
	fatal string
}

func (c *captureFatalTB) Helper()      {}
func (c *captureFatalTB) Name() string { return c.name }
func (c *captureFatalTB) Fatalf(format string, args ...any) {
	c.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
