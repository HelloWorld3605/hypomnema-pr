// Package agentcli keeps the node's own copies of the agent CLIs its workers run (issue #919): Claude Code, Codex,
// omp and opencode, and agy, which serves the model gateway's Antigravity turns (issue #1867); pi runs on the server
// and is not one of them. The control plane names one release of each for
// the whole fleet, as it names an Integration's tool (nodeproto.Tool); the node installs it beside the versions it
// has, checks it, and makes it the version new Dispatches use, without a restart. A worker that runs keeps the
// version it started with, whose folder stays.
//
// After Orca's managed runtimes (github.com/stablyai/orca at 4b75a7e070, MIT; src/main/node-runtime):
//
//	tools/<name>/<version>/           one folder for each version, published whole by a rename
//	tools/<name>/<version>/.install-complete.json   the receipt, written before the rename
//	tools/<name>/.download-*/        a download in progress, never used, removed when unused
//	tools/<name>/.agentcli.json      the current and previous versions, and the tries of a release
//
// A release is used only once its checksum, its files, its --version and, for omp and opencode, ACP's initialize
// were right (OpenMausBot's engine-handshake.ts, Apache-2.0). A release that fails is tried at most three times, an
// hour then two hours apart, and a failure that will recur ends the tries at once (Orca's
// managed-runtime-auto-update.ts); the node keeps the version that works and never falls back to the CLI on its
// PATH once it has a copy of its own.
package agentcli

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/disk"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const (
	// MaxTries is how often a release is tried by itself; after that only a newer release or a person's retry
	// (nodeproto.Tool.Retry) fetches it (Orca's MAX_AUTOMATIC_ATTEMPTS).
	MaxTries = 3
	// retryAfter is the wait after the first failed try; it doubles after each (Orca's RETRY_MS * 2^(attempts-1)).
	retryAfter = time.Hour
	// unpackedRatio is how much larger than its download an archive unpacks, counted for the room an install
	// needs: Orca's UNPACKED_RATIO. Codex's 200 MB package unpacks to 504 MB (2026-11-30).
	unpackedRatio = 3
	// installTimeout bounds one install, download and checks (Orca's DEADLINE_MS).
	installTimeout = 45 * time.Minute

	stateFile     = ".agentcli.json"
	stagingPrefix = ".download-"
	// replacedPrefix is a version's folder an install moved aside to publish a whole copy in its place: a worker
	// may still run from it, so the cleanup removes it once nothing uses it.
	replacedPrefix = ".replaced-"
)

// cli is what differs between the CLIs.
type cli struct {
	// acp says the CLI must answer ACP's initialize too.
	acp bool
}

var kinds = map[string]cli{
	"claude": {}, "codex": {}, "omp": {acp: true}, "opencode": {acp: true},
	// agy serves the model gateway's Antigravity turns, not workers (issue #1867).
	"agy": {acp: true},
}

var versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// Managed says the node keeps its own copies of a tool of that name: it is an agent CLI.
func Managed(name string) bool {
	_, ok := kinds[name]

	return ok
}

// Manager installs the agent CLIs' releases and cleans their old versions. One install runs at a time.
type Manager struct {
	// Home is the node's home, its real path.
	Home string
	// Client fetches release files; nil is a client with a download's timeout.
	Client *http.Client
	// Now is the wall clock; nil is time.Now.
	Now func() time.Time
	// Floor is the free disk the node keeps: an install that would take it lower waits.
	Floor int64
	// Free is the free disk where the tools are; nil measures it.
	Free func(dir string) (int64, error)
	// InUse says whether a process uses a folder and whether that could be known; nil removes nothing.
	InUse func(dir string) (inUse, known bool)
	// Keep are paths the node holds for itself, whose version is never removed: the bubblewrap of a Codex
	// package its workers' temp isolation runs (internal/node/tempns).
	Keep   func() []string
	Logger *slog.Logger

	mu sync.Mutex
}

// root is the folder of a CLI's versions.
func root(home, name string) string { return filepath.Join(home, "tools", name) }

func (m *Manager) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}

	return m.Now()
}

func (m *Manager) logger() *slog.Logger {
	if m.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}

	return m.Logger
}

// Current is the command of the version of a CLI new Dispatches use, and whether the node has a copy of its own.
// A current version whose folder is no longer whole gives way to the previous one. Once the node has a copy of its
// own, the CLI is that copy or unavailable, "" and true, never the one on the PATH (review of #1579, P2-1): a record
// that names a current version, or one that cannot be read beside a whole version's folder. "" and false leave the
// CLI to an older node's copy or the PATH.
func Current(home, name string) (string, bool) {
	dir := root(home, name)

	st, err := readState(dir)
	if err != nil {
		return "", anyWhole(dir)
	}

	for _, version := range []string{st.Current, st.Previous} {
		if version == "" {
			continue
		}

		folder := filepath.Join(dir, version)
		if r, ok := readReceipt(folder); ok && r.Version == version && r.whole(folder) {
			return filepath.Join(folder, filepath.FromSlash(r.Command)), true
		}
	}

	return "", st.Current != ""
}

// anyWhole says a CLI's folder holds a version this package published whole.
func anyWhole(dir string) bool {
	entries, _ := os.ReadDir(dir)

	for _, entry := range entries {
		folder := filepath.Join(dir, entry.Name())
		if r, ok := readReceipt(folder); ok && r.Version == entry.Name() && r.whole(folder) {
			return true
		}
	}

	return false
}

// Recover puts back every version folder an install moved aside to publish another copy in its place, when the
// node stopped before the new copy was renamed in (review of #1579, P2-1). The node runs it at its start, before it
// finds its CLIs; an install and the cleanup run it too.
func Recover(home string, logger *slog.Logger) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	for name := range kinds {
		recoverReplaced(root(home, name), logger)
	}
}

// recoverReplaced renames a moved-aside version folder back to its place when that place is empty, and removes the
// folder it was moved into once it is empty.
func recoverReplaced(dir string, logger *slog.Logger) {
	entries, _ := os.ReadDir(dir) // not a glob: a home path may hold glob characters

	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), replacedPrefix) {
			continue
		}

		aside := filepath.Join(dir, entry.Name())

		if info, err := os.Lstat(aside); err != nil || !info.IsDir() {
			continue
		}

		for _, version := range stranded(dir, aside) {
			if err := os.Rename(filepath.Join(aside, version), filepath.Join(dir, version)); err != nil {
				logger.Warn("an agent CLI's version moved aside was not put back", slog.String("folder", aside),
					slog.Any("error", err))
			}
		}

		_ = os.Remove(aside) // only when empty
	}
}

// stranded are the versions in a moved-aside folder whose own place is empty: an install stopped between its two
// renames, so the copy aside is the one that worked.
func stranded(dir, aside string) []string {
	entries, err := os.ReadDir(aside)
	if err != nil {
		return nil
	}

	var out []string

	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !versionPattern.MatchString(entry.Name()) {
			continue
		}

		if _, err := os.Lstat(filepath.Join(dir, entry.Name())); errors.Is(err, fs.ErrNotExist) {
			out = append(out, entry.Name())
		}
	}

	return out
}

// Install has the release on this node and makes it the version new Dispatches use, and says what the node has.
// A release that cannot be installed now leaves the version the node had.
func (m *Manager) Install(ctx context.Context, tool nodeproto.Tool) nodeproto.ToolState {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := valid(tool); err != nil {
		return nodeproto.ToolState{Name: tool.Name, Wanted: tool.Version, Error: err.Error()}
	}

	dir := root(m.Home, tool.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nodeproto.ToolState{Name: tool.Name, Wanted: tool.Version, Error: err.Error()}
	}

	recoverReplaced(dir, m.logger())

	st, err := readState(dir)
	if err != nil {
		// A record that cannot be read is started again, as Orca reads an unreadable one as none.
		m.logger().WarnContext(ctx, "an agent CLI's record is unreadable", slog.String("cli", tool.Name),
			slog.Any("error", err))

		st = state{}
	}

	defer m.clean(ctx, tool.Name)

	folder := filepath.Join(dir, tool.Version)

	// The release is here, whole: it is used again, without a download (Orca's existing-folder path).
	if r, ok := readReceipt(folder); ok && r.Release == releaseID(tool) && r.Version == tool.Version && r.whole(folder) {
		return m.use(ctx, dir, &st, tool)
	}

	key := attempt{Release: releaseID(tool), Retry: tool.Retry}
	if t := st.Try; t != nil && t.same(key) {
		if t.Tries >= MaxTries {
			return st.report(tool, "")
		}

		// A clock that was ahead must not hold a try back for as long as it was ahead (Orca).
		if now := m.now(); t.Last.After(now) {
			t.Last = now
			_ = writeState(dir, st)

			return st.report(tool, "")
		} else if now.Before(t.due()) {
			return st.report(tool, "")
		}
	}

	// Waiting for disk is not a try, also when an older node's copy failed its checks and a download would replace
	// it (review of #1579, P2-2). Taking that copy over needs no room, so it is still tried, and not counted.
	adopt := m.adoptable(tool, folder)
	if err := m.room(ctx, dir, tool); err != nil {
		if adopt && m.adopt(ctx, tool, folder) == nil {
			return m.use(ctx, dir, &st, tool)
		}

		return st.report(tool, err.Error())
	}

	// A try is counted on disk before it starts, so a record that cannot be written stops the tries rather than
	// their limit (Orca's take).
	try := key
	if st.Try != nil && st.Try.same(key) {
		try = *st.Try
	}

	try.Tries++
	try.Last, try.Error = m.now(), ""
	st.Try = &try

	if err := writeState(dir, st); err != nil {
		return st.report(tool, "keeping the record of its tries: "+err.Error())
	}

	if adopt {
		if err := m.adopt(ctx, tool, folder); err == nil {
			return m.use(ctx, dir, &st, tool)
		} else {
			m.logger().WarnContext(ctx, "an agent CLI an older node installed did not pass the checks",
				slog.String("cli", tool.Name), slog.String("version", tool.Version), slog.Any("error", err))
		}
	}

	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()

	if err := m.install(ctx, tool, dir, folder); err != nil {
		return m.failed(ctx, dir, &st, tool, err)
	}

	return m.use(ctx, dir, &st, tool)
}

// use makes the release the current version, the one before it the previous.
func (m *Manager) use(ctx context.Context, dir string, st *state, tool nodeproto.Tool) nodeproto.ToolState {
	if st.Current != tool.Version || st.Try != nil {
		if st.Current != tool.Version {
			st.Previous, st.Current = st.Current, tool.Version
		}

		st.Try = nil

		if err := writeState(dir, *st); err != nil {
			return nodeproto.ToolState{
				Name: tool.Name, Wanted: tool.Version, Error: "keeping its version: " + err.Error(),
			}
		}
	}

	if tool.Name == "omp" {
		if err := writeOmpManager(dir); err != nil {
			m.logger().WarnContext(ctx, "omp is not told who manages it", slog.Any("error", err))
		}
	}

	return nodeproto.ToolState{Name: tool.Name, Version: tool.Version}
}

// failed records why a try failed. A try the node's own stop cut short is not counted.
func (m *Manager) failed(ctx context.Context, dir string, st *state, tool nodeproto.Tool, err error,
) nodeproto.ToolState {
	try := st.Try

	switch {
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled):
		try.Tries--
	case final(err):
		try.Tries = MaxTries
	}

	try.Error = err.Error()

	if err := writeState(dir, *st); err != nil {
		m.logger().WarnContext(ctx, "an agent CLI's tries are not kept", slog.Any("error", err))
	}

	m.logger().WarnContext(ctx, "an agent CLI's release was not installed", slog.String("cli", tool.Name),
		slog.String("version", tool.Version), slog.Int("tries", try.Tries), slog.String("reason", try.Error))

	return st.report(tool, "")
}

// valid refuses what the node cannot install as an agent CLI; the rest of a release's checks are the tools'
// (agenttool.ToolInstaller).
func valid(tool nodeproto.Tool) error {
	switch {
	case !Managed(tool.Name):
		return fmt.Errorf("%s is not an agent CLI", tool.Name)
	case !versionPattern.MatchString(tool.Version):
		return fmt.Errorf("%s: version %q is not a version", tool.Name, tool.Version)
	case tool.Whole && !agenttool.IsTarGz(tool.URL):
		return fmt.Errorf("%s: a whole package must be a .tar.gz", tool.Name)
	}

	for _, p := range append([]string{tool.Binary}, tool.Requires...) {
		if p == "" || path.Clean(p) != p || path.IsAbs(p) || p == ".." || strings.HasPrefix(p, "../") ||
			strings.HasPrefix(p, ".") {
			return fmt.Errorf("%s: %q is not a path inside its release", tool.Name, p)
		}
	}

	return nil
}

// releaseID names a release by its download's checksum, so a release published again with other files is never
// taken for it (Orca's runtimeReleaseId).
func releaseID(tool nodeproto.Tool) string {
	if tool.SHA256 != "" {
		return tool.SHA256
	}

	return tool.SHA512
}

// command is the command's path in a version's folder: the binary's own path in a whole package, else the CLI's
// name, as tools have always been installed (agenttool.ToolPath).
func command(tool nodeproto.Tool) string {
	if tool.Whole {
		return tool.Binary
	}

	return tool.Name
}

// room says why the release cannot be installed without taking the disk below its floor, or nil. Without a size
// only the floor itself is checked; a disk that cannot be measured delays a release with a size (Orca's automatic
// install, which does not start when free space cannot be read).
func (m *Manager) room(ctx context.Context, dir string, tool nodeproto.Tool) error {
	free := m.Free
	if free == nil {
		free = func(dir string) (int64, error) {
			usage, err := disk.UsageWithContext(ctx, diskguard.ExistingDir(dir))
			if err != nil {
				return 0, err
			}

			return int64(min(usage.Free, 1<<63-1)), nil
		}
	}

	needed := tool.Size
	if agenttool.IsTarGz(tool.URL) {
		needed += tool.Size * unpackedRatio
	}

	available, err := free(dir)
	if err != nil {
		if tool.Size > 0 {
			return fmt.Errorf("waiting for disk: its free space cannot be read (%w)", err)
		}

		// Without a size, a disk that cannot be read holds no install back, as before issue #919.
		return nil
	}

	if available-needed < m.Floor {
		return fmt.Errorf("waiting for disk: %s %s needs %d MB above the disk floor of %d MB, and %d MB are free",
			tool.Name, tool.Version, megabytes(needed), megabytes(m.Floor), megabytes(available))
	}

	return nil
}

func megabytes(n int64) int64 { return (n + 1<<20 - 1) >> 20 }

// adoptable says the version's folder holds a copy an older node installed (issue #107's tools), without the
// receipt this package writes, whose command can be checked against the release's checksum: the release file was
// the command itself. A command unpacked from an archive cannot, so it is fetched again and published in its place,
// as Orca repairs a copy without member hashes (managed-runtime-release-install.ts).
func (m *Manager) adoptable(tool nodeproto.Tool, folder string) bool {
	if tool.Whole || agenttool.IsTarGz(tool.URL) {
		return false
	}

	if _, ok := readReceipt(folder); ok {
		return false
	}

	info, err := os.Lstat(filepath.Join(folder, tool.Name))

	return err == nil && info.Mode().IsRegular()
}

// adopt takes over an older node's copy once it passes the checks: its checksum, its version and handshake (Orca
// verifies the members of an existing folder and writes the receipt it lacks). Its receipt is written in place.
func (m *Manager) adopt(ctx context.Context, tool nodeproto.Tool, folder string) error {
	cmd := filepath.Join(folder, tool.Name)

	if err := checkSum(cmd, tool); err != nil {
		return err
	}

	if err := probe(ctx, tool.Name, tool.Version, cmd); err != nil {
		return err
	}

	return writeReceipt(folder, tool)
}

func checkSum(file string, tool nodeproto.Tool) error {
	in, err := os.Open(file) //nolint:gosec // a command under the node's own tools
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // Read only.

	var sum hash.Hash = sha256.New()
	if tool.SHA256 == "" {
		sum = sha512.New()
	}

	if _, err := io.Copy(sum, in); err != nil {
		return err
	}

	if hex.EncodeToString(sum.Sum(nil)) != releaseID(tool) {
		return fmt.Errorf("%s %s: the installed command is not the pinned release", tool.Name, tool.Version)
	}

	return nil
}

// install fetches the release into a download folder of its own, unpacks and checks it there, and publishes it
// whole by a rename (Orca's installRuntimeRelease): a crash at any point leaves no version folder half made, and
// the download folder is removed by the next cleanup.
func (m *Manager) install(ctx context.Context, tool nodeproto.Tool, dir, folder string) error {
	staging, err := os.MkdirTemp(dir, stagingPrefix)
	if err != nil {
		return fmt.Errorf("making a folder for the download: %w", err)
	}
	defer os.RemoveAll(staging) //nolint:errcheck // The next cleanup removes what is left.

	release := filepath.Join(staging, "release")
	if err := os.Mkdir(release, 0o700); err != nil {
		return err
	}

	// The install's deadline bounds the download, not a client's: Claude Code's binary is 402 MB.
	client := m.Client
	if client == nil {
		client = &http.Client{}
	}

	installer := agenttool.ToolInstaller{Home: m.Home, Client: client}

	archive, err := installer.Fetch(ctx, tool, staging)
	if err != nil {
		return err
	}

	cmd := filepath.Join(release, filepath.FromSlash(command(tool)))

	switch {
	case tool.Whole:
		err = unpackWhole(archive, release)
	case agenttool.IsTarGz(tool.URL):
		err = agenttool.UnpackMember(archive, tool.Binary, cmd)
	default:
		err = os.Rename(archive, cmd)
	}

	if err != nil {
		return fmt.Errorf("unpacking %s %s: %w", tool.Name, tool.Version, err)
	}

	_ = os.Remove(archive)

	if err := requireFiles(release, tool); err != nil {
		return err
	}

	if err := probe(ctx, tool.Name, tool.Version, cmd); err != nil {
		return err
	}

	if err := writeReceipt(release, tool); err != nil {
		return err
	}

	// A folder of that version without this release's receipt (another release of the version, an older node's
	// copy that did not pass) is moved aside, not removed: a worker may run from it.
	if _, err := os.Lstat(folder); err == nil {
		aside, err := os.MkdirTemp(dir, replacedPrefix)
		if err != nil {
			return err
		}

		if err := os.Rename(folder, filepath.Join(aside, filepath.Base(folder))); err != nil {
			return fmt.Errorf("moving the earlier %s %s aside: %w", tool.Name, tool.Version, err)
		}
	}

	if err := os.Rename(release, folder); err != nil {
		return fmt.Errorf("publishing %s %s: %w", tool.Name, tool.Version, err)
	}

	return nil
}

// requireFiles checks the command and the files it needs beside it are there, as commands its owner can run
// (Orca's verifyMembers for a package whose archive alone is hashed).
func requireFiles(release string, tool nodeproto.Tool) error {
	for _, p := range append([]string{command(tool)}, tool.Requires...) {
		file := filepath.Join(release, filepath.FromSlash(p))

		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() {
			return &finalError{fmt.Errorf("the %s %s release has no %s", tool.Name, tool.Version, p)}
		}

		if err := os.Chmod(file, 0o700); err != nil { //nolint:gosec // A command, run by its owner.
			return err
		}
	}

	return nil
}

// writeOmpManager tells omp who manages its copies: it reads manager.json two folders above its command and then
// leaves the install alone (omp src/cli/managed-install.ts; Orca writes one for its own).
func writeOmpManager(dir string) error {
	file := filepath.Join(dir, "manager.json")
	if raw, err := os.ReadFile(file); err == nil && string(raw) == `{"name":"Hypomnema"}` { //nolint:gosec // ours
		return nil
	}

	return writeFileAtomic(file, []byte(`{"name":"Hypomnema"}`))
}

// writeFileAtomic writes a file whole and renames it into place, so a crash never leaves half of it.
func writeFileAtomic(file string, body []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*.tmp")
	if err != nil {
		return err
	}

	_, err = tmp.Write(body)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}

	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}

	if err != nil {
		_ = os.Remove(tmp.Name())
	}

	return err
}

// finalError is a failure that recurs on every try: the release itself is not the pinned one, or it ran here and
// refused to start (Orca's isFinalInstallFailure).
type finalError struct{ error }

func (e *finalError) Unwrap() error { return e.error }

func final(err error) bool {
	var (
		f        *finalError
		checksum *agenttool.ChecksumError
	)

	return errors.As(err, &f) || (errors.As(err, &checksum) && checksum.Whole)
}

// named says one of paths is dir or inside it.
func named(paths []string, dir string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
	})
}
