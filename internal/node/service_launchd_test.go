package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: rendering the macOS LaunchAgent plist produces all required launchd
// keys, omits AbandonProcessGroup, and XML-escapes special characters in paths.
func TestLaunchdPlistRenderingAndXMLEscaping(t *testing.T) {
	t.Parallel()

	exe := "/Users/example/bin & tools/hypomnema-node"
	home := "/Users/example/.hypomnema-node<dev>"
	userHome := "/Users/example/home&dir"
	pathEnv := "/Users/example/a&b:/opt/homebrew/bin:/usr/bin"

	plist, err := LaunchdPlist(exe, home, userHome, pathEnv)
	require.NoError(t, err)

	for _, want := range []string{
		"<key>Label</key>\n  <string>com.hypomnema.node</string>",
		"<key>ProgramArguments</key>",
		"<string>/Users/example/bin &amp; tools/hypomnema-node</string>",
		"<string>run</string>",
		"<string>--home</string>",
		"<string>/Users/example/.hypomnema-node&lt;dev&gt;</string>",
		"<key>EnvironmentVariables</key>",
		"<key>HOME</key>\n    <string>/Users/example/home&amp;dir</string>",
		"<key>HYPOMNEMA_NODE_HOME</key>\n    <string>/Users/example/.hypomnema-node&lt;dev&gt;</string>",
		"<key>PATH</key>\n    <string>/Users/example/a&amp;b:/opt/homebrew/bin:/usr/bin</string>",
		"<key>RunAtLoad</key>\n  <true/>",
		"<key>KeepAlive</key>",
		"<key>SuccessfulExit</key>\n    <false/>",
		"<key>Crashed</key>\n    <true/>",
		"<key>ThrottleInterval</key>\n  <integer>3</integer>",
		"<key>ExitTimeOut</key>\n  <integer>30</integer>",
		"<key>StandardOutPath</key>\n  <string>/Users/example/.hypomnema-node&lt;dev&gt;/logs/node.log</string>",
		"<key>StandardErrorPath</key>\n  <string>/Users/example/.hypomnema-node&lt;dev&gt;/logs/node.log</string>",
		"<key>WorkingDirectory</key>\n  <string>/Users/example/home&amp;dir</string>",
	} {
		assert.Contains(t, plist, want)
	}

	assert.NotContains(t, plist, "AbandonProcessGroup")
	assert.NotContains(t, plist, "bin & tools")
	assert.NotContains(t, plist, "<dev>")
}

// fakeLaunchd simulates launchctl and plutil in memory for darwin startService tests.
type fakeLaunchd struct {
	noLaunchctl  bool
	noDomain     bool
	plutilErr    error
	registered   bool
	running      bool
	pid          int
	commands     []string
	bootstrapped string
}

func (f *fakeLaunchd) env(userHome, rawPath string) serviceEnv {
	return serviceEnv{
		goos: "darwin",
		lookPath: func(name string) (string, error) {
			switch name {
			case "launchctl":
				if f.noLaunchctl {
					return "", exec.ErrNotFound
				}
				return "/bin/launchctl", nil
			case "plutil":
				return "/usr/bin/plutil", nil
			default:
				return "", exec.ErrNotFound
			}
		},
		runCmd: func(_ context.Context, _ time.Duration, name string, args ...string) serviceCmdResult {
			f.commands = append(f.commands, filepath.Base(name)+" "+strings.Join(args, " "))
			switch filepath.Base(name) {
			case "plutil":
				if f.plutilErr != nil {
					return serviceCmdResult{stderr: "invalid plist", err: f.plutilErr}
				}
				return serviceCmdResult{}
			case "launchctl":
				return f.runLaunchctl(args)
			default:
				return serviceCmdResult{err: fmt.Errorf("unexpected command %s", name)}
			}
		},
		userHomeDir: func() (string, error) { return userHome, nil },
		uid:         func() int { return 501 },
		getenv: func(k string) string {
			if k == "PATH" {
				return rawPath
			}
			return ""
		},
		processAlive: func(pid int) bool { return pid > 0 && pid == f.pid },
	}
}

func (f *fakeLaunchd) runLaunchctl(args []string) serviceCmdResult {
	if len(args) == 0 {
		return serviceCmdResult{err: errors.New("missing args")}
	}
	switch args[0] {
	case "print":
		if len(args) == 2 && args[1] == "gui/501" {
			if f.noDomain {
				return serviceCmdResult{stderr: "Could not find domain for", err: errors.New("exit 113")}
			}
			return serviceCmdResult{stdout: "gui/501 = {\n}\n"}
		}
		if len(args) == 2 && args[1] == "gui/501/"+launchdServiceLabel {
			if !f.registered {
				return serviceCmdResult{stderr: "Could not find service", err: errors.New("exit 113")}
			}
			if !f.running {
				return serviceCmdResult{stdout: "state = waiting\n"}
			}
			return serviceCmdResult{stdout: fmt.Sprintf("state = running\npid = %d\n", f.pid)}
		}
	case "bootout":
		f.registered = false
		f.running = false
		f.pid = 0
		return serviceCmdResult{}
	case "bootstrap":
		f.registered = true
		if len(args) >= 3 {
			f.bootstrapped = args[2]
		}
		return serviceCmdResult{}
	case "kickstart":
		f.registered = true
		f.running = true
		f.pid = 4242
		return serviceCmdResult{stdout: "4242\n"}
	}
	return serviceCmdResult{err: fmt.Errorf("unexpected launchctl args: %v", args)}
}

// Scenario: installing on macOS reconciles the LaunchAgent plist: first install
// validates, writes, bootstraps, and kickstarts; an unchanged plist leaves a
// running service alone (no bootout); a changed plist boots out and bootstraps
// again; missing launchctl or gui/<uid> falls back to the by-hand message; and
// a failing plutil -lint prevents writing the plist.
func TestStartServiceDarwinLaunchdBranches(t *testing.T) {
	t.Parallel()

	t.Run("first install, unchanged no-op, and changed bootout+bootstrap", func(t *testing.T) {
		t.Parallel()

		userHome := t.TempDir()
		nodeHome := filepath.Join(userHome, ".hypomnema-node")
		exe := filepath.Join(nodeHome, "bin", "hypomnema-node")
		plistPath := filepath.Join(userHome, "Library", "LaunchAgents", launchdServiceLabel+".plist")

		fake := &fakeLaunchd{}
		var out bytes.Buffer
		err := startServiceWithEnv(t.Context(), fake.env(userHome, "/Users/example/.local/bin:/usr/bin"),
			exe, nodeHome, &out)
		require.NoError(t, err)

		assert.FileExists(t, plistPath)
		assert.Equal(t, plistPath, fake.bootstrapped)
		assert.Contains(t, fake.commands, "launchctl bootstrap gui/501 "+plistPath)
		assert.Contains(t, fake.commands, "launchctl kickstart -p gui/501/"+launchdServiceLabel)
		for _, cmd := range fake.commands {
			assert.False(t, strings.HasPrefix(cmd, "launchctl bootout"), "first install must not bootout: %s", cmd)
		}
		assert.Contains(t, out.String(), "logged in")
		assert.Contains(t, out.String(), "FileVault")
		assert.Contains(t, out.String(), "local network")

		// Unchanged plist while running: no bootout, no bootstrap, no kickstart, no plutil.
		fake.commands = nil
		out.Reset()
		err = startServiceWithEnv(t.Context(), fake.env(userHome, "/Users/example/.local/bin:/usr/bin"),
			exe, nodeHome, &out)
		require.NoError(t, err)
		for _, cmd := range fake.commands {
			assert.False(t, strings.HasPrefix(cmd, "launchctl bootout"), "unchanged must not bootout: %s", cmd)
			assert.False(t, strings.HasPrefix(cmd, "launchctl bootstrap"), "unchanged must not bootstrap: %s", cmd)
			assert.False(t, strings.HasPrefix(cmd, "launchctl kickstart"), "unchanged must not kickstart: %s", cmd)
			assert.False(t, strings.HasPrefix(cmd, "plutil"), "unchanged must not lint: %s", cmd)
		}

		// Changed plist (e.g. different PATH): bootout + bootstrap + kickstart.
		fake.commands = nil
		out.Reset()
		err = startServiceWithEnv(t.Context(), fake.env(userHome, "/Users/example/new-bin:/usr/bin"),
			exe, nodeHome, &out)
		require.NoError(t, err)
		assert.Contains(t, fake.commands, "launchctl bootout gui/501/"+launchdServiceLabel)
		assert.Contains(t, fake.commands, "launchctl bootstrap gui/501 "+plistPath)
		assert.Contains(t, fake.commands, "launchctl kickstart -p gui/501/"+launchdServiceLabel)
	})

	t.Run("missing launchctl prints by-hand message", func(t *testing.T) {
		t.Parallel()

		userHome := t.TempDir()
		nodeHome := filepath.Join(userHome, ".hypomnema-node")
		exe := filepath.Join(nodeHome, "bin", "hypomnema-node")

		fake := &fakeLaunchd{noLaunchctl: true}
		var out bytes.Buffer
		err := startServiceWithEnv(t.Context(), fake.env(userHome, "/usr/bin"), exe, nodeHome, &out)
		require.NoError(t, err)
		assert.Contains(t, out.String(), manualRunCommand(exe, nodeHome))
		assert.Contains(t, out.String(), "launchd")
	})

	t.Run("missing gui domain prints by-hand message", func(t *testing.T) {
		t.Parallel()

		userHome := t.TempDir()
		nodeHome := filepath.Join(userHome, ".hypomnema-node")
		exe := filepath.Join(nodeHome, "bin", "hypomnema-node")

		fake := &fakeLaunchd{noDomain: true}
		var out bytes.Buffer
		err := startServiceWithEnv(t.Context(), fake.env(userHome, "/usr/bin"), exe, nodeHome, &out)
		require.NoError(t, err)
		assert.Contains(t, out.String(), manualRunCommand(exe, nodeHome))
		assert.Contains(t, out.String(), "gui/501")
	})

	t.Run("fallback quotes paths with spaces for sh", func(t *testing.T) {
		t.Parallel()

		userHome := filepath.Join(t.TempDir(), "user with spaces")
		nodeHome := filepath.Join(userHome, ".hypomnema-node")
		exe := filepath.Join(nodeHome, "bin", "hypomnema-node")

		for name, fake := range map[string]*fakeLaunchd{
			"missing launchctl":  {noLaunchctl: true},
			"missing gui domain": {noDomain: true},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				var out bytes.Buffer
				err := startServiceWithEnv(t.Context(), fake.env(userHome, "/usr/bin"), exe, nodeHome, &out)
				require.NoError(t, err)
				assert.Contains(t, out.String(), "'"+exe+"' run --home '"+nodeHome+"'")
			})
		}
	})

	t.Run("plutil lint failure writes nothing", func(t *testing.T) {
		t.Parallel()

		userHome := t.TempDir()
		nodeHome := filepath.Join(userHome, ".hypomnema-node")
		exe := filepath.Join(nodeHome, "bin", "hypomnema-node")
		plistPath := filepath.Join(userHome, "Library", "LaunchAgents", launchdServiceLabel+".plist")

		fake := &fakeLaunchd{plutilErr: errors.New("exit 1")}
		var out bytes.Buffer
		err := startServiceWithEnv(t.Context(), fake.env(userHome, "/usr/bin"), exe, nodeHome, &out)
		require.Error(t, err)
		assert.NoFileExists(t, plistPath)
	})
}

// Scenario: Linux systemd service installation remains unchanged.
func TestStartServiceLinuxSystemdUnchanged(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	nodeHome := filepath.Join(t.TempDir(), ".hypomnema-node")
	exe := filepath.Join(nodeHome, "bin", "hypomnema-node")

	var ran []string
	env := serviceEnv{
		goos: "linux",
		lookPath: func(name string) (string, error) {
			if name == "systemctl" {
				return "/usr/bin/systemctl", nil
			}
			return "", exec.ErrNotFound
		},
		runCmd: func(_ context.Context, _ time.Duration, name string, args ...string) serviceCmdResult {
			ran = append(ran, filepath.Base(name)+" "+strings.Join(args, " "))
			return serviceCmdResult{}
		},
		userConfigDir: func() (string, error) { return configDir, nil },
		getenv:        func(string) string { return "" },
	}

	var out bytes.Buffer
	require.NoError(t, startServiceWithEnv(t.Context(), env, exe, nodeHome, &out))

	unitPath := filepath.Join(configDir, "systemd", "user", unitName)
	raw, err := os.ReadFile(unitPath) //nolint:gosec // test temp file
	require.NoError(t, err)
	assert.Equal(t, Unit(exe, nodeHome), string(raw))
	assert.Equal(t, []string{
		"systemctl --user daemon-reload",
		"systemctl --user enable " + unitName,
		"systemctl --user restart " + unitName,
	}, ran)
	assert.Contains(t, out.String(), "service "+unitName+" started")
}

// Scenario: the self-update gate accepts systemd (INVOCATION_ID) and launchd
// (XPC_SERVICE_NAME matching the LaunchAgent label), and refuses interactive
// runs or disabled auto-update.
func TestSelfUpdateGateAcceptsSystemdAndLaunchd(t *testing.T) {
	t.Parallel()

	rel := Updater{Version: "v0.9.177"}
	dev := Updater{Version: "dev"}
	envOf := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	assert.True(t, shouldAutoUpdate(Config{}, rel, envOf(map[string]string{"INVOCATION_ID": "abc123"})),
		"systemd must be accepted")
	assert.True(t, shouldAutoUpdate(Config{}, rel, envOf(map[string]string{"XPC_SERVICE_NAME": launchdServiceLabel})),
		"launchd with our label must be accepted")
	assert.False(t, shouldAutoUpdate(Config{}, rel, envOf(map[string]string{})),
		"neither manager must not update")
	assert.False(t, shouldAutoUpdate(Config{}, rel, envOf(map[string]string{"XPC_SERVICE_NAME": "0"})),
		"macOS interactive terminal XPC_SERVICE_NAME=0 must not update")
	assert.False(t, shouldAutoUpdate(Config{}, rel, envOf(map[string]string{
		"XPC_SERVICE_NAME": "application.com.apple.Terminal.1234",
	})), "other launchd job must not update")
	assert.False(t, shouldAutoUpdate(Config{DisableAutoUpdate: true}, rel,
		envOf(map[string]string{"XPC_SERVICE_NAME": launchdServiceLabel})),
		"disabled auto-update must not update")
	assert.False(t, shouldAutoUpdate(Config{}, dev,
		envOf(map[string]string{"XPC_SERVICE_NAME": launchdServiceLabel})),
		"non-release version must not update")
}

// Scenario: install-time PATH capture preserves user PATH order, deduplicates
// repeated entries, skips empty/relative entries, and ensures Homebrew and
// standard macOS directories are present.
func TestCaptureLaunchdPathDeduplicatesAndAddsHomebrew(t *testing.T) {
	t.Parallel()

	raw := "/Users/example/.local/bin:/usr/bin:/Users/example/.local/bin::relative/bin:/opt/homebrew/bin/"
	got := captureLaunchdPath(raw)
	parts := strings.Split(got, ":")

	assert.Equal(t, []string{
		"/Users/example/.local/bin",
		"/usr/bin",
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/bin",
		"/usr/sbin",
		"/sbin",
	}, parts)

	empty := captureLaunchdPath("")
	assert.Equal(t, "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", empty)
}

// Scenario: serviceDefinition prints a launchd plist on darwin and a systemd
// unit on linux.
func TestServiceDefinitionByOS(t *testing.T) {
	t.Parallel()

	exe := "/Users/example/.hypomnema-node/bin/hypomnema-node"
	home := "/Users/example/.hypomnema-node"
	userHome := "/Users/example"

	darwinOut, err := serviceDefinition("darwin", exe, home, userHome, "/Users/example/.local/bin")
	require.NoError(t, err)
	assert.Contains(t, darwinOut, "<!DOCTYPE plist")
	assert.Contains(t, darwinOut, "<string>com.hypomnema.node</string>")

	linuxOut, err := serviceDefinition("linux", exe, home, userHome, "/Users/example/.local/bin")
	require.NoError(t, err)
	assert.Equal(t, Unit(exe, home), linuxOut)
}

func TestShellQuote(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: "''"},
		{
			name: "safe path",
			in:   "/Users/alice/.hypomnema-node/bin/hypomnema-node",
			want: "/Users/alice/.hypomnema-node/bin/hypomnema-node",
		},
		{name: "spaces", in: "/Users/alice/My Home/.hypomnema-node", want: "'/Users/alice/My Home/.hypomnema-node'"},
		{name: "single quote", in: "/Users/o'hara/node", want: `'/Users/o'\''hara/node'`},
		{name: "shell metachar", in: "/tmp/$HOME/node;id", want: "'/tmp/$HOME/node;id'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, shellQuote(tc.in))
		})
	}
}
