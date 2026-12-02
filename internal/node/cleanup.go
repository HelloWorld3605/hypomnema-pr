package node

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// cleanupSocketFile is where the daemon answers `hypomnema-node cleanup --dry-run`, in the node's home as
// configured (issue #1472, section 7).
const cleanupSocketFile = "cleanup.sock"

const dryRunRequest = "dry-run"

// killScopeRequest asks the running node for the owner's command on one Dispatch: "kill-scope <id>", which says what
// it would kill, or "kill-scope <id> yes", which kills (issue #1705).
const (
	killScopeRequest = "kill-scope"
	killScopeYes     = "yes"
)

// scopeKiller is the owner's command on one Dispatch: runner.Supervisor.KillScope, with the Dispatches the node holds
// live. Nil: the node answers no such request.
type scopeKiller func(ctx context.Context, id string, yes bool) (runner.ScopeKill, error)

// killAnswer is the node's answer to a kill-scope request: what it found and did, or why it refused.
type killAnswer struct {
	Kill  runner.ScopeKill `json:"kill"`
	Error string           `json:"error,omitempty"`
}

// maxSocketPath is the shortest limit of a Unix socket's path among the systems the node runs on (macOS's 104).
const maxSocketPath = 104

func cleanupSocket(home string) string { return filepath.Join(home, cleanupSocketFile) }

// serveCleanup answers dry runs, and the owner's kill-scope command when kill is set, on the node's own socket, for its
// user only, until ctx ends.
func serveCleanup(ctx context.Context, path string, d *daemon.Daemon, kill scopeKiller, logger *slog.Logger) {
	if len(path) >= maxSocketPath {
		logger.WarnContext(ctx, "the cleanup socket's path is too long; `cleanup --dry-run` is unavailable",
			slog.String("path", path))
		return
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != fs.ModeSocket {
			logger.WarnContext(ctx, "not replacing a file that is not the cleanup socket", slog.String("path", path))
			return
		}
		_ = os.Remove(path)
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "unix", path)
	if err != nil {
		logger.WarnContext(ctx, "could not open the cleanup socket", slog.Any("error", err))
		return
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return
	}
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go answerCleanup(ctx, conn, d, kill)
	}
}

func answerCleanup(ctx context.Context, conn net.Conn, d *daemon.Daemon, kill scopeKiller) {
	defer conn.Close() //nolint:errcheck // one request a connection
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	line, err := bufio.NewReader(io.LimitReader(conn, 64)).ReadString('\n')
	if err != nil {
		return
	}
	if fields := strings.Fields(line); kill != nil && len(fields) > 1 && fields[0] == killScopeRequest {
		answerKill(ctx, conn, fields[1:], kill)
		return
	}
	if strings.TrimSpace(line) != dryRunRequest {
		return
	}
	report, err := d.DryRunCleanup(ctx)
	if err != nil {
		report = daemon.CleanupReport{At: time.Now().UTC(), DryRun: true, Error: err.Error()}
	}
	if err := json.NewEncoder(conn).Encode(report); err != nil {
		return
	}
}

// answerKill runs the owner's kill-scope request, args being the Dispatch's id and "yes" to kill, and answers what it
// found and did.
func answerKill(ctx context.Context, conn net.Conn, args []string, kill scopeKiller) {
	var answer killAnswer
	if len(args) > 2 || (len(args) == 2 && args[1] != killScopeYes) {
		answer.Error = "the request is not understood"
	} else {
		var err error
		answer.Kill, err = kill(ctx, args[0], len(args) == 2)
		if err != nil {
			answer.Error = err.Error()
		}
	}
	if err := json.NewEncoder(conn).Encode(answer); err != nil {
		return
	}
}

// KillScope is the owner's command `hypomnema-node cleanup kill-scope <dispatch>` (issue #1705; the owner's decision
// of 2026-12-02): it asks the running node to kill the verified scope of one Dispatch that is not live there, and
// prints what it found and did. Without yes it prints what it would kill, and kills nothing.
func KillScope(ctx context.Context, home, id string, yes bool, stdout io.Writer) error {
	// Checked before the request is built, so no id can carry a word the node reads as a confirmation (review round 1
	// of PR #1743).
	if !platform.IsID("dsp", id) {
		return fmt.Errorf("%q is not a Dispatch id", id)
	}
	configured, err := filepath.Abs(home)
	if err != nil {
		return err
	}
	request := killScopeRequest + " " + id
	if yes {
		request += " " + killScopeYes
	}
	var answer killAnswer
	if err := askNode(ctx, cleanupSocket(configured), request, &answer); err != nil {
		return err
	}
	if answer.Error != "" && !answer.Kill.Killed {
		return errors.New(answer.Error)
	}
	if err := printKill(stdout, answer.Kill); err != nil {
		return err
	}
	if answer.Error != "" {
		return errors.New(answer.Error)
	}
	return nil
}

func printKill(stdout io.Writer, k runner.ScopeKill) error {
	w := tabwriter.NewWriter(stdout, 2, 4, 2, ' ', 0)
	verb := "Would kill"
	if k.Killed {
		if k.OOMError != "" {
			_, _ = fmt.Fprintf(w, "Read the scope's kills for memory first: unreadable (%s).\n", k.OOMError)
		} else {
			_, _ = fmt.Fprintf(w, "Read the scope's kills for memory first: %d.\n", k.OOMKills)
		}
		verb = "Killed"
	}
	holder := ""
	if k.Holder {
		holder = ", and the adopted worker's holder in it"
	}
	count := fmt.Sprintf("%d processes", len(k.Processes))
	if len(k.Processes) == 1 {
		count = "1 process"
	}
	_, _ = fmt.Fprintf(w, "%s the scope %s of %s: %s%s.\n", verb, k.Scope, k.ID, count, holder)
	printProcesses(w, "  ", k.Processes)
	if len(k.Tagged) > 0 {
		_, _ = fmt.Fprintln(w, "Outside the scope with the Dispatch's tag, not killed:")
		printProcesses(w, "  ", k.Tagged)
	}
	if k.Killed {
		_, _ = fmt.Fprintf(w, "Proof: %s.\n", cmp.Or(k.Proof, "none"))
		_, _ = fmt.Fprintf(w, "Cleanup: %s.\n", k.Cleanup)
	} else {
		_, _ = fmt.Fprintln(w, "Nothing was killed. Run it again with --yes to kill this scope.")
	}
	return w.Flush()
}

// printProcesses writes a table of processes a Dispatch left, after indent.
func printProcesses(w io.Writer, indent string, processes []daemon.LeftoverProcess) {
	if len(processes) == 0 {
		return
	}
	_, _ = fmt.Fprintf(w, "%sPID\tSTARTED\tRSS\tFOUND BY\tCOMMAND\n", indent)
	for _, p := range processes {
		started := "-"
		if !p.Started.IsZero() {
			started = p.Started.UTC().Format(time.RFC3339)
		}
		found := "scope"
		if p.Tagged {
			found = "tag"
		}
		rss := bytesText(int64(p.RSS)) //nolint:gosec // an RSS fits int64
		_, _ = fmt.Fprintf(w, "%s%d\t%s\t%s\t%s\t%s\n", indent, p.PID, started, rss, found, p.Command)
	}
}

// Cleanup prints the record of the node's last cleanup pass, or, with dryRun, asks the running node for a pass
// that removes nothing and prints what it would do.
func Cleanup(ctx context.Context, home string, dryRun bool, stdout io.Writer) error {
	configured, err := filepath.Abs(home)
	if err != nil {
		return err
	}
	var report daemon.CleanupReport
	if dryRun {
		report, err = askDryRun(ctx, cleanupSocket(configured))
	} else {
		var resolved string
		resolved, err = filepath.EvalSymlinks(configured)
		if err == nil {
			report, err = daemon.ReadReport(resolved)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("the node has not recorded a cleanup pass yet")
		}
	}
	if err != nil {
		return err
	}
	if report.Error != "" {
		return errors.New(report.Error)
	}
	return printReport(stdout, report)
}

func askDryRun(ctx context.Context, path string) (daemon.CleanupReport, error) {
	var report daemon.CleanupReport
	if err := askNode(ctx, path, dryRunRequest, &report); err != nil {
		return daemon.CleanupReport{}, err
	}
	return report, nil
}

// askNode sends one request to the running node's cleanup socket and decodes its answer into answer.
func askNode(ctx context.Context, path, request string, answer any) error {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("the node is not running here: %w", err)
	}
	defer conn.Close() //nolint:errcheck // one request a connection
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	if _, err := io.WriteString(conn, request+"\n"); err != nil {
		return err
	}
	if err := json.NewDecoder(conn).Decode(answer); err != nil {
		return fmt.Errorf("reading the node's answer: %w", err)
	}
	return nil
}

func printReport(stdout io.Writer, r daemon.CleanupReport) error {
	w := tabwriter.NewWriter(stdout, 2, 4, 2, ' ', 0)
	removed := "Removed"
	if r.DryRun {
		_, _ = fmt.Fprintf(w, "Dry run at %s: nothing was removed.\n", r.At.Format(time.RFC3339))
		removed = "Would remove"
	} else {
		_, _ = fmt.Fprintf(w, "Cleanup pass at %s.\n", r.At.Format(time.RFC3339))
	}
	_, _ = fmt.Fprintf(w, "%s:\n", removed)
	for _, c := range r.Removed {
		_, _ = fmt.Fprintf(w, "  %s\t%d\t%s\n", c.Class, c.Count, bytesText(c.Bytes))
	}
	for _, part := range []struct {
		title string
		items []daemon.ReportItem
	}{{"Kept", r.Kept}, {"Failed", r.Failed}, {"Not looked at", r.NotLookedAt}} {
		_, _ = fmt.Fprintf(w, "%s:\n", part.title)
		for _, item := range part.items {
			_, _ = fmt.Fprintf(w, "  %s\t%s\t%s\n", item.Class, item.ID, item.Reason)
		}
	}
	if r.Blocked {
		_, _ = fmt.Fprintln(w, "The worktree volume is still below its floor: the node takes no new work.")
	}
	if left := r.Leftovers; left != nil {
		_, _ = fmt.Fprintln(w, "Leftovers of Dispatches that are not live (counted only; nothing was stopped):")
		for _, d := range left.Dispatches {
			_, _ = fmt.Fprintf(w, "  %s (%s):\n", d.ID, cmp.Or(d.Scope, "no verified scope"))
			printProcesses(w, "    ", d.Processes)
		}
		for _, why := range left.Uncounted {
			_, _ = fmt.Fprintf(w, "Not counted: %s.\n", why)
		}
	}
	if ages := r.GoCache; ages != nil {
		// The last cut is the trim's, Go's 5 days and the hour its mtime may lag (diskguard's goCacheAge; issue #1517).
		_, _ = fmt.Fprintf(w, "Go build caches by age: under 1 h %s, 1 to 3 h %s, 3 h to 5 days 1 h %s, "+
			"over 5 days 1 h %s.\n", bytesText(ages.UnderHourBytes), bytesText(ages.HourToThreeBytes),
			bytesText(ages.ThreeHoursToFiveBytes), bytesText(ages.OverFiveDaysBytes))
	}
	return w.Flush()
}

func bytesText(n int64) string {
	const unit = 1 << 10
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, suffix := float64(n), "KMGT"
	index := -1
	for value >= unit && index < len(suffix)-1 {
		value /= unit
		index++
	}
	return fmt.Sprintf("%.1f %ciB", value, suffix[index])
}
