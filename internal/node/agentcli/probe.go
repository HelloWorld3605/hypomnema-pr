package agentcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	// versionTimeout bounds `--version` (Orca's VALIDATE_TIMEOUT_MS).
	versionTimeout = time.Minute
	// handshakeTimeout bounds ACP's initialize (OpenMausBot's HANDSHAKE_TIMEOUT_MS).
	handshakeTimeout = 30 * time.Second
	maxProbeOutput   = 1 << 20
)

// probe checks a release can start here, without an account and without a model: its --version names the version,
// and omp and opencode answer ACP's initialize with a protocol version (Orca's requireRuntimeAnswersVersion,
// OpenMausBot's acpHandshake). It runs in a folder of its own with a clean environment, so what it writes is
// removed after it and no secret of the node's reaches it. A reason never carries what the CLI printed on its
// standard error, which may hold one.
func probe(ctx context.Context, name, version, cmd string) error {
	dir, err := os.MkdirTemp("", "hypomnema-cli-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // the check's own folder

	env := probeEnv(dir)

	if err := checkVersion(ctx, name, version, cmd, dir, env); err != nil {
		return err
	}

	if kinds[name].acp {
		return handshake(ctx, name, version, cmd, dir, env)
	}

	return nil
}

// probeEnv is a CLI's environment for its check: the node's PATH, and every folder it may write in dir; its own
// updater off, as for a worker that runs a managed copy.
func probeEnv(dir string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "PI_NO_PTY=1", "DISABLE_AUTOUPDATER=1",
		"OPENCODE_DISABLE_AUTOUPDATE=true", "OPENCODE_DISABLE_MODELS_FETCH=1",
		// agy's updater off, as Orca launches it (antigravity-usage-command.ts, ANTIGRAVITY_PROBE_ENV).
		"AGY_CLI_DISABLE_AUTO_UPDATE=true"}

	for variable, sub := range map[string]string{
		"HOME": "home", "TMPDIR": "tmp", "XDG_CONFIG_HOME": "config", "XDG_DATA_HOME": "data",
		"XDG_STATE_HOME": "state", "XDG_CACHE_HOME": "cache", "PI_CODING_AGENT_DIR": "omp", "CODEX_HOME": "codex",
		"CLAUDE_CONFIG_DIR": "claude",
	} {
		folder := filepath.Join(dir, sub)
		_ = os.MkdirAll(folder, 0o700)
		env = append(env, variable+"="+folder)
	}

	return env
}

func checkVersion(ctx context.Context, name, version, cmd, dir string, env []string) error {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()

	var stdout bytes.Buffer

	run := func() error {
		c := exec.CommandContext(ctx, cmd, "--version")
		c.Dir, c.Env, c.Stdout, c.WaitDelay = dir, env, &limitedWriter{w: &stdout, left: maxProbeOutput}, time.Second
		detach(c)

		return c.Run()
	}

	err := startRetrying(run)

	var exit *exec.ExitError

	switch {
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%s %s did not answer --version within %s", name, version, versionTimeout)
	case errors.As(err, &exit):
		// It ran and refused: that recurs.
		return &finalError{fmt.Errorf("%s %s exited with %s on --version", name, version, exit.ProcessState)}
	case err != nil:
		return fmt.Errorf("%s %s could not start: %w", name, version, err)
	}

	if !answers(stdout.String(), version) {
		return &finalError{fmt.Errorf("%s answered --version with %q, not %s", name, printable(stdout.String()),
			version)}
	}

	return nil
}

// answers says the first line of a --version names the version as a word of its own: "2.1.332 (Claude Code)",
// "codex-cli 0.172.0", "omp/18.18.6", "opencode v2.2.7".
func answers(out, version string) bool {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")

	for _, word := range strings.FieldsFunc(line, func(r rune) bool { return unicode.IsSpace(r) || r == '/' }) {
		if strings.TrimPrefix(word, "v") == version {
			return true
		}
	}

	return false
}

// printable is the first line of what a CLI answered, short and without control characters, for a reason.
func printable(out string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	line = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}

		return -1
	}, line)

	if len(line) > 80 {
		line = line[:80] + "…"
	}

	return line
}

// handshake starts the CLI in ACP mode and asks initialize, with no file or terminal of the client's, as a worker's
// turn does; nothing else is opened: no session, no prompt (OpenMausBot's acpHandshake).
func handshake(ctx context.Context, name, version, cmd, dir string, env []string) error {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	var (
		c      *exec.Cmd
		stdin  io.WriteCloser
		stdout io.ReadCloser
	)

	start := func() error {
		c = exec.CommandContext(ctx, cmd, "acp")
		c.Dir, c.Env, c.WaitDelay = dir, env, time.Second
		detach(c)

		var err error
		if stdin, err = c.StdinPipe(); err != nil {
			return err
		}

		if stdout, err = c.StdoutPipe(); err != nil {
			return err
		}

		return c.Start()
	}

	if err := startRetrying(start); err != nil {
		return fmt.Errorf("%s %s could not start: %w", name, version, err)
	}

	defer func() {
		_ = stdin.Close()
		kill(c)
		_ = c.Wait()
	}()

	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,` +
		`"clientCapabilities":{"fs":{"readTextFile":false,"writeTextFile":false},"terminal":false}}}` + "\n"
	if _, err := io.WriteString(stdin, initialize); err != nil {
		return fmt.Errorf("%s %s did not read ACP's initialize: %w", name, version, err)
	}

	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 64<<10), maxProbeOutput)

	for lines.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Result *struct {
				ProtocolVersion *int `json:"protocolVersion"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}

		if json.Unmarshal(lines.Bytes(), &m) != nil || string(m.ID) != "1" {
			continue
		}

		if m.Result != nil && m.Result.ProtocolVersion != nil {
			return nil
		}

		return &finalError{fmt.Errorf("%s %s refused ACP's initialize", name, version)}
	}

	if ctx.Err() != nil {
		return fmt.Errorf("%s %s did not answer ACP's initialize within %s", name, version, handshakeTimeout)
	}

	return &finalError{fmt.Errorf("%s %s stopped before it answered ACP's initialize", name, version)}
}

// startRetrying starts a command again while the system says its file is busy: a fork of another of the node's
// commands may hold the file just written open until it execs (golang/go#22315).
func startRetrying(start func() error) error {
	for i := 0; ; i++ {
		err := start()
		if !errors.Is(err, syscall.ETXTBSY) || i == 20 {
			return err
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// limitedWriter keeps at most left bytes and drops the rest.
type limitedWriter struct {
	w    io.Writer
	left int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > l.left {
		p = p[:l.left]
	}

	l.left -= len(p)
	_, err := l.w.Write(p)

	return n, err
}
