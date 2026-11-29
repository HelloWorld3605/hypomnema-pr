package ytdlp

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// yt-dlp and Deno are installed under the control plane's own folder, with no root, as its ffmpeg is
// (internal/controlplane/videos/ffmpeg/install.go) and the shared browser's programs
// (internal/controlplane/browser/install.go):
//
//	<dir>/yt-dlp/<version>/yt-dlp
//	<dir>/deno/<version>/deno
//
// A file is downloaded beside its place, checked against its size and checksum, put into <version>.tmp and run there
// (`--version`): only then is the folder renamed into place. A version is never replaced in place: a new pin is a new
// folder, and the folders of other versions are removed once it is in place. The programs are run by these absolute
// paths, never through PATH, so a yt-dlp a server happens to have is never used.

const (
	downloadTimeout = 15 * time.Minute
	checkTimeout    = 30 * time.Second
	downloadsDir    = "downloads"
	// maxProgramBytes bounds a program unpacked from a .zip: Deno 2.9.8 is 96 MB.
	maxProgramBytes = 512 << 20
)

// Config is what an Installer needs.
type Config struct {
	// Dir is the folder the programs go in, the control plane's own.
	Dir    string
	Logger *slog.Logger
	// Client fetches the files; nil is a client with the download's time limit.
	Client *http.Client
}

// Tools are the installed programs, by absolute path.
type Tools struct {
	YtDlp string
	Deno  string
}

// Installer has the pinned yt-dlp and Deno installed and runs yt-dlp with that Deno.
type Installer struct {
	cfg      Config
	programs []program
	// turn is held by the one install running; others wait for it or their context.
	turn chan struct{}

	mu    sync.Mutex
	tools Tools
}

// New returns an Installer. Nothing is fetched until Start, Ensure or Run.
func New(cfg Config) *Installer {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	return &Installer{cfg: cfg, programs: []program{ytDlp(), deno()}, turn: make(chan struct{}, 1)}
}

// Versions names the pinned releases, "yt-dlp 2026.11.23 and deno 2.9.8".
func (i *Installer) Versions() string {
	names := make([]string, 0, len(i.programs))
	for _, p := range i.programs {
		names = append(names, p.Name+" "+p.Version)
	}

	return strings.Join(names, " and ")
}

// Start installs the programs in the background, so that serving does not wait for them; what fails is logged, and
// the next Ensure tries again (ffmpeg's Installer.Start).
func (i *Installer) Start(ctx context.Context) {
	go func() {
		if _, err := i.Ensure(ctx); err != nil {
			if ctx.Err() == nil {
				i.cfg.Logger.WarnContext(ctx, "yt-dlp could not be installed",
					slog.String("event", "listening.ytdlp_install_failed"), slog.String("error", err.Error()))
			}

			return
		}

		i.cfg.Logger.InfoContext(ctx, "yt-dlp is installed",
			slog.String("event", "listening.ytdlp_installed"), slog.String("versions", i.Versions()))
	}()
}

// Ensure has the pinned programs installed and checked and returns them.
func (i *Installer) Ensure(ctx context.Context) (Tools, error) {
	select {
	case i.turn <- struct{}{}:
	case <-ctx.Done():
		return Tools{}, ctx.Err()
	}
	defer func() { <-i.turn }()

	i.mu.Lock()
	have := i.tools
	i.mu.Unlock()

	if have.YtDlp != "" && regular(have.YtDlp) && regular(have.Deno) {
		return have, nil
	}

	paths := make([]string, 0, len(i.programs))

	for _, p := range i.programs {
		path, err := i.install(ctx, p)
		if err != nil {
			return Tools{}, err
		}

		paths = append(paths, path)
	}

	tools := Tools{YtDlp: paths[0], Deno: paths[1]}

	i.mu.Lock()
	i.tools = tools
	i.mu.Unlock()

	return tools, nil
}

// Run runs the pinned yt-dlp with its arguments and the pinned Deno as its JavaScript runtime (yt-dlp's
// `--js-runtimes deno:<path>`, wiki "EJS": a runtime not on PATH is named by its path), and gives what it printed, its
// standard error and how it ended: listening's Command. When the programs cannot be installed, the error says which
// and why, and wraps exec.ErrNotFound: the program is not there.
func (i *Installer) Run(ctx context.Context, args ...string) ([]byte, string, error) {
	tools, err := i.Ensure(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("the control plane has not installed its pinned %s: %w (%w)", i.Versions(), err,
			exec.ErrNotFound)
	}

	return run(ctx, tools.YtDlp, append([]string{"--js-runtimes", "deno:" + tools.Deno}, args...)...)
}

// install has the program in place and returns its path, fetching it unless its version's folder is there.
func (i *Installer) install(ctx context.Context, p program) (string, error) {
	system := runtime.GOOS + "/" + runtime.GOARCH

	rel, ok := p.Releases[system]
	if !ok {
		return "", fmt.Errorf("%s %s has no build for %s", p.Name, p.Version, system)
	}

	root := filepath.Join(i.cfg.Dir, p.Name)
	home := filepath.Join(root, p.Version)
	command := filepath.Join(home, p.Name)

	if regular(command) {
		return command, nil
	}

	downloads := filepath.Join(root, downloadsDir)

	// What an earlier try left half-way is not resumed: the file is fetched again whole.
	if err := os.RemoveAll(downloads); err != nil {
		return "", fmt.Errorf("clearing an earlier try at %s: %w", p.Name, err)
	}

	if err := os.MkdirAll(downloads, 0o700); err != nil {
		return "", fmt.Errorf("making the folder of %s: %w", p.Name, err)
	}
	defer os.RemoveAll(downloads) //nolint:errcheck // A leftover is cleared by the next try.

	file, err := i.download(ctx, p, rel, downloads)
	if err != nil {
		return "", err
	}

	tmp := home + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return "", fmt.Errorf("clearing an earlier try at %s: %w", p.Name, err)
	}

	if err := place(file, rel, filepath.Join(tmp, p.Name)); err != nil {
		_ = os.RemoveAll(tmp)

		return "", fmt.Errorf("unpacking %s %s: %w", p.Name, p.Version, err)
	}

	// Checked where it was put, before anything in use changes.
	if err := check(ctx, p, filepath.Join(tmp, p.Name)); err != nil {
		_ = os.RemoveAll(tmp)

		return "", err
	}

	if err := os.RemoveAll(home); err != nil {
		return "", err
	}

	if err := os.Rename(tmp, home); err != nil {
		_ = os.RemoveAll(tmp)

		return "", fmt.Errorf("installing %s %s: %w", p.Name, p.Version, err)
	}

	i.removeOthers(root, p.Version)

	return command, nil
}

// download fetches the program's file into dir and returns its path once its size and checksum matched, as ffmpeg's
// installer does.
func (i *Installer) download(ctx context.Context, p program, rel release, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	client := i.cfg.Client
	if client == nil {
		client = &http.Client{Timeout: downloadTimeout}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.URL, nil)
	if err != nil {
		return "", fmt.Errorf("%s: building the request: %w", p.Name, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetching %s %s: %w", p.Name, p.Version, err)
	}
	defer resp.Body.Close() //nolint:errcheck // The body was read or the read failed; closing adds nothing.

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetching %s %s: status %d", p.Name, p.Version, resp.StatusCode)
	}

	file, err := os.CreateTemp(dir, "download-*")
	if err != nil {
		return "", fmt.Errorf("%s: making a file for the download: %w", p.Name, err)
	}

	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(resp.Body, rel.Bytes+1))

	if closeErr := file.Close(); err == nil {
		err = closeErr
	}

	switch got := hex.EncodeToString(sum.Sum(nil)); {
	case err != nil:
		err = fmt.Errorf("fetching %s %s: %w", p.Name, p.Version, err)
	case n != rel.Bytes:
		err = fmt.Errorf("%s %s: the file is not the pinned %d bytes; nothing was installed", p.Name, p.Version,
			rel.Bytes)
	case got != rel.SHA256:
		err = fmt.Errorf("%s %s: the file's checksum is %s, not the pinned %s; nothing was installed", p.Name,
			p.Version, got, rel.SHA256)
	}

	if err != nil {
		_ = os.Remove(file.Name())

		return "", err
	}

	return file.Name(), nil
}

// place puts the checked file at to: the file itself, or the one member of the .zip it is.
func place(file string, rel release, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}

	if rel.Member == "" {
		in, err := os.Open(file) //nolint:gosec // The control plane's own download.
		if err != nil {
			return err
		}
		defer in.Close() //nolint:errcheck // Read only.

		return write(in, to, rel.Bytes)
	}

	archive, err := zip.OpenReader(file)
	if err != nil {
		return fmt.Errorf("the file is not a .zip: %w", err)
	}
	defer archive.Close() //nolint:errcheck // Read only.

	for _, member := range archive.File {
		if member.Name != rel.Member {
			continue
		}

		return writeMember(member, to)
	}

	return fmt.Errorf("the file has no %s", rel.Member)
}

func writeMember(member *zip.File, to string) error {
	if !member.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", member.Name)
	}

	in, err := member.Open()
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // Read only.

	return write(in, to, maxProgramBytes)
}

// write copies at most limit bytes into a program only its owner reads or runs.
func write(in io.Reader, to string, limit int64) error {
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700) //nolint:gosec // Its own folder.
	if err != nil {
		return err
	}

	n, err := io.Copy(out, io.LimitReader(in, limit+1))

	if closeErr := out.Close(); err == nil {
		err = closeErr
	}

	if err == nil && n > limit {
		err = fmt.Errorf("the program is over %d MB", limit>>20)
	}

	return err
}

// check runs the program's `--version` and says when it is not the pinned release: yt-dlp prints its version alone,
// Deno "deno <version> (…)".
func check(ctx context.Context, p program, path string) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	out, stderr, err := run(ctx, path, "--version")
	if err != nil {
		return fmt.Errorf("%s %s does not run: %w: %s", p.Name, p.Version, err, strings.TrimSpace(stderr))
	}

	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if first != p.Version && !strings.HasPrefix(first, p.Name+" "+p.Version+" ") {
		return fmt.Errorf("%s %s says its version is %q", p.Name, p.Version, first)
	}

	return nil
}

// removeOthers removes the folders of the program's other versions, once the pinned one is in place.
func (i *Installer) removeOthers(root, version string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}

	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == version {
			continue
		}

		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			i.cfg.Logger.Warn("an earlier yt-dlp or deno could not be removed",
				slog.String("event", "listening.ytdlp_cleanup_failed"), slog.String("error", err.Error()))
		}
	}
}

func regular(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.Mode().IsRegular()
}

func run(ctx context.Context, path string, args ...string) ([]byte, string, error) {
	for try := 0; ; try++ {
		var stdout, stderr bytes.Buffer

		cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // The installed program, by its absolute path.
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()

		// A program just written may still be open in a process another goroutine forked meanwhile
		// (golang/go#22315): it runs once that process has exec'd (ffmpeg's run).
		if errors.Is(err, syscall.ETXTBSY) && try < 5 && ctx.Err() == nil {
			time.Sleep(100 * time.Millisecond)

			continue
		}

		return stdout.Bytes(), stderr.String(), err
	}
}
