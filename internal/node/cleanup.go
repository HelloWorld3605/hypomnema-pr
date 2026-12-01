package node

import (
	"bufio"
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
)

// cleanupSocketFile is where the daemon answers `hypomnema-node cleanup --dry-run`, in the node's home as
// configured (issue #1472, section 7).
const cleanupSocketFile = "cleanup.sock"

const dryRunRequest = "dry-run"

// maxSocketPath is the shortest limit of a Unix socket's path among the systems the node runs on (macOS's 104).
const maxSocketPath = 104

func cleanupSocket(home string) string { return filepath.Join(home, cleanupSocketFile) }

// serveCleanup answers dry runs on the node's own socket, for its user only, until ctx ends.
func serveCleanup(ctx context.Context, path string, d *daemon.Daemon, logger *slog.Logger) {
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
		go answerCleanup(ctx, conn, d)
	}
}

func answerCleanup(ctx context.Context, conn net.Conn, d *daemon.Daemon) {
	defer conn.Close() //nolint:errcheck // one request a connection
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	line, err := bufio.NewReader(io.LimitReader(conn, 64)).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != dryRunRequest {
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
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return daemon.CleanupReport{}, fmt.Errorf("the node is not running here: %w", err)
	}
	defer conn.Close() //nolint:errcheck // one request a connection
	_ = conn.SetDeadline(time.Now().Add(3 * time.Minute))
	if _, err := io.WriteString(conn, dryRunRequest+"\n"); err != nil {
		return daemon.CleanupReport{}, err
	}
	var report daemon.CleanupReport
	if err := json.NewDecoder(conn).Decode(&report); err != nil {
		return daemon.CleanupReport{}, fmt.Errorf("reading the dry run: %w", err)
	}
	return report, nil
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
