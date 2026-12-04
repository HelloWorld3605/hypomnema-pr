package agentcli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The tests of issue #919's design, for the node: each CLI's release comes from a fake release server of the
// test's own, and each CLI is a small shell script that answers --version and, for omp and opencode, ACP's
// initialize. No account and no model is used.

// secret is what a fake CLI prints on its standard error: a failure's reason must never carry it.
const secret = "sk-hypomnema-test-secret" //nolint:gosec // a marker the test looks for, not a credential

// cliMode is how a fake CLI behaves.
type cliMode string

const (
	good         cliMode = "good"
	wrongVersion cliMode = "wrong-version"
	noVersion    cliMode = "no-version"
	refuses      cliMode = "refuses"
)

// script is a fake CLI of a version. `work` runs it as a worker would, until the test stops it.
func script(name, version string, mode cliMode) []byte {
	answer := map[string]string{
		"claude": version + " (Claude Code)", "codex": "codex-cli " + version,
		"omp": "omp/" + version, "opencode": "opencode v" + version, "agy": version,
	}[name]

	versionPart := fmt.Sprintf("echo %q", answer)

	switch mode {
	case good, refuses:
	case wrongVersion:
		versionPart = `echo "9.9.9"`
	case noVersion:
		versionPart = `echo "` + secret + `" >&2; exit 3`
	}

	acpPart := `read line; echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'; sleep 5`
	if mode == refuses {
		acpPart = `read line; echo "` + secret + `" >&2; ` +
			`echo '{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"no"}}'; sleep 5`
	}

	return []byte("#!/bin/sh\ncase \"$1\" in\n" +
		"--version) " + versionPart + " ;;\n" +
		"acp) " + acpPart + " ;;\n" +
		"work) sleep 60 ;;\n" +
		"esac\n")
}

// server is a fake release server: files by path, and how often each was fetched.
type server struct {
	*httptest.Server

	mu      sync.Mutex
	files   map[string][]byte
	fetched map[string]int
	// broken answers a path with an error status.
	broken map[string]int
	// cut sends half of a path's file and then drops the connection.
	cut map[string]bool
}

func newServer(t *testing.T) *server {
	t.Helper()

	s := &server{files: map[string][]byte{}, fetched: map[string]int{}, broken: map[string]int{}, cut: map[string]bool{}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.fetched[r.URL.Path]++
		body, ok := s.files[r.URL.Path]
		status, cut := s.broken[r.URL.Path], s.cut[r.URL.Path]
		s.mu.Unlock()

		switch {
		case status != 0:
			w.WriteHeader(status)
		case !ok:
			http.NotFound(w, r)
		case cut:
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			_, _ = w.Write(body[:len(body)/2])
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			}
		default:
			_, _ = w.Write(body)
		}
	}))
	t.Cleanup(s.Close)

	return s
}

func (s *server) put(path string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.files[path] = body
}

func (s *server) count(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.fetched[path]
}

func (s *server) breakWith(path string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.broken[path] = status
}

func tarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()

	var buf bytes.Buffer

	zipped := gzip.NewWriter(&buf)
	archive := tar.NewWriter(zipped)

	for name, body := range files {
		require.NoError(t, archive.WriteHeader(&tar.Header{
			Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg,
		}))
		_, err := archive.Write(body)
		require.NoError(t, err)
	}

	require.NoError(t, archive.Close())
	require.NoError(t, zipped.Close())

	return buf.Bytes()
}

// codexHelpers are the files Codex's package must have beside its command (Orca's codexPackageExecutables).
var codexHelpers = []string{"bin/codex-code-mode-host", "codex-path/rg", "codex-resources/bwrap"}

// publish puts a release of a CLI on the server and returns what the control plane names for it.
func publish(t *testing.T, s *server, name, version string, mode cliMode) nodeproto.Tool {
	t.Helper()

	cli := script(name, version, mode)
	tool := nodeproto.Tool{Name: name, Version: version}

	var body []byte

	switch name {
	case "claude":
		tool.URL, tool.Binary, body = s.URL+"/claude/"+version+"/linux-x64/claude", "claude", cli
	case "omp":
		tool.URL, tool.Binary, body = s.URL+"/omp/v"+version+"/omp-linux-x64", "omp-linux-x64", cli
	case "opencode":
		tool.URL, tool.Binary = s.URL+"/opencode/cli-linux-x64-"+version+".tgz", "package/bin/opencode"
		body = tarGz(t, map[string][]byte{"package/package.json": []byte("{}"), "package/bin/opencode": cli})
	case "codex":
		files := map[string][]byte{"bin/codex": cli, "codex-package.json": []byte("{}")}
		for _, helper := range codexHelpers {
			files[helper] = []byte("#!/bin/sh\n")
		}

		tool.URL, tool.Binary = s.URL+"/codex/rust-v"+version+"/codex-package-x86_64-unknown-linux-musl.tar.gz", "bin/codex"
		tool.Whole, tool.Requires, body = true, codexHelpers, tarGz(t, files)
	case "agy":
		// agy's archive holds one file, antigravity, its command (issue #1867).
		tool.URL, tool.Binary = s.URL+"/agy/dl/"+version+"/cli_linux_amd64.tar.gz", "antigravity"
		tool.Whole, body = true, tarGz(t, map[string][]byte{"antigravity": cli})
	}

	// npm gives opencode's package a SHA-512 (its dist.integrity), and agy's manifest one; the others publish a
	// SHA-256.
	if name == "opencode" || name == "agy" {
		sum := sha512.Sum512(body)
		tool.SHA512 = hex.EncodeToString(sum[:])
	} else {
		sum := sha256.Sum256(body)
		tool.SHA256 = hex.EncodeToString(sum[:])
	}

	tool.Size = int64(len(body))
	s.put(strings.TrimPrefix(tool.URL, s.URL), body)

	return tool
}

// clock is a test's wall clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// world is one node's home with a manager over it.
type world struct {
	t     *testing.T
	home  string
	srv   *server
	clock *clock
	free  int64
	mu    sync.Mutex
}

func newWorld(t *testing.T) *world {
	t.Helper()

	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	return &world{
		t: t, home: home, srv: newServer(t), free: 100 << 30,
		clock: &clock{now: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)},
	}
}

// manager is the node's manager, as a node that (re)started makes it.
func (w *world) manager() *Manager {
	return &Manager{
		Home: w.home, Client: w.srv.Client(), Now: w.clock.Now, Floor: 1 << 30,
		Free: func(string) (int64, error) {
			w.mu.Lock()
			defer w.mu.Unlock()

			return w.free, nil
		},
		// A folder found in use is logged with who uses it and how, so a failure says why a version was kept;
		// the manager's warnings go to the test's output too (issue #1594).
		InUse: func(dir string) (bool, bool) {
			inUse, known := daemon.ProcessesUsing(dir)
			if inUse {
				w.t.Logf("in use: %s by:\n%s", dir, users(dir))
			}
			return inUse, known
		}, Logger: slog.New(slog.NewTextHandler(w.t.Output(), nil)),
	}
}

// users says which processes name dir and how, by the same reads as daemon.ProcessesUsing, with each one's
// /proc stat (parent, group, state).
func users(dir string) string {
	var out []string
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		proc := filepath.Join("/proc", e.Name())
		var how []string
		for _, f := range []string{"cmdline", "environ"} {
			raw, err := os.ReadFile(filepath.Join(proc, f)) //nolint:gosec // a process's own record
			if err == nil && bytes.Contains(raw, []byte(dir)) {
				how = append(how, f)
			}
		}
		links := []string{"cwd", "exe"}
		fds, _ := os.ReadDir(filepath.Join(proc, "fd"))
		for _, fd := range fds {
			links = append(links, filepath.Join("fd", fd.Name()))
		}
		for _, l := range links {
			if t, err := os.Readlink(filepath.Join(proc, l)); err == nil && (t == dir || strings.HasPrefix(t, dir+"/")) {
				how = append(how, l+"->"+t)
			}
		}
		if len(how) > 0 {
			stat, _ := os.ReadFile(filepath.Join(proc, "stat"))   //nolint:gosec // a process's own record
			cmd, _ := os.ReadFile(filepath.Join(proc, "cmdline")) //nolint:gosec // a process's own record
			out = append(out, fmt.Sprintf("pid %s (self %d) stat %q cmdline %q: %v", e.Name(), os.Getpid(),
				strings.TrimSpace(string(stat)), cmd, how))
		}
	}
	return strings.Join(out, "\n")
}

func (w *world) current(name string) string {
	path, _ := Current(w.home, name)

	return path
}

func folder(home, name, version string) string { return filepath.Join(home, "tools", name, version) }

// startWorker runs a CLI's command as a worker does, in a process group of its own as the shim's session is, until
// the test ends or stops it.
func startWorker(t *testing.T, path string) *exec.Cmd {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), path, "work")
	detach(cmd)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = shim.Kill(cmd.Process.Pid)
		_ = cmd.Wait()
	})

	return cmd
}

// stopWorker ends a worker as the node does: its whole group is killed (shim.Kill) and it has ended once the group
// is gone (shim.GroupGone). Killing only the command's own process left what it had started, such as the fake CLI's
// shell between vfork and exec of its sleep, which still names the folder (issue #1594).
func stopWorker(t *testing.T, worker *exec.Cmd) {
	t.Helper()

	require.NoError(t, shim.Kill(worker.Process.Pid))
	_ = worker.Wait()
	require.Eventually(t, func() bool { return shim.GroupGone(worker.Process.Pid) }, 10*time.Second,
		10*time.Millisecond, "the worker's group ends")
}

func linuxOnly(t *testing.T) {
	t.Helper()

	if runtime.GOOS != "linux" {
		t.Skip("which process uses a folder is read from /proc")
	}
}

var clis = []string{"claude", "codex", "omp", "opencode"}

// Scenario 1: a new release reaches a running node. The node installs it, checks it and makes it the version new
// Dispatches use, without a restart; a worker that runs the old version keeps its files, which the cleanup keeps
// while it runs and removes once nothing uses it and it is neither the current nor the previous version.
func TestANewReleaseReachesARunningNode(t *testing.T) {
	linuxOnly(t)

	for _, name := range clis {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			m := w.manager()

			assert.Empty(t, w.current(name), "before a managed install, the node has no managed copy")

			v1 := publish(t, w.srv, name, "1.0.0", good)
			require.Equal(t, nodeproto.ToolState{Name: name, Version: "1.0.0"}, m.Install(t.Context(), v1))

			oldPath := w.current(name)
			require.NotEmpty(t, oldPath)
			assert.True(t, strings.HasPrefix(oldPath, folder(w.home, name, "1.0.0")+"/"))

			worker := startWorker(t, oldPath)

			v2 := publish(t, w.srv, name, "1.1.0", good)
			require.Equal(t, nodeproto.ToolState{Name: name, Version: "1.1.0"}, m.Install(t.Context(), v2))
			assert.True(t, strings.HasPrefix(w.current(name), folder(w.home, name, "1.1.0")+"/"),
				"new Dispatches use the new version")
			assert.FileExists(t, oldPath, "the running worker keeps its file")

			v3 := publish(t, w.srv, name, "1.2.0", good)
			require.Equal(t, "1.2.0", m.Install(t.Context(), v3).Version)
			assert.FileExists(t, oldPath, "1.0.0 is neither current nor previous, but a worker runs it")
			assert.Nil(t, worker.ProcessState, "the worker still runs")

			stopWorker(t, worker)
			m.Clean(t.Context(), name)

			assert.NoDirExists(t, folder(w.home, name, "1.0.0"), "once nothing uses it, it is removed")
			assert.DirExists(t, folder(w.home, name, "1.1.0"), "the previous version stays")
			assert.DirExists(t, folder(w.home, name, "1.2.0"), "the current version stays")
		})
	}
}

// Scenario 2: a wrong checksum, a wrong or missing --version and a refused initialize each keep the version the
// node has; the reason is said without what the CLI printed, which may hold a secret.
func TestAFailedReleaseKeepsTheVersionThatWorks(t *testing.T) {
	cases := []struct {
		name, cli string
		mode      cliMode
		damage    bool
	}{
		{name: "wrong checksum", cli: "claude", mode: good, damage: true},
		{name: "wrong version", cli: "codex", mode: wrongVersion},
		{name: "no version", cli: "claude", mode: noVersion},
		{name: "omp refuses initialize", cli: "omp", mode: refuses},
		{name: "opencode refuses initialize", cli: "opencode", mode: refuses},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			m := w.manager()

			require.Equal(t, "1.0.0", m.Install(t.Context(), publish(t, w.srv, c.cli, "1.0.0", good)).Version)
			before := w.current(c.cli)

			bad := publish(t, w.srv, c.cli, "2.0.0", c.mode)
			if c.damage {
				bad.SHA256 = strings.Repeat("0", 64)
			}

			state := m.Install(t.Context(), bad)
			assert.Equal(t, "1.0.0", state.Version, "the node keeps the version that works")
			assert.Equal(t, "2.0.0", state.Wanted)
			assert.NotEmpty(t, state.Error)
			assert.NotContains(t, state.Error, secret)
			assert.Equal(t, before, w.current(c.cli), "new Dispatches keep the old version")
			assert.NoDirExists(t, folder(w.home, c.cli, "2.0.0"), "nothing half-checked is published")

			// A failure that will recur ends the automatic tries at once (Orca's isFinalInstallFailure).
			assert.Equal(t, MaxTries, state.Tries)
		})
	}
}

// Scenario 3: a node that restarts keeps the version it had, before the control plane names one again.
func TestARestartKeepsTheVersionThatWorks(t *testing.T) {
	w := newWorld(t)

	require.Equal(t, "1.0.0", w.manager().Install(t.Context(), publish(t, w.srv, "codex", "1.0.0", good)).Version)
	path := w.current("codex")

	// The release server is gone; the node starts again.
	w.srv.Close()

	got, managed := Current(w.home, "codex")
	assert.Equal(t, path, got)
	assert.True(t, managed)
}

// Scenario 4: a release that fails is tried at most three times, an hour then two hours apart, a limit kept across
// restarts. A newer release or a person's retry starts again; a download cut short leaves the old version working
// and no half-done folder in use.
func TestTheTriesOfAReleaseAreLimited(t *testing.T) {
	w := newWorld(t)

	require.Equal(t, "1.0.0", w.manager().Install(t.Context(), publish(t, w.srv, "omp", "1.0.0", good)).Version)

	v2 := publish(t, w.srv, "omp", "2.0.0", good)
	path := strings.TrimPrefix(v2.URL, w.srv.URL)
	w.srv.breakWith(path, http.StatusServiceUnavailable)

	start := w.clock.Now()

	state := w.manager().Install(t.Context(), v2)
	assert.Equal(t, 1, state.Tries)
	assert.Equal(t, "1.0.0", state.Version)
	assert.Equal(t, start.Add(time.Hour), state.RetryAt)
	assert.Contains(t, state.Error, "503")

	// Asked again before the hour: no download.
	w.clock.advance(59 * time.Minute)
	state = w.manager().Install(t.Context(), v2)
	assert.Equal(t, 1, w.srv.count(path))
	assert.Equal(t, 1, state.Tries)
	assert.Contains(t, state.Error, "503", "the reason stays while it waits")

	w.clock.advance(time.Minute)
	assert.Equal(t, 2, w.manager().Install(t.Context(), v2).Tries)
	assert.Equal(t, 2, w.srv.count(path))

	w.clock.advance(time.Hour)
	assert.Equal(t, 2, w.manager().Install(t.Context(), v2).Tries, "the third try waits two hours")

	w.clock.advance(time.Hour)
	state = w.manager().Install(t.Context(), v2)
	assert.Equal(t, 3, state.Tries)
	assert.True(t, state.RetryAt.IsZero(), "no try follows the third")

	w.clock.advance(24 * time.Hour)
	assert.Equal(t, 3, w.manager().Install(t.Context(), v2).Tries, "a node that restarted tries no more")
	assert.Equal(t, 3, w.srv.count(path))
	assert.Equal(t, "1.0.0", w.manager().Install(t.Context(), v2).Version)

	// A person's retry starts again, and so does a newer release.
	w.srv.breakWith(path, 0)
	retried := v2
	retried.Retry = 1
	assert.Equal(t, nodeproto.ToolState{Name: "omp", Version: "2.0.0"}, w.manager().Install(t.Context(), retried))

	v3 := publish(t, w.srv, "omp", "3.0.0", good)
	w.srv.mu.Lock()
	w.srv.cut[strings.TrimPrefix(v3.URL, w.srv.URL)] = true
	w.srv.mu.Unlock()

	state = w.manager().Install(t.Context(), v3)
	assert.Equal(t, "2.0.0", state.Version, "a download cut short keeps the version that works")
	assert.Equal(t, 1, state.Tries)
	assert.NoDirExists(t, folder(w.home, "omp", "3.0.0"))

	v4 := publish(t, w.srv, "omp", "4.0.0", good)
	assert.Equal(t, "4.0.0", w.manager().Install(t.Context(), v4).Version, "a newer release starts again")
}

// Scenario 4, a crash: a node that stopped in the middle of an install left its download folder and a version
// folder without the receipt a finished install writes. Neither is used, and the leftover download is removed.
func TestACrashDuringAnInstallLeavesTheOldVersion(t *testing.T) {
	linuxOnly(t)

	w := newWorld(t)
	m := w.manager()

	require.Equal(t, "1.0.0", m.Install(t.Context(), publish(t, w.srv, "codex", "1.0.0", good)).Version)
	path := w.current("codex")

	leftover := filepath.Join(w.home, "tools", "codex", ".download-crashed", "release", "bin")
	require.NoError(t, os.MkdirAll(leftover, 0o700))
	//nolint:gosec // a command
	require.NoError(t, os.WriteFile(filepath.Join(leftover, "codex"), script("codex", "2.0.0", good), 0o700))

	half := filepath.Join(folder(w.home, "codex", "2.0.0"), "bin")
	require.NoError(t, os.MkdirAll(half, 0o700))
	//nolint:gosec // a command
	require.NoError(t, os.WriteFile(filepath.Join(half, "codex"), script("codex", "2.0.0", good), 0o700))

	got, _ := Current(w.home, "codex")
	assert.Equal(t, path, got, "the half-done folders are not used")

	m.Clean(t.Context(), "codex")
	assert.NoDirExists(t, filepath.Dir(leftover), "the leftover download is removed")
	assert.Equal(t, path, w.current("codex"))
}

// Scenario 5: Codex is installed as its whole package, and a package without one of its helpers is refused.
func TestCodexIsInstalledWhole(t *testing.T) {
	w := newWorld(t)
	m := w.manager()

	tool := publish(t, w.srv, "codex", "1.0.0", good)
	require.Equal(t, "1.0.0", m.Install(t.Context(), tool).Version)

	for _, helper := range codexHelpers {
		assert.FileExists(t, filepath.Join(folder(w.home, "codex", "1.0.0"), helper))
	}

	assert.Equal(t, filepath.Join(folder(w.home, "codex", "1.0.0"), "bin", "codex"), w.current("codex"))

	files := map[string][]byte{"bin/codex": script("codex", "1.1.0", good), "bin/codex-code-mode-host": []byte("x")}
	body := tarGz(t, files)
	sum := sha256.Sum256(body)
	partial := nodeproto.Tool{
		Name: "codex", Version: "1.1.0", URL: w.srv.URL + "/codex/partial.tar.gz", Binary: "bin/codex",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body)), Whole: true, Requires: codexHelpers,
	}
	w.srv.put("/codex/partial.tar.gz", body)

	state := m.Install(t.Context(), partial)
	assert.Equal(t, "1.0.0", state.Version)
	assert.Contains(t, state.Error, "codex-path/rg")
	assert.NoDirExists(t, folder(w.home, "codex", "1.1.0"))
}

// Scenario (issue #1867): a node without agy is told agy's release by the control plane's fleet, as any agent CLI
// (agentclis' Tools); it installs the archive whole after the --version and ACP checks, and the node's own agy,
// which the model gateway's turns run (node.go, agy.NewService), is the antigravity inside.
func TestAgyIsInstalledLikeTheOtherAgentCLIs(t *testing.T) {
	w := newWorld(t)
	m := w.manager()

	_, managed := Current(w.home, "agy")
	require.False(t, managed, "the node has no agy of its own yet")

	tool := publish(t, w.srv, "agy", "1.5.23", good)
	require.Equal(t, nodeproto.ToolState{Name: "agy", Version: "1.5.23"}, m.Install(t.Context(), tool))

	path, managed := Current(w.home, "agy")
	assert.True(t, managed)
	assert.Equal(t, filepath.Join(folder(w.home, "agy", "1.5.23"), "antigravity"), path)
}

// Scenario 6: the owner fixes an older version: new Dispatches go back to it without a download, and back to the
// newer one when the control plane names it again.
func TestAnOlderVersionCanBeFixed(t *testing.T) {
	w := newWorld(t)
	m := w.manager()

	v1 := publish(t, w.srv, "claude", "1.0.0", good)
	v2 := publish(t, w.srv, "claude", "2.0.0", good)
	require.Equal(t, "1.0.0", m.Install(t.Context(), v1).Version)
	require.Equal(t, "2.0.0", m.Install(t.Context(), v2).Version)

	assert.Equal(t, nodeproto.ToolState{Name: "claude", Version: "1.0.0"}, m.Install(t.Context(), v1))
	assert.Equal(t, filepath.Join(folder(w.home, "claude", "1.0.0"), "claude"), w.current("claude"))
	assert.Equal(t, 1, w.srv.count(strings.TrimPrefix(v1.URL, w.srv.URL)), "the kept copy is used again")

	assert.Equal(t, "2.0.0", m.Install(t.Context(), v2).Version)
	assert.Equal(t, filepath.Join(folder(w.home, "claude", "2.0.0"), "claude"), w.current("claude"))
}

// Scenario 7: the cleanup removes only other managed versions: never one a held Dispatch's worker names, never
// through a link, and nothing outside the CLI's own folder.
func TestTheCleanupRemovesOnlyUnusedManagedVersions(t *testing.T) {
	linuxOnly(t)

	w := newWorld(t)
	m := w.manager()

	for _, v := range []string{"1.0.0", "2.0.0", "3.0.0"} {
		require.Equal(t, v, m.Install(t.Context(), publish(t, w.srv, "opencode", v, good)).Version)
	}

	assert.NoDirExists(t, folder(w.home, "opencode", "1.0.0"), "removed once 3.0.0 came: neither current nor previous")

	// A held Dispatch's worker names 2.0.0 (its shim's spec, under bubblewrap here), whether or not it runs now.
	spec := filepath.Join(w.home, "run", "dsp_held")
	require.NoError(t, os.MkdirAll(spec, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(spec, "spec.json"),
		[]byte(`{"argv":["/usr/bin/bwrap","--","`+filepath.Join(folder(w.home, "opencode", "2.0.0"), "opencode")+
			`","acp"]}`), 0o600))

	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink(outside, folder(w.home, "opencode", "0.9.0")))

	require.Equal(t, "4.0.0", m.Install(t.Context(), publish(t, w.srv, "opencode", "4.0.0", good)).Version)
	require.Equal(t, "5.0.0", m.Install(t.Context(), publish(t, w.srv, "opencode", "5.0.0", good)).Version)

	assert.DirExists(t, folder(w.home, "opencode", "2.0.0"), "a held Dispatch's worker names it")
	assert.NoDirExists(t, folder(w.home, "opencode", "3.0.0"))
	assert.DirExists(t, folder(w.home, "opencode", "4.0.0"), "previous")
	assert.DirExists(t, folder(w.home, "opencode", "5.0.0"), "current")
	assert.FileExists(t, filepath.Join(outside, "keep"), "a link is not followed")

	link, err := os.Lstat(folder(w.home, "opencode", "0.9.0"))
	require.NoError(t, err)
	assert.Equal(t, os.ModeSymlink, link.Mode().Type(), "nor removed")

	// The folder of a binary the node holds for itself (the bubblewrap of a Codex package) stays too.
	m.Keep = func() []string { return []string{filepath.Join(folder(w.home, "opencode", "4.0.0"), "opencode")} }
	require.NoError(t, os.RemoveAll(spec))
	require.Equal(t, "6.0.0", m.Install(t.Context(), publish(t, w.srv, "opencode", "6.0.0", good)).Version)
	assert.NoDirExists(t, folder(w.home, "opencode", "2.0.0"))
	assert.DirExists(t, folder(w.home, "opencode", "4.0.0"), "held by the node")
}

// Scenario 9: too little free disk delays the install without counting a try, says why, and keeps the version that
// works.
func TestLowDiskDelaysAnInstall(t *testing.T) {
	w := newWorld(t)
	m := w.manager()

	require.Equal(t, "1.0.0", m.Install(t.Context(), publish(t, w.srv, "claude", "1.0.0", good)).Version)

	v2 := publish(t, w.srv, "claude", "2.0.0", good)
	w.mu.Lock()
	w.free = m.Floor + v2.Size - 1
	w.mu.Unlock()

	state := m.Install(t.Context(), v2)
	assert.Equal(t, "1.0.0", state.Version)
	assert.Equal(t, "2.0.0", state.Wanted)
	assert.Contains(t, state.Error, "disk")
	assert.Zero(t, state.Tries, "waiting for disk is not a try")
	assert.Zero(t, w.srv.count(strings.TrimPrefix(v2.URL, w.srv.URL)))

	w.mu.Lock()
	w.free = 100 << 30
	w.mu.Unlock()

	assert.Equal(t, nodeproto.ToolState{Name: "claude", Version: "2.0.0"}, m.Install(t.Context(), v2))
}

// Scenario 9 after an older node's copy failed its checks (review of #1579, P2-2): the download that would replace
// it waits for disk, and that wait is not a try either.
func TestLowDiskAfterAFailedTakeOverIsNotATry(t *testing.T) {
	w := newWorld(t)
	m := w.manager()

	tool := publish(t, w.srv, "omp", "18.18.6", good)
	legacy := filepath.Join(folder(w.home, "omp", "18.18.6"), "omp")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
	// Not the release's file: its checksum fails the take-over.
	require.NoError(t, os.WriteFile(legacy, script("omp", "18.18.6", wrongVersion), 0o700)) //nolint:gosec // a command

	w.mu.Lock()
	w.free = m.Floor + tool.Size - 1
	w.mu.Unlock()

	state := m.Install(t.Context(), tool)
	assert.Contains(t, state.Error, "disk")
	assert.Zero(t, state.Tries, "waiting for disk is not a try")
	assert.True(t, state.RetryAt.IsZero(), "nor waits an hour")
	assert.Zero(t, w.srv.count(strings.TrimPrefix(tool.URL, w.srv.URL)))

	w.mu.Lock()
	w.free = 100 << 30
	w.mu.Unlock()

	assert.Equal(t, nodeproto.ToolState{Name: "omp", Version: "18.18.6"}, m.Install(t.Context(), tool),
		"with room, the release is fetched at once")
	assert.Equal(t, 1, w.srv.count(strings.TrimPrefix(tool.URL, w.srv.URL)))
}

// omp leaves alone an install whose root has a manager.json, two folders above its command (omp
// src/cli/managed-install.ts); Orca writes one for its copies.
func TestOmpIsToldWhoManagesIt(t *testing.T) {
	w := newWorld(t)

	require.Equal(t, "1.0.0", w.manager().Install(t.Context(), publish(t, w.srv, "omp", "1.0.0", good)).Version)

	raw, err := os.ReadFile(filepath.Join(w.home, "tools", "omp", "manager.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"Hypomnema"}`, string(raw))
	assert.Equal(t, filepath.Join(w.home, "tools", "omp"), filepath.Dir(filepath.Dir(w.current("omp"))))
}

// A copy an older node installed (omp and opencode, pinned since issue #107) is taken over once it passes the
// checks, without a download.
func TestAnOlderNodesCopyIsTakenOver(t *testing.T) {
	w := newWorld(t)

	tool := publish(t, w.srv, "omp", "18.18.6", good)
	legacy := filepath.Join(folder(w.home, "omp", "18.18.6"), "omp")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
	require.NoError(t, os.WriteFile(legacy, script("omp", "18.18.6", good), 0o700)) //nolint:gosec // a command

	assert.Equal(t, nodeproto.ToolState{Name: "omp", Version: "18.18.6"}, w.manager().Install(t.Context(), tool))
	assert.Equal(t, legacy, w.current("omp"))
	assert.Zero(t, w.srv.count(strings.TrimPrefix(tool.URL, w.srv.URL)))
}

// An older node's opencode was unpacked from npm's archive, so its command cannot be checked against the release's
// checksum: it is fetched again and published in its place, while a worker that runs the old file keeps it, moved
// aside until nothing uses it (Orca repairs a copy without member hashes the same way).
func TestAnOlderNodesUnpackedCopyIsFetchedAgain(t *testing.T) {
	linuxOnly(t)

	w := newWorld(t)
	m := w.manager()

	tool := publish(t, w.srv, "opencode", "2.2.7", good)
	legacy := filepath.Join(folder(w.home, "opencode", "2.2.7"), "opencode")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
	require.NoError(t, os.WriteFile(legacy, script("opencode", "2.2.7", good), 0o700)) //nolint:gosec // a command

	worker := startWorker(t, legacy)

	assert.Equal(t, nodeproto.ToolState{Name: "opencode", Version: "2.2.7"}, m.Install(t.Context(), tool))
	assert.Equal(t, 1, w.srv.count(strings.TrimPrefix(tool.URL, w.srv.URL)))
	assert.Equal(t, legacy, w.current("opencode"), "the same path, now a checked copy")

	aside, err := filepath.Glob(filepath.Join(w.home, "tools", "opencode", replacedPrefix+"*", "2.2.7", "opencode"))
	require.NoError(t, err)
	require.Len(t, aside, 1, "the running worker's file is kept aside")

	stopWorker(t, worker)
	m.Clean(t.Context(), "opencode")

	assert.NoFileExists(t, aside[0], "and removed once nothing uses it")
}

// crashBetweenTheRenames leaves a CLI's version folder as a node that stopped between the two renames of a republish
// leaves it (review of #1579, P2-1): moved aside, and the new copy not yet renamed in.
func crashBetweenTheRenames(t *testing.T, home, name, version string) string {
	t.Helper()

	aside := filepath.Join(home, "tools", name, replacedPrefix+"crash")
	require.NoError(t, os.Mkdir(aside, 0o700))
	require.NoError(t, os.Rename(folder(home, name, version), filepath.Join(aside, version)))

	return aside
}

// Scenario 4, a crash during the switch: a node that stopped between moving a version's folder aside and renaming
// the new copy in keeps the version that worked. Until the folder is back, its CLI is unavailable, never the one on
// the PATH; the cleanup keeps the folder aside and puts it back, as the node does at its start and an install does.
func TestACrashBetweenTheRenamesOfARepublishKeepsTheOldVersion(t *testing.T) {
	linuxOnly(t)

	t.Run("the node's own copy", func(t *testing.T) {
		w := newWorld(t)
		m := w.manager()

		require.Equal(t, "1.0.0", m.Install(t.Context(), publish(t, w.srv, "codex", "1.0.0", good)).Version)
		path := w.current("codex")

		aside := crashBetweenTheRenames(t, w.home, "codex", "1.0.0")

		got, managed := Current(w.home, "codex")
		assert.Empty(t, got, "the version the record names is not whole")
		assert.True(t, managed, "the node has a copy of its own: its CLI is unavailable, not the PATH's")

		m.Clean(t.Context(), "codex")
		assert.Equal(t, path, w.current("codex"), "the cleanup puts the folder back, never removes it")
		assert.NoDirExists(t, aside)

		crashBetweenTheRenames(t, w.home, "codex", "1.0.0")
		Recover(w.home, nil)
		assert.Equal(t, path, w.current("codex"), "the node puts it back at its start")
	})

	t.Run("an install heals it", func(t *testing.T) {
		w := newWorld(t)
		m := w.manager()

		v1 := publish(t, w.srv, "omp", "1.0.0", good)
		require.Equal(t, "1.0.0", m.Install(t.Context(), v1).Version)
		path := w.current("omp")

		crashBetweenTheRenames(t, w.home, "omp", "1.0.0")

		assert.Equal(t, nodeproto.ToolState{Name: "omp", Version: "1.0.0"}, m.Install(t.Context(), v1))
		assert.Equal(t, path, w.current("omp"))
		assert.Equal(t, 1, w.srv.count(strings.TrimPrefix(v1.URL, w.srv.URL)), "without a download")
	})

	t.Run("an older node's copy", func(t *testing.T) {
		w := newWorld(t)
		m := w.manager()

		// The first start fetches opencode 2.2.7 again (TestAnOlderNodesUnpackedCopyIsFetchedAgain) and stops
		// between the renames: the record names no version of the node's own yet.
		legacy := filepath.Join(folder(w.home, "opencode", "2.2.7"), "opencode")
		require.NoError(t, os.MkdirAll(filepath.Dir(legacy), 0o700))
		require.NoError(t, os.WriteFile(legacy, script("opencode", "2.2.7", good), 0o700)) //nolint:gosec // a command

		crashBetweenTheRenames(t, w.home, "opencode", "2.2.7")

		_, managed := Current(w.home, "opencode")
		assert.False(t, managed, "the node has no copy of its own yet")

		m.Clean(t.Context(), "opencode")
		assert.FileExists(t, legacy, "the older node's copy is back, for the node to keep running it")
	})
}

// A home whose path holds glob characters still gets its moved-aside folder put back (#1591).
func TestRecoverWorksInAHomeWithGlobCharacters(t *testing.T) {
	linuxOnly(t)

	w := newWorld(t)
	m := w.manager()

	require.Equal(t, "1.0.0", m.Install(t.Context(), publish(t, w.srv, "codex", "1.0.0", good)).Version)

	odd := filepath.Join(t.TempDir(), "ho[me*")
	require.NoError(t, os.Rename(w.home, odd))

	crashBetweenTheRenames(t, odd, "codex", "1.0.0")
	Recover(odd, nil)

	assert.DirExists(t, folder(odd, "codex", "1.0.0"), "the folder is back although the home has [ and *")
}
