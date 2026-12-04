package agentclis_test

import (
	"crypto/sha256"
	"crypto/sha512"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// vendors is a fake of the four vendors' release servers (issue #919): Claude Code's release folder, GitHub's API
// for Codex and omp, and npm's registry for opencode. No account and no model is involved. Each CLI publishes the
// version set in latest; a release's files are made from its name and version, so their checksums are known.
type vendors struct {
	srv *httptest.Server

	mu     sync.Mutex
	latest map[string]string
	// broken makes a CLI's lookup answer 500; slow makes it hang until the request ends.
	broken, slow map[string]bool
	// prerelease marks the GitHub release a prerelease, as `releases/latest` never answers but a fake may.
	prerelease map[string]bool
	// noSums leaves a CLI's checksum list without its files; badDigest makes GitHub's digest disagree with it.
	noSums, badDigest map[string]bool
}

func newVendors(t *testing.T) *vendors {
	t.Helper()

	v := &vendors{
		latest: map[string]string{
			"claude": "2.1.330", "codex": "0.172.0", "omp": "19.3.0", "opencode": "2.4.3", "agy": "1.5.23",
			"pi": "1.9.0",
		},
		broken: map[string]bool{}, slow: map[string]bool{}, prerelease: map[string]bool{},
		noSums: map[string]bool{}, badDigest: map[string]bool{},
	}
	v.srv = httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(v.srv.Close)

	return v
}

func (v *vendors) set(cli, version string) {
	v.mu.Lock()
	defer v.mu.Unlock()

	v.latest[cli] = version
}

func (v *vendors) flag(m map[string]bool, cli string, on bool) {
	v.mu.Lock()
	defer v.mu.Unlock()

	m[cli] = on
}

func (v *vendors) endpoints() agentclis.Endpoints {
	return agentclis.Endpoints{
		Claude: v.srv.URL + "/claude", GitHubAPI: v.srv.URL + "/github", NPM: v.srv.URL + "/npm",
		Agy: v.srv.URL + "/agy",
	}
}

// body is a release file's content: its CLI, version and name.
func body(cli, version, name string) []byte { return []byte(cli + " " + version + " " + name) }

func sum256(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

func sum512(b []byte) string {
	s := sha512.Sum512(b)

	return hex.EncodeToString(s[:])
}

var claudePlatforms = []string{"linux-x64", "linux-arm64", "darwin-x64", "darwin-arm64", "linux-x64-musl"}

func codexAssets() []string {
	return []string{
		"codex-package-x86_64-unknown-linux-musl.tar.gz", "codex-package-aarch64-unknown-linux-musl.tar.gz",
		"codex-package-x86_64-apple-darwin.tar.gz", "codex-package-aarch64-apple-darwin.tar.gz",
		"codex-package-x86_64-unknown-linux-musl.tar.zst",
	}
}

func ompAssets() []string {
	return []string{"omp-linux-x64", "omp-linux-arm64", "omp-darwin-x64", "omp-darwin-arm64", "omp-linux-musl-x64"}
}

func (v *vendors) serve(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	latest := map[string]string{}

	for k, x := range v.latest {
		latest[k] = x
	}

	broken, slow, pre := copyFlags(v.broken), copyFlags(v.slow), copyFlags(v.prerelease)
	noSums, badDigest := copyFlags(v.noSums), copyFlags(v.badDigest)
	v.mu.Unlock()

	path := r.URL.Path
	cli := cliOf(path)

	if slow[cli] {
		<-r.Context().Done()

		return
	}

	if broken[cli] {
		http.Error(w, "down", http.StatusInternalServerError)

		return
	}

	switch {
	case path == "/claude/latest":
		_, _ = fmt.Fprintf(w, "%s\n", latest["claude"])
	case strings.HasPrefix(path, "/claude/") && strings.HasSuffix(path, "/manifest.json"):
		version := strings.TrimSuffix(strings.TrimPrefix(path, "/claude/"), "/manifest.json")
		platforms := map[string]any{}

		for _, p := range claudePlatforms {
			b := body("claude", version, p)
			platforms[p] = map[string]any{"binary": "claude", "checksum": sum256(b), "size": len(b)}
		}

		writeJSON(w, map[string]any{"version": version, "platforms": platforms})
	case strings.HasPrefix(path, "/claude/"):
		parts := strings.Split(strings.TrimPrefix(path, "/claude/"), "/")
		_, _ = w.Write(body("claude", parts[0], parts[1])) //nolint:gosec // A fake release server's file.
	case path == "/github/repos/openai/codex/releases/latest":
		v.release(w, "codex", "rust-v"+latest["codex"], latest["codex"], codexAssets(), "codex-package_SHA256SUMS",
			pre["codex"], badDigest["codex"])
	case path == "/github/repos/can1357/oh-my-pi/releases/latest":
		v.release(w, "omp", "v"+latest["omp"], latest["omp"], ompAssets(), "SHA256SUMS.txt", pre["omp"],
			badDigest["omp"])
	case strings.HasPrefix(path, "/dl/"):
		// /dl/<cli>/<version>/<asset>
		parts := strings.Split(strings.TrimPrefix(path, "/dl/"), "/")
		if strings.Contains(parts[2], "SHA256SUMS") {
			var lines []string

			assets := ompAssets()
			if parts[0] == "codex" {
				assets = codexAssets()
			}

			if !noSums[parts[0]] {
				for _, a := range assets {
					lines = append(lines, sum256(body(parts[0], parts[1], a))+"  "+a)
				}
			}

			_, _ = fmt.Fprintln(w, strings.Join(lines, "\n")) //nolint:gosec // A fake release server's file.

			return
		}

		_, _ = w.Write(body(parts[0], parts[1], parts[2])) //nolint:gosec // A fake release server's file.
	case path == "/npm/@opencode/cli/latest":
		writeJSON(w, map[string]any{"name": "@opencode/cli", "version": latest["opencode"]})
	case strings.HasPrefix(path, "/npm/@opencode/cli-") && strings.Contains(path, "/-/"):
		// As registry.npmjs.org (2026-11-30): a HEAD answers 200 without a Content-Length, and only a ranged GET
		// says the total, in its Content-Range.
		file := path[strings.LastIndex(path, "/")+1:]
		b := body("opencode", "", file)

		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case r.Header.Get("Range") == "bytes=0-0":
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(b)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(b[:1]) //nolint:gosec // A fake release server's file.
		default:
			_, _ = w.Write(b) //nolint:gosec // A fake release server's file.
		}
	case strings.HasPrefix(path, "/npm/@opencode/cli-"):
		rest := strings.TrimPrefix(path, "/npm/@opencode/cli-")
		target, version, _ := strings.Cut(rest, "/")
		file := "cli-" + target + "-" + version + ".tgz"
		b := body("opencode", "", file)
		integrity := sha512.Sum512(b)
		writeJSON(w, map[string]any{
			"name": "@opencode/cli-" + target, "version": version,
			"dist": map[string]any{
				"tarball":   v.srv.URL + "/npm/@opencode/cli-" + target + "/-/" + file,
				"integrity": "sha512-" + base64.StdEncoding.EncodeToString(integrity[:]),
			},
		})
	case path == "/npm/@earendil-works/pi-coding-agent/latest":
		version := latest["pi"]
		file := "pi-coding-agent-" + version + ".tgz"
		b := body("pi", "", file)
		integrity := sha512.Sum512(b)
		integrityVal := "sha512-" + base64.StdEncoding.EncodeToString(integrity[:])
		if badDigest["pi"] {
			integrityVal = "sha256-notsha512"
		}
		writeJSON(w, map[string]any{
			"name": coordinator.PiPackage, "version": version,
			"dist": map[string]any{
				"tarball":   v.srv.URL + "/npm/@earendil-works/pi-coding-agent/-/" + file,
				"integrity": integrityVal,
			},
		})
	case strings.HasPrefix(path, "/npm/@earendil-works/pi-coding-agent/-/"):
		file := path[strings.LastIndex(path, "/")+1:]
		b := body("pi", "", file)

		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case r.Header.Get("Range") == "bytes=0-0":
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(b)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(b[:1]) //nolint:gosec // A fake release server's file.
		default:
			_, _ = w.Write(b) //nolint:gosec // A fake release server's file.
		}
	case strings.HasPrefix(path, "/agy/manifests/"):
		// As the Antigravity CLI's installer reads it (install.sh, 2026-12-04): one manifest a platform.
		platform := strings.TrimSuffix(strings.TrimPrefix(path, "/agy/manifests/"), ".json")
		file := "cli_" + platform + ".tar.gz"
		writeJSON(w, map[string]any{
			"version": latest["agy"], "url": v.srv.URL + "/agy/dl/" + latest["agy"] + "/" + file,
			"sha512": sum512(body("agy", latest["agy"], file)),
		})
	case strings.HasPrefix(path, "/agy/dl/"):
		parts := strings.Split(strings.TrimPrefix(path, "/agy/dl/"), "/")
		b := body("agy", parts[0], parts[1])
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		_, _ = w.Write(b) //nolint:gosec // A fake release server's file.
	default:
		http.NotFound(w, r)
	}
}

func (v *vendors) release(w http.ResponseWriter, cli, tag, version string, names []string, sums string,
	prerelease, badDigest bool,
) {
	assets := make([]map[string]any, 0, len(names)+1)

	for _, name := range names {
		b := body(cli, version, name)
		digest := "sha256:" + sum256(b)

		if badDigest {
			digest = "sha256:" + strings.Repeat("0", 64)
		}

		assets = append(assets, map[string]any{
			"name": name, "size": len(b), "digest": digest,
			"browser_download_url": v.srv.URL + "/dl/" + cli + "/" + version + "/" + name,
		})
	}

	assets = append(assets, map[string]any{
		"name": sums, "size": 100, "browser_download_url": v.srv.URL + "/dl/" + cli + "/" + version + "/" + sums,
	})

	writeJSON(w, map[string]any{"tag_name": tag, "prerelease": prerelease, "draft": false, "assets": assets})
}

func cliOf(path string) string {
	switch {
	case strings.HasPrefix(path, "/claude/"):
		return "claude"
	case strings.Contains(path, "openai/codex"), strings.HasPrefix(path, "/dl/codex/"):
		return "codex"
	case strings.Contains(path, "oh-my-pi"), strings.HasPrefix(path, "/dl/omp/"):
		return "omp"
	case strings.HasPrefix(path, "/npm/@earendil-works/"):
		return "pi"
	case strings.HasPrefix(path, "/npm/"):
		return "opencode"
	case strings.HasPrefix(path, "/agy/"):
		return "agy"
	}

	return ""
}

func copyFlags(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, x := range m {
		out[k] = x
	}

	return out
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v) //nolint:errchkjson // A fake's answer: a failed write fails the lookup.
}

// clock is a clock a test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

type world struct {
	db      *sql.DB
	vendors *vendors
	clock   *clock
	timeout time.Duration
}

func newWorld(t *testing.T) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	return &world{
		db: db, vendors: newVendors(t), clock: &clock{now: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)},
		timeout: 5 * time.Second,
	}
}

// service is the control plane's side as a start makes it: a new one is a restart, on the same database.
func (w *world) service(t *testing.T) *agentclis.Service {
	t.Helper()

	s := agentclis.New(agentclis.Config{
		DB: w.db, Now: w.clock.Now, Client: w.vendors.srv.Client(), Endpoints: w.vendors.endpoints(),
		LookupTimeout: w.timeout,
	})
	require.NoError(t, s.KeepPins(t.Context()))

	return s
}

func byName(tools []nodeproto.Tool) map[string]nodeproto.Tool {
	out := map[string]nodeproto.Tool{}
	for _, tool := range tools {
		out[tool.Name] = tool
	}

	return out
}

func cliOfFleet(t *testing.T, f agentclis.Fleet, name string) agentclis.CLI {
	t.Helper()

	for _, c := range f.CLIs {
		if c.Name == name {
			return c
		}
	}

	t.Fatalf("no CLI %s in %+v", name, f)

	return agentclis.CLI{}
}

// Scenario: the control plane starts with this change and finds the vendors' latest releases, but the fleet's
// switch is off: every node, one that keeps its own copies or an older one, is told exactly what it was told before
// (omp and opencode at this release's pins, no Claude Code or Codex). Merging or releasing turns nothing on.
func TestTheFleetStaysAsItWasUntilTheOwnerTurnsItOn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	s := w.service(t)

	s.LookUp(t.Context())

	fleet, err := s.Fleet(t.Context())
	require.NoError(t, err)
	assert.False(t, fleet.On, "the switch is off after the migration")
	assert.Equal(t, "2.1.330", cliOfFleet(t, fleet, "claude").Latest, "the lookups still run, for the owner to see")

	for _, system := range [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}} {
		pins := agenttool.RuntimeTools(system[0], system[1])
		assert.Equal(t, pins, s.Tools(t.Context(), system[0], system[1], true), "a node that keeps its own copies")
		assert.Equal(t, pins, s.Tools(t.Context(), system[0], system[1], false), "an older node")
	}
}

// Scenario: the owner turns it on. A node that keeps its own copies is told the latest stable release of all four
// CLIs, each with a checksum its vendor published; when a vendor publishes a newer one, the next hourly lookup names
// it. An older node, which knows neither Claude Code, Codex, SHA-512 nor a whole package, is told only the pins.
func TestANewReleaseReachesTheNodesThatKeepTheirOwnCopies(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	s := w.service(t)
	require.NoError(t, s.SetOn(t.Context(), true))

	s.LookUp(t.Context())

	tools := byName(s.Tools(t.Context(), "linux", "amd64", true))
	require.Len(t, tools, 5)

	claude := tools["claude"]
	b := body("claude", "2.1.330", "linux-x64")
	assert.Equal(t, nodeproto.Tool{
		Name: "claude", Version: "2.1.330", URL: w.vendors.srv.URL + "/claude/2.1.330/linux-x64/claude",
		SHA256: sum256(b), Binary: "claude", Size: int64(len(b)),
	}, claude)

	codex := tools["codex"]
	asset := "codex-package-x86_64-unknown-linux-musl.tar.gz"
	b = body("codex", "0.172.0", asset)
	assert.Equal(t, nodeproto.Tool{
		Name: "codex", Version: "0.172.0", URL: w.vendors.srv.URL + "/dl/codex/0.172.0/" + asset,
		SHA256: sum256(b), Binary: "bin/codex", Size: int64(len(b)), Whole: true,
		Requires: []string{"bin/codex-code-mode-host", "codex-path/rg", "codex-resources/bwrap"},
	}, codex, "Codex is its whole package, with the helpers its command needs beside it")

	omp := tools["omp"]
	b = body("omp", "19.3.0", "omp-linux-x64")
	assert.Equal(t, nodeproto.Tool{
		Name: "omp", Version: "19.3.0", URL: w.vendors.srv.URL + "/dl/omp/19.3.0/omp-linux-x64",
		SHA256: sum256(b), Binary: "omp-linux-x64", Size: int64(len(b)),
	}, omp)

	opencode := tools["opencode"]
	file := "cli-linux-x64-baseline-2.4.3.tgz"
	b = body("opencode", "", file)
	assert.Equal(t, nodeproto.Tool{
		Name: "opencode", Version: "2.4.3",
		URL:    w.vendors.srv.URL + "/npm/@opencode/cli-linux-x64-baseline/-/" + file,
		SHA512: sum512(b), Binary: "package/bin/opencode", Size: int64(len(b)),
	}, opencode, "npm's integrity, as hex, and the size its tarball's server gives")

	agy := tools["agy"]
	file = "cli_linux_amd64.tar.gz"
	b = body("agy", "1.5.23", file)
	assert.Equal(t, nodeproto.Tool{
		Name: "agy", Version: "1.5.23", URL: w.vendors.srv.URL + "/agy/dl/1.5.23/" + file,
		SHA512: sum512(b), Binary: "antigravity", Size: int64(len(b)), Whole: true,
	}, agy, "agy's archive whole, its command the antigravity inside (issue #1867)")

	darwin := byName(s.Tools(t.Context(), "darwin", "arm64", true))
	assert.Equal(t, []string{"bin/codex-code-mode-host", "codex-path/rg"}, darwin["codex"].Requires,
		"bwrap is Linux's")

	assert.Equal(t, agenttool.RuntimeTools("linux", "amd64"), s.Tools(t.Context(), "linux", "amd64", false),
		"an older node is told only the pins")

	// Codex publishes a newer release: the next lookup is an hour after the last, and names it.
	w.vendors.set("codex", "0.173.0")
	s.LookUp(t.Context())
	assert.Equal(t, "0.172.0", byName(s.Tools(t.Context(), "linux", "amd64", true))["codex"].Version,
		"looked up at most once an hour")

	w.clock.add(time.Hour)
	s.LookUp(t.Context())
	assert.Equal(t, "0.173.0", byName(s.Tools(t.Context(), "linux", "amd64", true))["codex"].Version)
}

// Scenario: after a good lookup, one vendor is down, another hangs, one publishes only a prerelease and one's
// checksums are missing or disagree with GitHub's own digest. Each keeps the last good release, and its error is
// kept for the owner to see. A restart of the control plane keeps the same target.
func TestAFailedOrSlowLookupKeepsTheLastGoodTarget(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.timeout = 200 * time.Millisecond
	s := w.service(t)
	require.NoError(t, s.SetOn(t.Context(), true))

	s.LookUp(t.Context())

	before := s.Tools(t.Context(), "linux", "amd64", true)
	require.Len(t, before, 5)

	w.vendors.set("claude", "2.1.331")
	w.vendors.flag(w.vendors.broken, "claude", true)
	w.vendors.set("codex", "0.173.0")
	w.vendors.flag(w.vendors.slow, "codex", true)
	w.vendors.set("omp", "19.4.0")
	w.vendors.flag(w.vendors.badDigest, "omp", true)
	w.vendors.set("opencode", "2.5.0-beta.1")

	w.clock.add(time.Hour)
	s.LookUp(t.Context())

	assert.Equal(t, before, s.Tools(t.Context(), "linux", "amd64", true))

	fleet, err := s.Fleet(t.Context())
	require.NoError(t, err)

	for _, name := range []string{"claude", "codex", "omp", "opencode"} {
		assert.NotEmpty(t, cliOfFleet(t, fleet, name).LookupError, name)
	}

	assert.Equal(t, "2.1.330", cliOfFleet(t, fleet, "claude").Latest)

	// A prerelease on GitHub, and a checksum list without the file, are refused too.
	w.vendors.flag(w.vendors.slow, "codex", false)
	w.vendors.flag(w.vendors.prerelease, "codex", true)
	w.vendors.flag(w.vendors.badDigest, "omp", false)
	w.vendors.flag(w.vendors.noSums, "omp", true)
	w.clock.add(time.Hour)
	s.LookUp(t.Context())
	assert.Equal(t, before, s.Tools(t.Context(), "linux", "amd64", true))

	assert.Equal(t, before, w.service(t).Tools(t.Context(), "linux", "amd64", true), "after a restart")

	// Once they publish a good release again, it is named.
	w.vendors.flag(w.vendors.broken, "claude", false)
	w.clock.add(time.Hour)
	s.LookUp(t.Context())

	fleet, err = s.Fleet(t.Context())
	require.NoError(t, err)
	assert.Empty(t, cliOfFleet(t, fleet, "claude").LookupError)
	assert.Equal(t, "2.1.331", byName(s.Tools(t.Context(), "linux", "amd64", true))["claude"].Version)
}

// Scenario: Codex 0.173.0 turns out bad. The owner fixes Codex at 0.172.0, which a node used before; it can not be
// fixed at a version no node has passed. New lookups do not move it, a restart keeps it, and going back to Automatic
// names the latest again.
func TestAFixedVersionHoldsUntilTheOwnerGoesBackToAutomatic(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	s := w.service(t)
	require.NoError(t, s.SetOn(t.Context(), true))
	s.LookUp(t.Context())

	require.ErrorIs(t, s.Choose(t.Context(), "codex", "0.172.0"), agentclis.ErrInvalid,
		"no node has passed it yet")

	s.Passed(t.Context(), []nodeproto.ToolState{{Name: "codex", Version: "0.172.0"}, {Name: "gws", Version: "1"}})

	w.vendors.set("codex", "0.173.0")
	w.clock.add(time.Hour)
	s.LookUp(t.Context())
	require.Equal(t, "0.173.0", byName(s.Tools(t.Context(), "linux", "amd64", true))["codex"].Version)

	require.NoError(t, s.Choose(t.Context(), "codex", "0.172.0"))
	assert.Equal(t, "0.172.0", byName(s.Tools(t.Context(), "linux", "amd64", true))["codex"].Version)

	w.vendors.set("codex", "0.174.0")
	w.clock.add(time.Hour)
	s.LookUp(t.Context())
	assert.Equal(t, "0.172.0", byName(w.service(t).Tools(t.Context(), "linux", "amd64", true))["codex"].Version,
		"a node that connects later, after a restart, follows the same choice")

	fleet, err := s.Fleet(t.Context())
	require.NoError(t, err)
	codex := cliOfFleet(t, fleet, "codex")
	assert.Equal(t, "0.172.0", codex.Fixed)
	assert.Equal(t, "0.172.0", codex.Target)
	assert.Equal(t, "0.174.0", codex.Latest)
	assert.Equal(t, []string{"0.172.0"}, codex.Passed)

	require.NoError(t, s.Choose(t.Context(), "codex", ""))
	assert.Equal(t, "0.174.0", byName(s.Tools(t.Context(), "linux", "amd64", true))["codex"].Version)

	require.ErrorIs(t, s.Choose(t.Context(), "unknown-cli", ""), agentclis.ErrNotFound, "unknown CLI is rejected")
}

// Scenario: a node gave up on a release after its tries; the owner asks to try again. The count a node is told
// only grows, also across a restart (#1591: a lower one would start a try at once), and it is told to older nodes
// never.
func TestAPersonsRetryOnlyRaisesTheCount(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	s := w.service(t)
	require.NoError(t, s.SetOn(t.Context(), true))
	s.LookUp(t.Context())

	require.NoError(t, s.Retry(t.Context(), "claude"))
	require.NoError(t, s.Retry(t.Context(), "claude"))

	tools := byName(w.service(t).Tools(t.Context(), "linux", "amd64", true))
	assert.Equal(t, 2, tools["claude"].Retry)
	assert.Zero(t, tools["codex"].Retry)

	for _, tool := range s.Tools(t.Context(), "linux", "amd64", false) {
		assert.Zero(t, tool.Retry, tool.Name)
	}

	require.ErrorIs(t, s.Retry(t.Context(), "unknown-cli"), agentclis.ErrNotFound)
}

// Scenario: the switch is on but no lookup has answered yet, or a vendor has no build for a system: omp and
// opencode stay at the pins and Claude Code and Codex are not named, so each node keeps the CLI it has.
func TestWithoutAReleaseANodeKeepsWhatItHas(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	s := w.service(t)
	require.NoError(t, s.SetOn(t.Context(), true))

	assert.Equal(t, agenttool.RuntimeTools("linux", "amd64"), s.Tools(t.Context(), "linux", "amd64", true))

	s.LookUp(t.Context())
	assert.Empty(t, s.Tools(t.Context(), "windows", "amd64", true))
}

// Scenario: the owner turns updates on, holds omp at this release's pin, and asks the machines to try it again twice
// after they gave up; then he turns updates off. Off names the pins again, Claude Code and Codex no longer, and the
// count of retries a node that keeps its own copies is told does not go down for the same release (#1591: a lower
// count starts a try at once). An older node is told the pins as before, without it.
func TestTurningItOffNamesThePinsAndKeepsTheRetries(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	s := w.service(t)
	require.NoError(t, s.SetOn(t.Context(), true))
	s.LookUp(t.Context())

	s.Passed(t.Context(), []nodeproto.ToolState{{Name: "omp", Version: "18.18.6"}})
	require.NoError(t, s.Choose(t.Context(), "omp", "18.18.6"))
	require.NoError(t, s.Retry(t.Context(), "omp"))
	require.NoError(t, s.Retry(t.Context(), "omp"))

	on := byName(s.Tools(t.Context(), "linux", "amd64", true))
	require.Equal(t, "18.18.6", on["omp"].Version)
	require.Equal(t, 2, on["omp"].Retry)
	require.Contains(t, on, "claude")

	require.NoError(t, s.SetOn(t.Context(), false))

	off := byName(s.Tools(t.Context(), "linux", "amd64", true))
	assert.NotContains(t, off, "claude", "each machine keeps its own Claude Code")
	assert.NotContains(t, off, "codex")
	assert.Equal(t, on["omp"].SHA256, off["omp"].SHA256, "the same release")
	assert.Equal(t, 2, off["omp"].Retry, "the count never goes down")
	assert.Equal(t, "2.2.7", off["opencode"].Version)

	assert.Equal(t, agenttool.RuntimeTools("linux", "amd64"), s.Tools(t.Context(), "linux", "amd64", false))

	fleet, err := s.Fleet(t.Context())
	require.NoError(t, err)
	assert.Empty(t, cliOfFleet(t, fleet, "omp").Downloads, "nothing is downloaded while off")
	assert.Equal(t, "18.18.6", cliOfFleet(t, fleet, "omp").Target)
}

// Scenario (issue #1867): agy's manifests name a release older than the oldest that runs a chat on a home it is
// given (Orca's 1.5.5): it is not taken, and the lookup says why.
func TestAnAgyOlderThanTheMinimumIsNotTaken(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.vendors.set("agy", "1.4.9")
	s := w.service(t)
	require.NoError(t, s.SetOn(t.Context(), true))

	s.LookUp(t.Context())

	assert.NotContains(t, byName(s.Tools(t.Context(), "linux", "amd64", true)), "agy")

	fleet, err := s.Fleet(t.Context())
	require.NoError(t, err)
	assert.Contains(t, cliOfFleet(t, fleet, "agy").LookupError, "older than 1.5.5")
}

// Scenario (issue #1813): pi joins the fleet's release lookup from npm with its SHA-512 integrity and tarball size,
// targeting the control plane host rather than worker nodes. While off, PiTarget returns the embedded pin; when on,
// it follows Automatic or a fixed version that the host has passed, honors Retry, and rejects prereleases or bad
// integrity without losing the last good release.
func TestPiJoinsLookupAndTargetsControlPlaneNotNodes(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	s := w.service(t)

	// While off, PiTarget stays at the release's embedded pin.
	pin := coordinator.PiPinVersion()
	require.NotEmpty(t, pin)

	offTarget, err := s.PiTarget(t.Context())
	require.NoError(t, err)
	assert.False(t, offTarget.On)
	assert.Equal(t, pin, offTarget.Version)
	assert.Empty(t, offTarget.URL)

	// Turning on before a lookup still falls back to the pin.
	require.NoError(t, s.SetOn(t.Context(), true))

	beforeLookup, err := s.PiTarget(t.Context())
	require.NoError(t, err)
	assert.True(t, beforeLookup.On)
	assert.Equal(t, pin, beforeLookup.Version)

	// First lookup finds pi 1.9.0 from npm with SHA-512 and size; worker nodes never receive pi.
	s.LookUp(t.Context())

	for _, sys := range [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"darwin", "arm64"}} {
		assert.NotContains(t, byName(s.Tools(t.Context(), sys[0], sys[1], true)), "pi")
		assert.NotContains(t, byName(s.Tools(t.Context(), sys[0], sys[1], false)), "pi")
	}

	wantBody := body("pi", "", "pi-coding-agent-1.9.0.tgz")
	target, err := s.PiTarget(t.Context())
	require.NoError(t, err)
	assert.True(t, target.On)
	assert.Equal(t, "1.9.0", target.Version)
	assert.Equal(t, sum512(wantBody), target.SHA512)
	assert.Equal(t, int64(len(wantBody)), target.Size)
	assert.Contains(t, target.URL, "/@earendil-works/pi-coding-agent/-/pi-coding-agent-1.9.0.tgz")

	// Cannot fix pi at 1.9.0 until the host has passed it.
	require.ErrorIs(t, s.Choose(t.Context(), "pi", "1.9.0"), agentclis.ErrInvalid)

	s.RecordHostPassed(t.Context(), "pi", "1.9.0")
	require.NoError(t, s.Choose(t.Context(), "pi", "1.9.0"))

	// A newer release does not move a fixed pi.
	w.vendors.set("pi", "1.10.0")
	w.clock.add(time.Hour)
	s.LookUp(t.Context())

	fixed, err := s.PiTarget(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "1.9.0", fixed.Version)

	// Going back to Automatic moves to 1.10.0.
	require.NoError(t, s.Choose(t.Context(), "pi", ""))

	auto, err := s.PiTarget(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "1.10.0", auto.Version)

	// Retry increments pi's retry count.
	require.NoError(t, s.Retry(t.Context(), "pi"))

	retried, err := s.PiTarget(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, retried.Retry)

	// Prerelease and bad integrity fail lookup and keep 1.10.0 as latest.
	w.vendors.set("pi", "1.11.0-beta.1")
	w.clock.add(time.Hour)
	s.LookUp(t.Context())

	fleet, err := s.Fleet(t.Context())
	require.NoError(t, err)
	piCLI := cliOfFleet(t, fleet, "pi")
	assert.Equal(t, "1.10.0", piCLI.Latest)
	assert.Contains(t, piCLI.LookupError, "not a stable version")

	w.vendors.set("pi", "1.11.0")
	w.vendors.flag(w.vendors.badDigest, "pi", true)
	w.clock.add(time.Hour)
	s.LookUp(t.Context())

	fleet, err = s.Fleet(t.Context())
	require.NoError(t, err)
	piCLI = cliOfFleet(t, fleet, "pi")
	assert.Equal(t, "1.10.0", piCLI.Latest)
	assert.Contains(t, piCLI.LookupError, "no matching npm tarball and integrity")
}
