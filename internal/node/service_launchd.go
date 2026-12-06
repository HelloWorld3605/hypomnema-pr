package node

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode/utf8"
)

// macOS LaunchAgent support (issue #2154), after Omnara's launchd service
// manager (internal/omnarad/service_launchd.go:24-70,93-210,361), Buildkite's
// templates/launchd.plist, Gitea act_runner's examples/launchd/{README.md,
// com.gitea.runner.plist}, and OpenClaw's src/daemon/{launchd-current-service.ts,
// service-env.ts}.
//
// No build tag: CI has no macOS runner, so darwin service installation and
// plist rendering are unit-tested on Linux via serviceEnv injection.

const (
	launchdServiceLabel       = "com.hypomnema.node"
	launchdThrottleSeconds    = 3  // matches RestartSec=3 in Unit
	launchdExitTimeoutSeconds = 30 // matches TimeoutStopSec=30s in Unit
	serviceStopTimeout        = 35 * time.Second
)

// launchdPlistTemplate renders the per-user LaunchAgent plist (Omnara
// internal/omnarad/service_launchd.go:27-70). AbandonProcessGroup is
// intentionally omitted: shims start in their own session via Setsid
// (internal/node/shim/proc_unix.go:15), and issue #2154 adds it only if a live
// macOS test shows it is needed.
var launchdPlistTemplate = template.Must(
	template.New(launchdServiceLabel + ".plist").
		Funcs(template.FuncMap{"escapeXMLValue": escapeXMLValue}).
		Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>{{.Label | escapeXMLValue}}</string>
  <key>ProgramArguments</key>
  <array>
    <string>{{.BinaryPath | escapeXMLValue}}</string>
    <string>run</string>
    <string>--home</string>
    <string>{{.Home | escapeXMLValue}}</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>{{.UserHome | escapeXMLValue}}</string>
    <key>HYPOMNEMA_NODE_HOME</key>
    <string>{{.Home | escapeXMLValue}}</string>
    <key>PATH</key>
    <string>{{.Path | escapeXMLValue}}</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
    <key>Crashed</key>
    <true/>
  </dict>
  <key>ThrottleInterval</key>
  <integer>{{.ThrottleSeconds}}</integer>
  <key>ExitTimeOut</key>
  <integer>{{.ExitTimeoutSeconds}}</integer>
  <key>StandardOutPath</key>
  <string>{{.LogPath | escapeXMLValue}}</string>
  <key>StandardErrorPath</key>
  <string>{{.LogPath | escapeXMLValue}}</string>
  <key>WorkingDirectory</key>
  <string>{{.UserHome | escapeXMLValue}}</string>
</dict>
</plist>
`),
)

type launchdPlistData struct {
	Label              string
	BinaryPath         string
	Home               string
	UserHome           string
	Path               string
	ThrottleSeconds    int
	ExitTimeoutSeconds int
	LogPath            string
}

type launchdServiceState struct {
	definitionPath string
	registered     bool
	running        bool
	pid            int
}

type serviceCmdResult struct {
	stdout string
	stderr string
	err    error
}

type serviceEnv struct {
	goos          string
	lookPath      func(string) (string, error)
	runCmd        func(ctx context.Context, timeout time.Duration, name string, args ...string) serviceCmdResult
	userConfigDir func() (string, error)
	userHomeDir   func() (string, error)
	uid           func() int
	getenv        func(string) string
	processAlive  func(int) bool
}

func defaultServiceEnv() serviceEnv {
	return serviceEnv{
		goos:          runtime.GOOS,
		lookPath:      exec.LookPath,
		runCmd:        runServiceCmd,
		userConfigDir: os.UserConfigDir,
		userHomeDir:   os.UserHomeDir,
		uid:           os.Geteuid,
		getenv:        os.Getenv,
		processAlive:  processAlive,
	}
}

func runServiceCmd(ctx context.Context, timeout time.Duration, name string, args ...string) serviceCmdResult {
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(cmdCtx, name, args...) //nolint:gosec // fixed service-manager commands
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
		err = context.DeadlineExceeded
	}

	return serviceCmdResult{stdout: stdout.String(), stderr: stderr.String(), err: err}
}

func serviceCmdError(name string, args []string, result serviceCmdResult) error {
	detail := strings.TrimSpace(result.stderr)
	if detail == "" {
		detail = strings.TrimSpace(result.stdout)
	}
	if len(detail) > 4096 {
		detail = detail[:4096]
	}

	cmdStr := strings.Join(append([]string{filepath.Base(name)}, args...), " ")
	if errors.Is(result.err, context.DeadlineExceeded) {
		return fmt.Errorf("%s timed out", cmdStr)
	}
	if detail != "" {
		return fmt.Errorf("%s failed: %w: %s", cmdStr, result.err, detail)
	}

	return fmt.Errorf("%s failed: %w", cmdStr, result.err)
}

func launchdLogPath(home string) string {
	return path.Join(filepath.ToSlash(home), "logs", "node.log")
}

// LaunchdPlist renders the macOS LaunchAgent plist for the node (Omnara
// internal/omnarad/service_launchd.go:27-70,328-359).
func LaunchdPlist(exe, home, userHome, pathEnv string) (string, error) {
	logPath := launchdLogPath(home)

	for _, kv := range []struct{ name, value string }{
		{"binary path", exe},
		{"HYPOMNEMA_NODE_HOME", home},
		{"HOME", userHome},
		{"PATH", pathEnv},
		{"log path", logPath},
	} {
		if err := validateServiceValue(kv.name, kv.value); err != nil {
			return "", err
		}
	}

	var buf bytes.Buffer
	if err := launchdPlistTemplate.Execute(&buf, launchdPlistData{
		Label:              launchdServiceLabel,
		BinaryPath:         exe,
		Home:               home,
		UserHome:           userHome,
		Path:               pathEnv,
		ThrottleSeconds:    launchdThrottleSeconds,
		ExitTimeoutSeconds: launchdExitTimeoutSeconds,
		LogPath:            logPath,
	}); err != nil {
		return "", fmt.Errorf("render launchd plist: %w", err)
	}

	return buf.String(), nil
}

// Service renders the service definition for goos: a launchd LaunchAgent plist
// on darwin, and a systemd user unit elsewhere (including linux).
func Service(goos, exe, home string) (string, error) {
	var userHome string
	if goos == "darwin" {
		var err error
		userHome, err = os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("finding the user's home directory: %w", err)
		}
	}

	return serviceDefinition(goos, exe, home, userHome, os.Getenv("PATH"))
}

func serviceDefinition(goos, exe, home, userHome, rawPath string) (string, error) {
	if goos == "darwin" {
		return LaunchdPlist(exe, home, userHome, captureLaunchdPath(rawPath))
	}

	return Unit(exe, home), nil
}

// captureLaunchdPath builds the PATH written into the LaunchAgent plist's
// EnvironmentVariables. Launchd does not load shell profiles, so the installing
// user's absolute PATH entries are preserved in order, deduplicated, and
// followed by Homebrew and standard macOS system directories (OpenClaw
// src/daemon/service-env.ts:115-125,213; Gitea act_runner
// examples/launchd/com.gitea.runner.plist:17). Values are XML-escaped when
// rendered into the plist rather than shell-quoted, because launchd passes
// EnvironmentVariables directly to execve.
func captureLaunchdPath(rawPath string) string {
	defaults := []string{
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
		"/usr/sbin",
		"/sbin",
	}

	seen := make(map[string]struct{}, len(defaults))
	out := make([]string, 0, len(defaults))

	add := func(entry string) {
		if entry == "" || !strings.HasPrefix(entry, "/") {
			return
		}
		cleaned := path.Clean(entry)
		if _, ok := seen[cleaned]; ok {
			return
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}

	for entry := range strings.SplitSeq(rawPath, ":") {
		add(entry)
	}
	for _, entry := range defaults {
		add(entry)
	}

	return strings.Join(out, ":")
}

// managedByService reports whether a service manager that restarts the node on
// non-zero exit runs this process: systemd (INVOCATION_ID) on Linux, or launchd
// (XPC_SERVICE_NAME equal to the LaunchAgent label, as OpenClaw checks in
// src/daemon/launchd-current-service.ts:22-25) on macOS. Matching the exact
// label avoids false positives in interactive macOS terminals, where launchd
// sets XPC_SERVICE_NAME to "0" or the terminal's bundle identifier.
func managedByService(getenv func(string) string) bool {
	if getenv("INVOCATION_ID") != "" {
		return true
	}

	return getenv("XPC_SERVICE_NAME") == launchdServiceLabel
}

func shouldAutoUpdate(cfg Config, u Updater, getenv func(string) string) bool {
	return !cfg.DisableAutoUpdate && u.CanUpdate() && managedByService(getenv)
}

// manualRunCommand formats the by-hand `run --home` command for POSIX sh,
// quoting paths that contain spaces or shell metacharacters (issue #2166).
func manualRunCommand(exe, home string) string {
	return shellQuote(exe) + " run --home " + shellQuote(home)
}

// shellQuote quotes s for POSIX sh when empty or containing characters outside
// the unquoted safe set (matching Python's shlex.quote).
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}

	safe := true
	for i := range len(s) {
		c := s[i]
		isSafe := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '@' || c == '%' || c == '+' || c == '=' || c == ':' || c == ',' ||
			c == '.' || c == '/' || c == '-'
		if !isSafe {
			safe = false

			break
		}
	}
	if safe {
		return s
	}

	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// startLaunchdService installs or reconciles the per-user LaunchAgent plist on
// macOS (Omnara internal/omnarad/service_launchd.go:97-217,361-438).
func startLaunchdService(ctx context.Context, env serviceEnv, exe, home string, stdout io.Writer) error {
	launchctl, err := env.lookPath("launchctl")
	if errors.Is(err, exec.ErrNotFound) {
		_, _ = fmt.Fprintf(stdout, "no launchd here: run the node with `%s`\n", manualRunCommand(exe, home))

		return nil
	}
	if err != nil {
		return fmt.Errorf("finding launchctl: %w", err)
	}

	domain := "gui/" + strconv.Itoa(env.uid())
	probe := env.runCmd(ctx, serviceTimeout, launchctl, "print", domain)
	if probe.err != nil {
		if launchdUnavailable(probe) {
			_, _ = fmt.Fprintf(stdout, "no launchd GUI domain (%s): run the node with `%s`\n",
				domain, manualRunCommand(exe, home))

			return nil
		}

		return serviceCmdError(launchctl, []string{"print", domain}, probe)
	}

	userHome, err := env.userHomeDir()
	if err != nil {
		return fmt.Errorf("finding the user's home directory: %w", err)
	}

	plistDir := filepath.Join(userHome, "Library", "LaunchAgents")
	if err := os.MkdirAll(plistDir, 0o755); err != nil { //nolint:gosec // LaunchAgents directory holds no secret
		return fmt.Errorf("making %s: %w", plistDir, err)
	}

	logPath := filepath.Join(home, "logs", "node.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return fmt.Errorf("making %s: %w", filepath.Dir(logPath), err)
	}

	plistStr, err := LaunchdPlist(exe, home, userHome, captureLaunchdPath(env.getenv("PATH")))
	if err != nil {
		return err
	}
	plist := []byte(plistStr)

	plistPath := filepath.Join(plistDir, launchdServiceLabel+".plist")
	existing, err := os.ReadFile(plistPath) //nolint:gosec // LaunchAgent plist path derived from user home
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading %s: %w", plistPath, err)
	}

	plistChanged := !exists || !bytes.Equal(existing, plist)
	if plistChanged {
		if err := validateLaunchdPlist(ctx, env, plistDir, plist); err != nil {
			return err
		}
	}

	serviceTarget := domain + "/" + launchdServiceLabel
	state, err := inspectLaunchdService(ctx, env, launchctl, serviceTarget)
	if err != nil {
		return err
	}

	if plistChanged && state.registered {
		bootoutArgs := []string{"bootout", serviceTarget}
		result := env.runCmd(ctx, serviceStopTimeout, launchctl, bootoutArgs...)
		if result.err != nil {
			state, err = inspectLaunchdService(ctx, env, launchctl, serviceTarget)
			if err != nil || state.registered {
				return serviceCmdError(launchctl, bootoutArgs, result)
			}
		}
		state = launchdServiceState{}
	}

	if plistChanged {
		if err := writePlistAtomic(plistPath, plist); err != nil {
			return err
		}
	}

	if !state.registered {
		bootstrapArgs := []string{"bootstrap", domain, plistPath}
		result := env.runCmd(ctx, serviceTimeout, launchctl, bootstrapArgs...)
		if result.err != nil {
			state, err = inspectLaunchdService(ctx, env, launchctl, serviceTarget)
			if err != nil || !state.registered {
				return serviceCmdError(launchctl, bootstrapArgs, result)
			}
		}
	}

	state, err = inspectLaunchdService(ctx, env, launchctl, serviceTarget)
	if err != nil {
		return err
	}

	if plistChanged || !state.running || state.pid <= 0 {
		kickstartArgs := []string{"kickstart", "-p", serviceTarget}
		result := env.runCmd(ctx, serviceTimeout, launchctl, kickstartArgs...)
		if result.err != nil {
			state, err = inspectLaunchdService(ctx, env, launchctl, serviceTarget)
			if err != nil || !launchdServiceReady(env, state) {
				return serviceCmdError(launchctl, kickstartArgs, result)
			}
		}
	}

	state, err = inspectLaunchdService(ctx, env, launchctl, serviceTarget)
	if err != nil {
		return err
	}
	if !launchdServiceReady(env, state) {
		return fmt.Errorf("launchd service %s is not running: registered=%t running=%t pid=%d",
			launchdServiceLabel, state.registered, state.running, state.pid)
	}

	_, _ = fmt.Fprintf(stdout, "service %s started (%s; log: %s)\n", launchdServiceLabel, plistPath, logPath)
	// Two macOS LaunchAgent limits (Gitea act_runner examples/launchd/README.md:27-29,34-40).
	_, _ = fmt.Fprintln(stdout, "note: on macOS a LaunchAgent runs only while its user is logged in "+
		"(automatic login after a reboot is blocked while FileVault is on)")
	_, _ = fmt.Fprintln(stdout, "note: macOS local network privacy may block a LaunchAgent from "+
		"hosts on the local network")

	return nil
}

// validateLaunchdPlist checks the rendered plist with `plutil -lint` before
// writing it (Omnara internal/omnarad/service_launchd.go:361-389).
func validateLaunchdPlist(ctx context.Context, env serviceEnv, dir string, body []byte) error {
	plutil, err := env.lookPath("plutil")
	if err != nil {
		return fmt.Errorf("plutil is required to validate the launchd plist: %w", err)
	}

	tmp, err := os.CreateTemp(dir, "."+launchdServiceLabel+".plist.validate-*")
	if err != nil {
		return fmt.Errorf("creating temporary launchd plist: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("chmod temporary launchd plist: %w", err)
	}
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("writing temporary launchd plist: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temporary launchd plist: %w", err)
	}

	args := []string{"-lint", tmpPath}
	result := env.runCmd(ctx, serviceTimeout, plutil, args...)
	if result.err != nil {
		return serviceCmdError(plutil, args, result)
	}

	return nil
}

func writePlistAtomic(plistPath string, body []byte) error {
	dir := filepath.Dir(plistPath)
	tmp, err := os.CreateTemp(dir, "."+launchdServiceLabel+".plist.tmp-*")
	if err != nil {
		return fmt.Errorf("creating temporary plist: %w", err)
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("chmod %s: %w", plistPath, err)
	}
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()

		return fmt.Errorf("writing %s: %w", plistPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", plistPath, err)
	}
	if err := os.Rename(tmpPath, plistPath); err != nil {
		return fmt.Errorf("installing %s: %w", plistPath, err)
	}
	renamed = true

	return nil
}

func inspectLaunchdService(
	ctx context.Context, env serviceEnv, launchctl, serviceTarget string,
) (launchdServiceState, error) {
	args := []string{"print", serviceTarget}
	result := env.runCmd(ctx, serviceTimeout, launchctl, args...)
	if result.err != nil {
		if launchdServiceMissing(result) {
			return launchdServiceState{}, nil
		}

		return launchdServiceState{}, serviceCmdError(launchctl, args, result)
	}

	state := launchdServiceState{registered: true}
	for line := range strings.SplitSeq(result.stdout, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " = ")
		if !ok {
			continue
		}
		switch key {
		case "path":
			state.definitionPath = value
		case "state":
			state.running = value == "running"
		case "pid":
			state.pid = parsePositivePID(value)
		}
	}

	return state, nil
}

func launchdServiceReady(env serviceEnv, state launchdServiceState) bool {
	if !state.registered || state.pid <= 0 {
		return false
	}

	return env.processAlive(state.pid)
}

func launchdUnavailable(result serviceCmdResult) bool {
	text := strings.ToLower(result.stderr + "\n" + result.stdout)

	return strings.Contains(text, "could not find domain") ||
		strings.Contains(text, "domain does not exist") ||
		strings.Contains(text, "no such process")
}

func launchdServiceMissing(result serviceCmdResult) bool {
	text := strings.ToLower(result.stderr + "\n" + result.stdout)

	return strings.Contains(text, "could not find service") ||
		strings.Contains(text, "service not found") ||
		strings.Contains(text, "no such process")
}

func parsePositivePID(raw string) int {
	pid, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || pid <= 0 {
		return 0
	}

	return pid
}

func escapeXMLValue(value string) string {
	var escaped bytes.Buffer
	_ = xml.EscapeText(&escaped, []byte(value))

	return escaped.String()
}

func validateServiceValue(name, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", name)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s must be valid UTF-8", name)
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s contains control characters", name)
		}
	}

	return nil
}
