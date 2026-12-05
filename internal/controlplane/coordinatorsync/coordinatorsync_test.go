package coordinatorsync_test

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
)

func testOptions(t *testing.T) coordinatorsync.Options {
	t.Helper()

	root := t.TempDir()

	return coordinatorsync.Options{
		BinDir:           filepath.Join(root, "bin"),
		LibDir:           filepath.Join(root, "lib"),
		CoordinatorUser:  "coordinator",
		CoordinatorHome:  filepath.Join(root, "coordinator"),
		NodeBin:          filepath.Join(root, "node", "bin"),
		ControlPlaneUser: "dat",
		ControlPlaneHome: "/home/dat/hypomnema-cp",
		SkipChown:        true,
	}
}

// fakePiRunner simulates npm install/ci and pi --version in tests without invoking real npm or network.
func fakePiRunner(
	t *testing.T, reportedVersion string, failCmd string,
) (coordinatorsync.Runner, *[]string) {
	t.Helper()

	var calls []string

	runner := func(_ context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
		line := strings.TrimSpace(name + " " + strings.Join(args, " "))
		calls = append(calls, line)

		hasHome := false
		for _, kv := range env {
			if strings.HasPrefix(kv, "HOME=") && strings.HasSuffix(kv, "coordinator") {
				hasHome = true

				break
			}
		}

		assert.True(t, hasHome, "npm/pi must receive coordinator HOME, got %v", env)

		if failCmd != "" && strings.Contains(line, failCmd) {
			return []byte("simulated failure"), errors.New("exit status 1")
		}

		if name == "npm" && len(args) > 0 && args[0] == "ci" {
			piBin := filepath.Join(dir, "node_modules", ".bin", "pi")
			require.NoError(t, os.MkdirAll(filepath.Dir(piBin), 0o700))
			require.NoError(t, os.WriteFile(piBin, []byte("#!/bin/sh\necho "+reportedVersion+"\n"), 0o600))

			return []byte("added 1 package"), nil
		}

		if name == "npm" && len(args) > 0 && args[0] == "install" {
			lockPath := filepath.Join(dir, "package-lock.json")
			require.NoError(t, os.WriteFile(lockPath, []byte(`{"lockfileVersion":3}`), 0o600))

			return []byte("lockfile generated"), nil
		}

		if strings.HasSuffix(filepath.Base(name), "pi") && len(args) == 1 && args[0] == "--version" {
			return []byte(reportedVersion + "\n"), nil
		}

		return nil, nil
	}

	return runner, &calls
}

func requireSymlinkSupport(t *testing.T) {
	t.Helper()

	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.WriteFile(target, []byte("ok"), 0o600))

	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks are not permitted in this environment: %v", err)
	}
}

// Scenario: a changed launcher or extension is rewritten atomically on sync; an unchanged file is untouched
// (mtime preserved).
// Scenario (issue #2176): each extension hypomnema-pi gives pi from /usr/local/lib/hypomnema is one the update
// installs there from the binary, so a chat's pi never stops on an extension that is missing; the compaction
// extension, which writes Hypomnema's summary, is one of them.
func TestEveryExtensionTheLauncherGivesPiIsInstalled(t *testing.T) {
	t.Parallel()

	o := testOptions(t)

	installed := map[string]bool{}
	for _, mf := range coordinatorsync.Manifest(o) {
		installed[mf.Dest] = true
	}

	raw, err := coordinator.Files.ReadFile("hypomnema-pi")
	require.NoError(t, err)

	var named []string

	for line := range strings.SplitSeq(string(raw), "\n") {
		_, path, ok := strings.Cut(line, "=/usr/local/lib/hypomnema/")
		if !ok || strings.ContainsAny(path, " $\"") {
			continue
		}

		named = append(named, path)
		assert.True(t, installed[filepath.Join(o.LibDir, path)], "the update installs %s", path)
	}

	assert.Contains(t, named, "pi-compaction.mts")
}

func TestSyncFilesRewritesChangedAndSkipsUnchanged(t *testing.T) {
	t.Parallel()

	o := testOptions(t)

	res, err := coordinatorsync.SyncFiles(t.Context(), o)
	require.NoError(t, err)
	assert.Len(t, res.Updated, 10)
	assert.Empty(t, res.Unchanged)
	assert.Empty(t, res.OutOfDate)

	// Backdate mtime of hypomnema-pi and pi-background.mts so we can prove unchanged files are not touched.
	launcher := filepath.Join(o.BinDir, "hypomnema-pi")
	ext := filepath.Join(o.LibDir, "pi-background.mts")
	oldTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.Chtimes(launcher, oldTime, oldTime))
	require.NoError(t, os.Chtimes(ext, oldTime, oldTime))

	// Corrupt one file (hypomnema-routine) so only it should be rewritten.
	routine := filepath.Join(o.BinDir, "hypomnema-routine")
	require.NoError(t, os.WriteFile(routine, []byte("#!/bin/sh\n# stale\n"), 0o600))

	res2, err := coordinatorsync.SyncFiles(t.Context(), o)
	require.NoError(t, err)
	assert.Equal(t, []string{routine}, res2.Updated)
	assert.Len(t, res2.Unchanged, 9)
	assert.Empty(t, res2.OutOfDate)

	launcherInfo, err := os.Stat(launcher)
	require.NoError(t, err)
	assert.True(t, launcherInfo.ModTime().Equal(oldTime), "unchanged launcher mtime must stay intact")

	extInfo, err := os.Stat(ext)
	require.NoError(t, err)
	assert.True(t, extInfo.ModTime().Equal(oldTime), "unchanged extension mtime must stay intact")

	wantRoutine, err := coordinator.Files.ReadFile("hypomnema-routine")
	require.NoError(t, err)
	gotRoutine, err := os.ReadFile(routine) //nolint:gosec // test file inside t.TempDir
	require.NoError(t, err)
	assert.Equal(t, wantRoutine, gotRoutine)
}

// Scenario: when a managed directory is not writable (EACCES), SyncFiles and ReadStatus populate OutOfDateFiles
// and FixCommand instead of failing silently.
func TestSyncFilesPermissionDeniedReportsOutOfDateAndFixCommand(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0555 permission denial applies to non-root Unix processes")
	}

	o := testOptions(t)

	// Populate once, then make BinDir read-only and corrupt one launcher inside it before locking down.
	_, err := coordinatorsync.SyncFiles(t.Context(), o)
	require.NoError(t, err)

	launcher := filepath.Join(o.BinDir, "hypomnema-pi")
	require.NoError(t, os.WriteFile(launcher, []byte("stale"), 0o600))
	require.NoError(t, os.Chmod(o.BinDir, 0o500))       //nolint:gosec // read-only dir to simulate EACCES in test
	t.Cleanup(func() { _ = os.Chmod(o.BinDir, 0o700) }) //nolint:gosec // restore dir mode for t.TempDir cleanup

	res, err := coordinatorsync.SyncFiles(t.Context(), o)
	require.NoError(t, err)
	assert.Contains(t, res.OutOfDate, launcher)

	st := coordinatorsync.ReadStatus(o, agentclis.HostTarget{}, nil)
	assert.Contains(t, st.OutOfDateFiles, launcher)
	assert.Equal(t, "sudo /usr/local/bin/hypomnema update coordinator --user dat --home /home/dat/hypomnema-cp",
		st.FixCommand)
}

// Scenario: installing the pinned pi version copies embedded package.json + package-lock.json, runs npm ci,
// verifies pi --version, switches current atomically, and keeps the previous version while pruning older ones.
func TestSyncPiInstallsPinnedAndRemoteAndKeepsPrevious(t *testing.T) {
	t.Parallel()
	requireSymlinkSupport(t)

	pin := coordinator.PiPinVersion()
	require.NotEmpty(t, pin)

	o := testOptions(t)
	runner, calls := fakePiRunner(t, pin, "")
	o.Run = runner

	res, err := coordinatorsync.SyncPi(t.Context(), o, agentclis.HostTarget{Version: pin})
	require.NoError(t, err)
	assert.Equal(t, pin, res.Installed)
	assert.Equal(t, pin, res.Passed)
	assert.True(t, res.Changed)
	assert.Equal(t, pin, coordinatorsync.InstalledPiVersion(o.CoordinatorHome))
	assert.NotEmpty(t, *calls)

	// Second call with the same version is a no-op (no npm ci re-run).
	before := len(*calls)
	resSame, err := coordinatorsync.SyncPi(t.Context(), o, agentclis.HostTarget{Version: pin})
	require.NoError(t, err)
	assert.False(t, resSame.Changed)
	assert.Equal(t, pin, resSame.Installed)
	assert.Len(t, *calls, before)

	// Upgrade to a newer remote version with verified SHA-512.
	tarball := []byte("fake pi 1.9.0 tarball bytes")
	sum := sha512.Sum512(tarball)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(tarball)
	}))
	t.Cleanup(srv.Close)

	runner2, _ := fakePiRunner(t, "1.9.0", "")
	o.Run = runner2
	o.HTTP = srv.Client()

	resUp, err := coordinatorsync.SyncPi(t.Context(), o, agentclis.HostTarget{
		On:      true,
		Version: "1.9.0",
		URL:     srv.URL + "/pi-1.9.0.tgz",
		SHA512:  hex.EncodeToString(sum[:]),
	})
	require.NoError(t, err)
	assert.Equal(t, "1.9.0", resUp.Installed)
	assert.Equal(t, "1.9.0", resUp.Passed)
	assert.True(t, resUp.Changed)
	assert.Equal(t, pin, resUp.State.Previous)

	// Both current (1.9.0) and previous (pin) exist on disk so running chats continue unaffected.
	assert.DirExists(t, filepath.Join(o.CoordinatorHome, "pi", "versions", "1.9.0"))
	assert.DirExists(t, filepath.Join(o.CoordinatorHome, "pi", "versions", pin))

	// Upgrade again to 1.9.1: previous becomes 1.9.0, and the oldest (pin) is pruned.
	tarball2 := []byte("fake pi 1.9.1 tarball bytes")
	sum2 := sha512.Sum512(tarball2)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(tarball2)
	}))
	t.Cleanup(srv2.Close)

	runner3, _ := fakePiRunner(t, "1.9.1", "")
	o.Run = runner3
	o.HTTP = srv2.Client()

	resUp2, err := coordinatorsync.SyncPi(t.Context(), o, agentclis.HostTarget{
		On:      true,
		Version: "1.9.1",
		URL:     srv2.URL + "/pi-1.9.1.tgz",
		SHA512:  hex.EncodeToString(sum2[:]),
	})
	require.NoError(t, err)
	assert.Equal(t, "1.9.1", resUp2.Installed)
	assert.Equal(t, "1.9.0", resUp2.State.Previous)
	assert.NoDirExists(t, filepath.Join(o.CoordinatorHome, "pi", "versions", pin))

	// Fixing version back to 1.9.0 (already on disk) switches current without re-downloading.
	runner4, _ := fakePiRunner(t, "1.9.0", "")
	o.Run = runner4

	resFix, err := coordinatorsync.SyncPi(t.Context(), o, agentclis.HostTarget{
		On:      true,
		Version: "1.9.0",
	})
	require.NoError(t, err)
	assert.Equal(t, "1.9.0", resFix.Installed)
	assert.True(t, resFix.Changed)
	assert.Equal(t, "1.9.0", coordinatorsync.InstalledPiVersion(o.CoordinatorHome))
}

// Scenario: a failed pi install (bad SHA-512, failing npm ci, wrong --version) removes staging, keeps current on
// the old version, records error/tries/backoff in .state.json, and stops after 3 tries until Retry bumps.
func TestSyncPiFailureKeepsOldVersionAndRespectsBackoff(t *testing.T) {
	t.Parallel()
	requireSymlinkSupport(t)

	pin := coordinator.PiPinVersion()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

	o := testOptions(t)
	o.Now = func() time.Time { return now }
	runner, _ := fakePiRunner(t, pin, "")
	o.Run = runner

	_, err := coordinatorsync.SyncPi(t.Context(), o, agentclis.HostTarget{Version: pin})
	require.NoError(t, err)

	// 1. Bad SHA-512 checksum.
	tarball := []byte("corrupted bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(tarball)
	}))
	t.Cleanup(srv.Close)
	o.HTTP = srv.Client()

	badTarget := agentclis.HostTarget{
		On:      true,
		Version: "2.0.0",
		URL:     srv.URL + "/pi-2.0.0.tgz",
		SHA512:  strings.Repeat("0", 128),
	}

	res1, err := coordinatorsync.SyncPi(t.Context(), o, badTarget)
	require.ErrorContains(t, err, "SHA-512 mismatch")
	assert.Equal(t, pin, res1.Installed)
	assert.Equal(t, 1, res1.State.Tries)
	assert.Equal(t, now.Add(time.Hour), res1.State.RetryAt)
	assert.Equal(t, pin, coordinatorsync.InstalledPiVersion(o.CoordinatorHome))

	// Staging directory must have been cleaned up.
	entries, err := os.ReadDir(filepath.Join(o.CoordinatorHome, "pi"))
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), ".install-"), "staging dir must be removed on failure")
	}

	// Within backoff window, SyncPi does not retry.
	now = now.Add(30 * time.Minute)
	resSkip, err := coordinatorsync.SyncPi(t.Context(), o, badTarget)
	require.NoError(t, err)
	assert.Equal(t, 1, resSkip.State.Tries)

	// 2. After 1h backoff, try 2 fails on npm ci.
	now = now.Add(31 * time.Minute)
	sum := sha512.Sum512(tarball)
	goodHashTarget := agentclis.HostTarget{
		On:      true,
		Version: "2.0.0",
		URL:     srv.URL + "/pi-2.0.0.tgz",
		SHA512:  hex.EncodeToString(sum[:]),
	}

	failRunner, _ := fakePiRunner(t, "2.0.0", "npm ci")
	o.Run = failRunner

	res2, err := coordinatorsync.SyncPi(t.Context(), o, goodHashTarget)
	require.ErrorContains(t, err, "npm ci")
	assert.Equal(t, 2, res2.State.Tries)
	assert.Equal(t, now.Add(2*time.Hour), res2.State.RetryAt)

	// 3. After 2h backoff, try 3 fails on wrong --version output.
	now = now.Add(2*time.Hour + time.Minute)
	wrongVerRunner, _ := fakePiRunner(t, "1.5.0", "")
	o.Run = wrongVerRunner

	res3, err := coordinatorsync.SyncPi(t.Context(), o, goodHashTarget)
	require.ErrorContains(t, err, "pi --version reported")
	assert.Equal(t, 3, res3.State.Tries)
	assert.True(t, res3.State.RetryAt.IsZero(), "no automatic retry after MaxTries")
	assert.Equal(t, pin, coordinatorsync.InstalledPiVersion(o.CoordinatorHome))

	// Further calls do nothing even after time passes, until Retry bumps.
	now = now.Add(24 * time.Hour)
	okRunner, _ := fakePiRunner(t, "2.0.0", "")
	o.Run = okRunner

	resHeld, err := coordinatorsync.SyncPi(t.Context(), o, goodHashTarget)
	require.NoError(t, err)
	assert.Equal(t, pin, resHeld.Installed)
	assert.Equal(t, 3, resHeld.State.Tries)

	// Owner presses Try again (Retry increments): install now runs and succeeds.
	goodHashTarget.Retry = 1
	resRetry, err := coordinatorsync.SyncPi(t.Context(), o, goodHashTarget)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", resRetry.Installed)
	assert.Equal(t, 0, resRetry.State.Tries)
	assert.Empty(t, resRetry.State.Error)
}
