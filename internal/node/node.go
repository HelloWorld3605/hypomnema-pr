// Package node assembles the node: its configuration file, the CLIs it
// finds, and its commands. The configuration lives in the node's home
// (default ~/.hypomnema-node) as config.json, mode 0600 in a 0700
// directory, as Omnara's daemon.json (internal/omnarad/daemon_config.go at
// 0ef1711); it holds the node's token and nothing else secret.
package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/acp"
	"github.com/kl3inIT/hypomnema/internal/node/agentcli"
	"github.com/kl3inIT/hypomnema/internal/node/agy"
	"github.com/kl3inIT/hypomnema/internal/node/claude"
	"github.com/kl3inIT/hypomnema/internal/node/codex"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/device"
	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/nodeexec"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/skills"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/tempns"
	"github.com/kl3inIT/hypomnema/internal/node/terminal"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Runtimes the node looks for on its PATH, by CLI name (Orca local-agent-cli-presence.ts).
var knownRuntimes = append([]string{"claude", "codex"}, acp.Runtimes()...)

const versionTimeout = 10 * time.Second

// Config is the node's configuration file.
type Config struct {
	// URL is the control plane's base URL.
	URL string `json:"url"`
	// Token is the node's token, from `hypomnema nodes add`.
	Token string `json:"token"`
	// WorktreeRoot is where the node makes its worktrees.
	WorktreeRoot string           `json:"worktree_root"`
	Disk         diskguard.Policy `json:"disk"`
	// MirrorGitTimeout and MirrorGitGrace are optional Go durations for mirror Git commands.
	MirrorGitTimeout string `json:"mirror_git_timeout,omitempty"`
	MirrorGitGrace   string `json:"mirror_git_grace,omitempty"`
	// DisableAutoUpdate keeps the node at its version (Nezha's
	// disable_auto_update). UpdateEveryMinutes sets how often it looks for a
	// newer release (Nezha's self_update_period); zero is a random interval of
	// one to two days.
	DisableAutoUpdate  bool `json:"disable_auto_update,omitempty"`
	UpdateEveryMinutes int  `json:"update_every_minutes,omitempty"`
	// DisableTerminal turns off the terminal the owner opens from the web. It
	// is set only here, on the machine: the control plane cannot turn it back
	// on (Nezha's disable_command_execute).
	DisableTerminal bool `json:"disable_terminal,omitempty"`
	// Device is the device this machine holds: "android" for a machine made
	// to run an Android emulator, which its first-boot script sets with
	// `install --device android`; empty for none (issue #417).
	Device string `json:"device,omitempty"`
	// DeviceGPU is the phone emulator's renderer, its -gpu mode
	// (device.GPUModes); empty: device.DefaultGPU. Set here, on the machine,
	// to measure another renderer (issue #554).
	DeviceGPU string `json:"device_gpu,omitempty"`
	// An "accounts" key, where a node kept the paths of Claude token files
	// until issue #381, is ignored when read and dropped when written.
}

// DefaultHome is ~/.hypomnema-node.
func DefaultHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home directory: %w", err)
	}

	return filepath.Join(home, ".hypomnema-node"), nil
}

func configPath(home string) string { return filepath.Join(home, "config.json") }

// StatePath is the node's state database in its home.
func StatePath(home string) string { return filepath.Join(home, "state.db") }

// Init writes the configuration. The token is read from tokenFile, so it
// never appears on a command line or in shell history.
func Init(home, rawURL, tokenFile, worktreeRoot string) error {
	raw, err := os.ReadFile(tokenFile) //nolint:gosec // the owner names the file holding the token
	if err != nil {
		return fmt.Errorf("reading the token file: %w", err)
	}

	return Configure(home, rawURL, strings.TrimSpace(string(raw)), worktreeRoot, "")
}

// Configure writes the configuration with the token given. An existing
// configuration keeps its accounts, and its device unless one is named.
func Configure(home, rawURL, token, worktreeRoot, device string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fmt.Errorf("the control plane URL %q must be http(s)://host", rawURL)
	}

	if !strings.HasPrefix(token, "hyp_node_v1_") && !strings.HasPrefix(token, "hyn_") {
		return errors.New("that does not hold a node token (hyp_node_v1_… or hyn_…)")
	}

	if device != "" && device != nodeproto.DeviceAndroid {
		return fmt.Errorf("the device %q is not one a node holds; it can be %s", device, nodeproto.DeviceAndroid)
	}

	// An install over a node that is already there changes where it connects and with what, and nothing else:
	// what the machine's owner set in its configuration stays, the worktree root too unless another is named.
	old, oldErr := LoadConfig(home)
	if oldErr != nil && !errors.Is(oldErr, os.ErrNotExist) {
		return oldErr
	}

	if worktreeRoot == "" && oldErr == nil {
		worktreeRoot = old.WorktreeRoot
	}

	if worktreeRoot == "" {
		worktreeRoot = filepath.Join(home, "worktrees")
	}

	if !filepath.IsAbs(worktreeRoot) {
		return fmt.Errorf("the worktree root %q must be absolute", worktreeRoot)
	}

	if err := os.MkdirAll(home, 0o700); err != nil {
		return fmt.Errorf("making %s: %w", home, err)
	}

	if err := os.Chmod(home, 0o700); err != nil { //nolint:gosec // a directory needs its execute bit; 0700 is owner-only
		return fmt.Errorf("restricting %s: %w", home, err)
	}

	cfg := Config{Disk: diskguard.DefaultPolicy()}
	if oldErr == nil {
		cfg = old
	}

	cfg.URL, cfg.Token, cfg.WorktreeRoot = strings.TrimSuffix(rawURL, "/"), token, worktreeRoot
	if device != "" {
		cfg.Device = device
	}

	return saveConfig(home, cfg)
}

func saveConfig(home string, cfg Config) error {
	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the configuration: %w", err)
	}

	// Written whole and renamed into place, so a crash never leaves half a file.
	tmp := configPath(home) + ".tmp"
	if err := os.WriteFile(tmp, append(body, '\n'), 0o600); err != nil {
		return fmt.Errorf("writing the configuration: %w", err)
	}

	if err := os.Rename(tmp, configPath(home)); err != nil {
		return fmt.Errorf("saving the configuration: %w", err)
	}

	return nil
}

// Run runs the daemon with the runtimes' workers until ctx ends.
func Run(ctx context.Context, home string, logger *slog.Logger) error {
	socketHome, err := filepath.Abs(home)
	if err != nil {
		return fmt.Errorf("resolving the configured node home: %w", err)
	}
	home, err = filepath.EvalSymlinks(socketHome)
	if err != nil {
		return fmt.Errorf("resolving the node home: %w", err)
	}
	cfg, err := LoadConfig(home)
	if err != nil {
		return err
	}
	timeout, err := mirrorDuration("mirror_git_timeout", cfg.MirrorGitTimeout)
	if err != nil {
		return err
	}
	grace, err := mirrorDuration("mirror_git_grace", cfg.MirrorGitGrace)
	if err != nil {
		return err
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("finding the node binary: %w", err)
	}

	// A CLI's version an install moved aside when the node stopped is put back before the CLIs are found (#919).
	agentcli.Recover(home, logger)

	runtimes := FindRuntimes(ctx, home, pinnedRuntimes())

	paths, managed := runtimePaths(runtimes)
	claudePath, codexPath := paths["claude"], paths["codex"]

	db, err := statedb.Open(ctx, StatePath(home), time.Now)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // Closing at shutdown; nothing is left to report it to.

	// The machine's boot ID, said at each connect so the control plane can tell a reboot (issue #1608).
	boot := machineBootID(ctx, logger, shim.BootID)

	logger.InfoContext(ctx, "node starting", slog.String("event", "node.starting"), slog.String("url", cfg.URL),
		slog.Int("runtimes", len(runtimes)), slog.String("boot_id", boot))

	// The shells the owner opens from the web end with the node.
	var terminals *terminal.Manager
	if terminal.Supported() && !cfg.DisableTerminal {
		terminals = terminal.New(terminal.Options{})
		defer terminals.Close()
	}

	// An agent's commands on this machine (issue #543), and those it left running in the background, end with the
	// node.
	commands := nodeexec.New()
	defer commands.Close()

	// The phone of a machine made to hold one (issue #417): installed and started when the control plane asks.
	// It is left running when the node ends, and the next node takes it back.
	var (
		phone      *device.Manager
		phoneSays  daemon.Phone
		watchPhone func(ctx context.Context) daemon.PhoneView
		takes      daemon.Takes
	)

	if cfg.Device == nodeproto.DeviceAndroid {
		phone = device.New(device.Options{
			Dir: filepath.Join(home, "device"), KVM: CanUseKVM, Logger: logger, GPU: cfg.DeviceGPU,
		})
		phoneSays, takes = phone, phone
		watchPhone = func(ctx context.Context) daemon.PhoneView { return phone.Watch(ctx) }

		go phone.Run(ctx)
	}

	// The agents that speak ACP share one runtime (issues #107, #1956).
	acpRuntime := &acp.ACPRuntime{Home: home, Exe: exe, Paths: paths, Managed: managed, URL: cfg.URL}
	claudeRuntime := &claude.ClaudeRuntime{Home: home, Exe: exe, URL: cfg.URL}
	claudeRuntime.SetCLI(claudePath, managed["claude"])
	// A Codex worker's model comes from the control plane's gateway (issue #107).
	codexRuntime := &codex.CodexRuntime{Home: home, Exe: exe, URL: cfg.URL}
	codexRuntime.SetCLI(codexPath, managed["codex"])

	byRuntime, err := registry(
		entry{"claude", claudeRuntime}, entry{"codex", codexRuntime},
		entry{"omp", acpRuntime}, entry{"opencode", acpRuntime},
		// agy runs its own agent loop under an Antigravity account, from this node (issue #1956).
		entry{"agy", acpRuntime},
	)
	if err != nil {
		return err
	}

	decoders := map[string]func() transcript.Decoder{
		claude.Format: claude.NewDecoder, codex.Format: codex.NewDecoder, acp.Format: acp.NewDecoder,
	}
	// Workers' transcripts go to the control plane beside their reports, whatever the runtime (issues #43, #157).
	transcripts := &transcript.Forwarder{
		Home: home, Logger: logger, Decoders: decoders,
	}

	// Workers get their Dispatch's temp directory as /tmp where bubblewrap can make the namespace (issue #895);
	// elsewhere they run with TMPDIR only, which is said once here and at each hello.
	isolation := tempns.Probe(ctx, codexPath)
	if !isolation.On() {
		logger.WarnContext(ctx, "workers' temp isolation is off: they run with TMPDIR only",
			slog.String("event", "node.temp_isolation_off"), slog.String("reason", isolation.Reason))
	}

	// Workers run in one systemd user slice under the memory ceiling the control plane sends, where the user
	// manager delegates memory (issue #1313); elsewhere they run as before, which is said once here and at each
	// hello.
	memory := memlimit.Probe(ctx)
	if !memory.On() {
		logger.WarnContext(ctx, "workers' memory is not limited: they run in the node's own cgroup",
			slog.String("event", "node.memory_limit_off"), slog.String("reason", memory.Reason))
	}
	ceiling := &memlimit.Ceiling{Limit: memory, Logger: logger}

	// The node's own copies of the agent CLIs (issue #919). The folder of the bubblewrap the workers' temp
	// isolation found, which may be a Codex package's, is never removed while the node runs.
	clis := &agentcli.Manager{
		Home: home, Floor: cfg.Disk.FloorBytes, InUse: daemon.ProcessesUsing, Logger: logger,
		Keep: func() []string { return []string{isolation.Bwrap} },
	}

	all := runners{
		supervisor: &runner.Supervisor{
			Home: home, SocketHome: socketHome, Exe: exe, URL: cfg.URL, Logger: logger, Isolation: isolation,
			Memory: memory, Tagged: runner.TaggedProcesses, Decoders: decoders,
			Worktrees: worktree.Maker{
				Root: home, Logger: logger, GitTimeout: timeout, GitGrace: grace,
				CacheEnv: runner.SharedCacheEnv(home),
			},
		},
		byRuntime: byRuntime, transcripts: transcripts, skills: skills.Cache{
			Home: home, URL: cfg.URL, Token: cfg.Token, Client: &http.Client{Timeout: 5 * time.Minute},
		},
	}

	// The model gateway's Antigravity turns, with the official agy (issue #1867): the node's own copy, else the one on
	// its PATH. Each account has a home of its own under the node's.
	agyTurns := agy.NewService(filepath.Join(home, "agy"), func() (string, error) {
		if path, managed := agentcli.Current(home, "agy"); managed {
			if path == "" {
				return "", errors.New("the node's own agy is not whole")
			}

			return path, nil
		}

		return exec.LookPath("agy")
	}, logger)
	agyTurns.NodeExe = exe
	defer agyTurns.Close()

	go func() {
		// A worker idle past its time ends even when no turn comes to sweep the pool.
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				agyTurns.Sweep()
			}
		}
	}()

	userHome, _ := os.UserHomeDir()
	caches := diskguard.Caches{
		Policy: cfg.Disk, WorktreeRoot: cfg.WorktreeRoot, NodeHome: home, UserHome: userHome,
		WorkerPath: runner.Path, Logger: logger,
	}
	d := daemon.New(daemon.Config{
		URL: cfg.URL, Token: cfg.Token, WorktreeRoot: cfg.WorktreeRoot, Version: platform.Version, Runtimes: runtimes,
		System:    DetectSystem(ctx, cfg.WorktreeRoot),
		Stats:     func(ctx context.Context) *nodeproto.SystemStats { return MeasureSystem(ctx, cfg.WorktreeRoot) },
		DiskFloor: cfg.Disk.FloorBytes,
		Disk: func(ctx context.Context) nodeproto.DiskSpace {
			sample, _ := cfg.Disk.Measure(ctx, cfg.WorktreeRoot)
			return sample
		},
		Maintenance: &daemon.Maintenance{
			NodeHome: home, Binary: exe,
			ShimRoot: filepath.Join(home, "run"), Stopped: all.supervisor.CheckStopped,
			CleanTemp: all.supervisor.CleanTemp, CleanRunDir: all.supervisor.CleanRunDir,
			CleanWorktree: all.supervisor.Worktrees.Clean, TrimCaches: caches.Trim,
			CacheAges: caches.Ages, Leftovers: all.supervisor.Leftovers,
		},
		Reach: ReachHost,
		// The agent CLIs are the node's own copies, kept by version (issue #919); an Integration's tool is one pin.
		InstallTool: func(ctx context.Context, tool nodeproto.Tool) nodeproto.ToolState {
			if agentcli.Managed(tool.Name) {
				return clis.Install(ctx, tool)
			}

			return daemon.Installed(tool, agenttool.ToolInstaller{Home: home}.Install(ctx, tool))
		},
		// New Dispatches start the CLIs found last, without a restart; a worker that runs keeps its own (issue #919).
		FindRuntimes: func(ctx context.Context, tools []nodeproto.ToolState) []nodeproto.RuntimeInfo {
			found := FindRuntimes(ctx, home, tools)

			paths, managed := runtimePaths(found)
			acpRuntime.SetPaths(paths, managed)
			claudeRuntime.SetCLI(paths["claude"], managed["claude"])
			codexRuntime.SetCLI(paths["codex"], managed["codex"])

			return found
		},
		Terminal: terminals, Commands: commands, Agy: agyTurns, Checkpoints: all.supervisor.Worktrees,
		WorktreeDiff: all.supervisor.Worktrees,
		Device:       cfg.Device, KVM: CanUseKVM, Phone: phoneSays, WatchPhone: watchPhone, Takes: takes,
		TempIsolation: isolation.Hello(),
		MemoryLimit:   memory.Hello(), WorkerMemoryMax: ceiling.Apply, BootID: boot,
	}, db, all, logger)

	transcripts.Send = d.SendItems

	go transcripts.Forward(ctx)
	// The owner's command on one Dispatch's scope (issue #1705): only a request on the socket runs it, never the daemon.
	kill := func(ctx context.Context, id string, yes bool) (runner.ScopeKill, error) {
		return all.supervisor.KillScope(ctx, id, func(id string) bool { return d.Live(ctx, id) }, yes)
	}
	go serveCleanup(ctx, cleanupSocket(socketHome), d, kill, logger)

	// The node updates itself only where ending is a restart: under systemd
	// (INVOCATION_ID) on Linux or launchd (XPC_SERVICE_NAME) on macOS.
	updater := Updater{Exe: exe, Version: platform.Version}
	if !shouldAutoUpdate(cfg, updater, os.Getenv) {
		return d.Run(ctx)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	go func() {
		// An update waits for a terminal, and for the phone while a start is asked, or it is installed or
		// started: a restart would cut that short. A phone that runs is left running by the restart and taken
		// back after it.
		busy := func() bool {
			if terminals != nil && terminals.Count() > 0 {
				return true
			}

			return phone != nil && phone.Busy()
		}
		every := time.Duration(cfg.UpdateEveryMinutes) * time.Minute

		if err := updater.UpdateLoop(ctx, d, busy, every, logger); errors.Is(err, ErrUpdated) {
			cancel(ErrUpdated)
		}
	}()

	err = d.Run(ctx)
	if errors.Is(context.Cause(ctx), ErrUpdated) {
		return ErrUpdated
	}

	return err
}

func mirrorDuration(name, value string) (time.Duration, error) {
	if value == "" {
		return 0, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration, got %q", name, value)
	}
	return duration, nil
}

// Unit is a systemd user unit for the daemon. KillMode=process keeps workers
// alive when the daemon restarts (Omnara service_systemd.go; spike 1a).
func Unit(exe, home string) string {
	return fmt.Sprintf(`[Unit]
Description=Hypomnema node
After=network-online.target

[Service]
Type=exec
ExecStart=%s run --home %s
Restart=on-failure
RestartSec=3
KillMode=process
TimeoutStopSec=30s

[Install]
WantedBy=default.target
`, exe, home)
}

// LoadConfig reads the configuration from home.
func LoadConfig(home string) (Config, error) {
	raw, err := os.ReadFile(configPath(home))
	if err != nil {
		return Config{}, fmt.Errorf("reading the configuration (run `hypomnema-node init` first): %w", err)
	}

	cfg := Config{Disk: diskguard.DefaultPolicy()}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("decoding %s: %w", configPath(home), err)
	}

	if cfg.URL == "" || cfg.Token == "" || cfg.WorktreeRoot == "" {
		return Config{}, fmt.Errorf("%s needs url, token and worktree_root", configPath(home))
	}
	if err := cfg.Disk.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", configPath(home), err)
	}

	return cfg, nil
}

// FindRuntimes finds the agent CLIs and reads their versions. A CLI the node keeps a copy of runs that copy's
// current version, whatever an install of another said since (issue #919): the node never goes back to its PATH
// once it has one. Before that, a copy an older node installed under home's tools for the version the control
// plane names (issue #107), else the CLI on the PATH, so a node keeps its own CLI until a copy is there.
func FindRuntimes(ctx context.Context, home string, installed []nodeproto.ToolState) []nodeproto.RuntimeInfo {
	out := []nodeproto.RuntimeInfo{}

	for _, name := range knownRuntimes {
		// A copy of its own that is not whole leaves the CLI unavailable, never the PATH's (review of #1579, P2-1).
		if home != "" {
			if path, managed := agentcli.Current(home, name); managed {
				if path != "" {
					out = append(out, nodeproto.RuntimeInfo{
						Runtime: name, Path: path, Version: cliVersion(ctx, path), Managed: true,
					})
				}

				continue
			}
		}

		path, err := exec.LookPath(name)

		for _, t := range installed {
			if t.Name != name || home == "" {
				continue
			}

			for _, version := range []string{t.Version, t.Wanted} {
				if version == "" {
					continue
				}

				if info, statErr := os.Stat(agenttool.ToolPath(home, name, version)); statErr == nil && info.Mode().IsRegular() {
					path, err = agenttool.ToolPath(home, name, version), nil
				}
			}
		}

		if err != nil {
			continue
		}

		out = append(out, nodeproto.RuntimeInfo{Runtime: name, Path: path, Version: cliVersion(ctx, path)})
	}

	return out
}

// runtimePaths are the binaries of the CLIs found, and which of them are the node's own copies.
func runtimePaths(found []nodeproto.RuntimeInfo) (map[string]string, map[string]bool) {
	paths, managed := map[string]string{}, map[string]bool{}

	for _, r := range found {
		paths[r.Runtime], managed[r.Runtime] = r.Path, r.Managed
	}

	return paths, managed
}

func cliVersion(ctx context.Context, path string) string {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()

	var stdout bytes.Buffer

	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Stdout = &stdout

	if err := cmd.Run(); err != nil {
		return ""
	}

	line, _, _ := strings.Cut(strings.TrimSpace(stdout.String()), "\n")

	return strings.TrimSpace(line)
}

// Check says hello once with the configuration and prints what the control
// plane answered, to confirm an install.
func Check(ctx context.Context, home string, stdout io.Writer) error {
	cfg, err := LoadConfig(home)
	if err != nil {
		return err
	}

	db, err := statedb.Open(ctx, StatePath(home), time.Now)
	if err != nil {
		return err
	}
	defer db.Close() //nolint:errcheck // Closing at exit; nothing is left to report it to.

	runtimes := FindRuntimes(ctx, home, pinnedRuntimes())

	d := daemon.New(daemon.Config{
		URL: cfg.URL, Token: cfg.Token, WorktreeRoot: cfg.WorktreeRoot, Version: platform.Version, Runtimes: runtimes,
		System: DetectSystem(ctx, cfg.WorktreeRoot),
	}, db, nil, slog.New(slog.DiscardHandler))

	nodeID, err := d.Hello(ctx)
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stdout, "connected to %s as %s\n", cfg.URL, nodeID)

	for _, r := range runtimes {
		_, _ = fmt.Fprintf(stdout, "  %s %s (%s)\n", r.Runtime, r.Version, r.Path)
	}

	if len(runtimes) == 0 {
		_, _ = fmt.Fprintln(stdout, "  no CLI found on PATH: install claude or codex")
	}

	return nil
}

// pinnedRuntimes are the agent CLIs at the versions this release pins, as the tools the node may have installed
// already: at start the node finds them before the control plane names them again.
func pinnedRuntimes() []nodeproto.ToolState {
	out := make([]nodeproto.ToolState, 0, len(agenttool.Runtimes()))
	for _, d := range agenttool.Runtimes() {
		out = append(out, nodeproto.ToolState{Name: d.Name, Version: d.Version})
	}

	return out
}
