package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/shim"
)

// What TestAShimDoesNotOutliveItsTest tells the child test binary it runs: how its test ends, and the file it
// writes its worker's home into once the worker has started.
const (
	fixtureEndEnv  = "HYPOMNEMA_RUNNER_FIXTURE_END"
	fixtureHomeEnv = "HYPOMNEMA_RUNNER_FIXTURE_HOME"
)

// Scenario: issue #1525. A test that starts a worker and ends without stopping it, because it failed or because
// its binary was killed (a timeout, a canceled Dispatch), leaves no shim running: the shim lives in a session of
// its own, so without the tests ending it, it ran on for days. The test runs in a child test binary, as os/exec's
// TestHelperProcess runs its helper.
func TestAShimDoesNotOutliveItsTest(t *testing.T) {
	t.Parallel()

	for _, end := range []string{"failed", "killed"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()

			report := filepath.Join(t.TempDir(), "home")
			args := []string{"-test.run=^TestShimFixture$", "-test.count=1", "-test.v"}
			child := exec.Command(os.Args[0], args...) //nolint:gosec,noctx // the test binary, killed below
			child.Env = append(os.Environ(), fixtureEndEnv+"="+end, fixtureHomeEnv+"="+report)
			var out strings.Builder
			child.Stdout, child.Stderr = &out, &out
			require.NoError(t, child.Start())
			exited := make(chan error, 1)
			go func() { exited <- child.Wait() }()

			var home string
			require.Eventually(t, func() bool {
				raw, err := os.ReadFile(report) //nolint:gosec // the child's own report
				home = string(raw)
				if err != nil || home == "" {
					return false
				}
				pids, err := shimsUnder(home)
				return err == nil && len(pids) == 1
			}, 20*time.Second, 20*time.Millisecond, "the child's worker starts")
			t.Cleanup(func() {
				pids, _ := shimsUnder(home)
				for _, pid := range pids {
					_ = shim.Kill(pid)
				}
				_ = os.RemoveAll(home)
			})

			if end == "killed" {
				require.NoError(t, child.Process.Kill())
			} else {
				require.NoError(t, os.WriteFile(report+".fail", nil, 0o600))
			}
			select {
			case err := <-exited:
				require.Error(t, err, "the child's test fails or is killed: %s", out.String())
				if end == "failed" {
					assert.Contains(t, out.String(), "shims left running under", "the test's cleanup says so")
				}
			case <-time.After(30 * time.Second):
				_ = child.Process.Kill()
				t.Fatalf("%s: the child test did not end within 30s: %s", t.Name(), out.String())
			}

			assert.Eventually(t, func() bool {
				pids, err := shimsUnder(home)
				return err == nil && len(pids) == 0
			}, 5*time.Second, 20*time.Millisecond, "the shim outlived its test: %s", out.String())
		})
	}
}

// TestShimFixture is the child of TestAShimDoesNotOutliveItsTest: it starts a worker that never ends, says where,
// and then fails, or is killed, without stopping it.
func TestShimFixture(t *testing.T) {
	end, report := os.Getenv(fixtureEndEnv), filepath.Clean(os.Getenv(fixtureHomeEnv))
	if end == "" || report == "." {
		t.Skip("the child of TestAShimDoesNotOutliveItsTest")
	}

	g := newRig(t, "hang")
	g.start(newReporter())
	require.NoError(t, os.WriteFile(report+".tmp", []byte(g.sup.Home), 0o600)) //nolint:gosec // the parent's file
	require.NoError(t, os.Rename(report+".tmp", report))                       //nolint:gosec // the parent's file

	// The parent fails it once it has seen the shim, or kills it.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(report + ".fail"); err == nil { //nolint:gosec // the parent's file
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	t.Fatal("the test fails before it stops its worker")
}
