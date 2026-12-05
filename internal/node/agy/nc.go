package agy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// NCSubcommand is the hypomnema-node subcommand invoked by the fallback `nc` wrapper when a node has no system
// netcat on PATH (upgraded or minimal nodes; issue #2026, PR #2030 P1). It follows the wrapper-on-PATH pattern of
// internal/node/githubapp (Omnara's RunGitHubCLI) and the system-first-else-node fallback of internal/node/tempns.
const NCSubcommand = "agy-nc"

const ncDialTimeout = 10 * time.Second

// MainNC implements `hypomnema-node agy-nc <host> <port>`: a loopback-only TCP stdio relay for agy's
// `--ide-mcp-port` flag, which spawns `nc 127.0.0.1 <port>` (verified on agy 1.5.24; oh-my-pi host.ts:877).
func MainNC(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 2 {
		return errors.New("usage: hypomnema-node agy-nc <loopback-host> <port>")
	}

	host, portStr := args[0], args[1]
	if !isLoopbackHost(host) {
		return fmt.Errorf("agy-nc refuses non-loopback host %q", host)
	}

	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("agy-nc invalid port %q", portStr)
	}

	dialer := &net.Dialer{Timeout: ncDialTimeout}

	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}

	done := make(chan struct{})
	defer close(done)

	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	go func() {
		defer func() {
			if tc, ok := conn.(*net.TCPConn); ok {
				_ = tc.CloseWrite()
			}
		}()

		_, _ = io.Copy(conn, stdin)
	}()

	_, copyErr := io.Copy(stdout, conn)
	_ = conn.Close()

	if ctx.Err() != nil {
		return ctx.Err()
	}

	return copyErr
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

// writeFallbackNC writes an owner-only `nc` wrapper script into <dir>/bin that execs `<exe> agy-nc "$@"`,
// returning the bin directory to prepend to agy's PATH. Only called when system `nc` is missing from PATH.
func writeFallbackNC(dir, exe string) (string, error) {
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return "", fmt.Errorf("making fallback nc dir: %w", err)
	}

	name, body := fallbackNCScript(exe)
	scriptPath := filepath.Join(bin, name)

	//nolint:gosec // AccountDir's own wrapper.
	if existing, err := os.ReadFile(scriptPath); err == nil && string(existing) == body {
		if info, statErr := os.Stat(scriptPath); statErr == nil &&
			(runtime.GOOS == "windows" || info.Mode().Perm()&0o100 != 0) {
			return bin, nil
		}
	}

	if err := platform.WriteExecutable(scriptPath, body); err != nil {
		return "", fmt.Errorf("writing fallback nc wrapper: %w", err)
	}

	return bin, nil
}

func fallbackNCScript(exe string) (name, body string) {
	if runtime.GOOS == "windows" {
		escaped := strings.ReplaceAll(exe, `"`, `""`)

		return "nc.cmd", "@echo off\r\n\"" + escaped + "\" " + NCSubcommand + " %*\r\n"
	}

	quoted := "'" + strings.ReplaceAll(filepath.ToSlash(exe), "'", `'\''`) + "'"

	return "nc", "#!/bin/sh\nexec " + quoted + " " + NCSubcommand + " \"$@\"\n"
}

// withPathDir returns a copy of env with dir prepended to PATH.
func withPathDir(env []string, dir string) []string {
	out := make([]string, 0, len(env)+1)
	found := false

	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		isPath := ok && (k == "PATH" || (runtime.GOOS == "windows" && strings.EqualFold(k, "PATH")))

		if !isPath {
			out = append(out, kv)

			continue
		}

		if found {
			continue
		}

		found = true

		if v == "" {
			out = append(out, k+"="+dir)
		} else {
			out = append(out, k+"="+dir+string(os.PathListSeparator)+v)
		}
	}

	if !found {
		out = append(out, "PATH="+dir)
	}

	return out
}
