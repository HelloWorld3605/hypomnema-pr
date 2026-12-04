// Package selfupdate puts a newer release of the control plane in place on its machine (issue #279), as Beszel's
// `beszel update` does for its hub (internal/ghupdate/ghupdate.go) and OpenMausBot's deploy/update.sh does for its
// server: run as root by a systemd oneshot that a timer starts, one at a time under a lock, it reads the release
// manifest, downloads the binary into a root-owned folder, requires the manifest's SHA-256 and the version the
// binary reports, and then has the NEW binary install itself (`hypomnema update install`), so that the steps and the
// launchers are always the release's own: stop the control plane, back up its database with the videos' music
// library (published whole, the five newest kept whatever the outcome), put the binary in place,
// migrate as the control plane's user, start it, wait for /readyz, and only then run the release's
// setup-coordinator.sh. A control plane that does not become ready is put back as it was, binary and database.
package selfupdate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
)

// Options say which control plane is updated, from where.
type Options struct {
	// Current is the installed release, the version of the binary that runs the update.
	Current string
	// User runs the control plane; Home holds bin/hypomnema, env and data/ (~/hypomnema-cp).
	User string
	Home string
	// Unit is the control plane's systemd unit.
	Unit string
	// ReleaseURL holds the release's manifests (the latest GitHub release's downloads).
	ReleaseURL string
	// State is a root-owned folder for the lock and the downloads.
	State string
	// Ready is the control plane's /readyz.
	Ready string
	// ReadyWithin is how long a started control plane has to become ready.
	ReadyWithin time.Duration
	// TurnsWithin is how long the update waits for work before it stops the control plane. It uses
	// DefaultTurnsWithin when zero (issue #716).
	TurnsWithin time.Duration
	// TurnsEvery is how often it asks; a second when zero.
	TurnsEvery time.Duration

	HTTP *http.Client
	// Run runs a command, its output to Out; nil runs it.
	Run func(ctx context.Context, name string, args ...string) error
	// Reports is the version a binary reports; nil runs `<binary> version`.
	Reports func(ctx context.Context, path string) (string, error)
	// SyncCoordinator overrides coordinator file and pi syncing (for tests); nil runs coordinatorsync.
	SyncCoordinator func(ctx context.Context, from string) error
	// CoordinatorOpts overrides host paths for coordinatorsync (for tests); nil uses defaults.
	CoordinatorOpts *coordinatorsync.Options
	Out             io.Writer

	// copyData copies a backup's bytes; nil: io.Copy. A test fails it as a full disk would.
	copyData func(dst io.Writer, src io.Reader) (int64, error)
	// link hard-links within a root; nil: Root.Link. A test fails it as two file systems would (EXDEV).
	link func(root *os.Root, oldname, newname string) error
	// syncDir syncs a folder of a root; nil: its own Sync. A test fails it.
	syncDir func(root *os.Root, name string) error
}

// Defaults for zm's layout (docs: the deploy notes).
const (
	DefaultUnit       = "hypomnema-cp.service"
	DefaultReleaseURL = "https://github.com/kl3inIT/hypomnema/releases/latest/download"
	DefaultState      = "/var/lib/hypomnema-update"
	DefaultReady      = "http://127.0.0.1:18990/readyz"
)

// DefaultTurnsWithin bounds the update's wait for work (issues #716, #1060, #1328): a few minutes, as the owner asked
// (2026-11-17), where Hermes waits up to its restart_after_turn_timeout before a restart interrupts what still runs.
// A turn still running then is cut, and the control plane continues it when it starts again.
const DefaultTurnsWithin = 5 * time.Minute

// The control plane's control socket (issue #716): in its data folder, next to its database, it answers GET
// PathTurns with Turns, the work that runs now.
const (
	ControlSocket = "control.sock"
	PathTurns     = "/turns"
	// UpdatingFile, in the same folder, names the process of a running update (marker_unix.go).
	UpdatingFile = "updating"
	// PathUpdate, POSTed a Begin, has the control plane write UpdatingFile itself, under the lock its pi starts take,
	// so that no pi starts once the update has begun.
	PathUpdate = "/update"
	// PathCoordinatorSync serves GET (read PiTarget) and POST (report sync outcome) over control.sock so the root
	// helper never opens the control plane's SQLite database directly (issue #1813).
	PathCoordinatorSync = "/coordinator/sync"
)

// CoordinatorSyncTarget is the control socket's answer to GET PathCoordinatorSync.
type CoordinatorSyncTarget struct {
	On      bool   `json:"on"`
	Version string `json:"version"`
	URL     string `json:"url,omitempty"`
	SHA512  string `json:"sha512,omitempty"`
	Size    int64  `json:"size,omitempty"`
	Retry   int    `json:"retry,omitempty"`
}

// CoordinatorSyncReport is POSTed to PathCoordinatorSync by the root helper after syncing coordinator files and pi.
type CoordinatorSyncReport struct {
	PiInstalled    string    `json:"pi_installed,omitempty"`
	PiPassed       string    `json:"pi_passed,omitempty"`
	PiWanted       string    `json:"pi_wanted,omitempty"`
	PiError        string    `json:"pi_error,omitempty"`
	PiTries        int       `json:"pi_tries,omitempty"`
	PiRetryAt      time.Time `json:"pi_retry_at,omitempty"`
	OutOfDateFiles []string  `json:"out_of_date_files,omitempty"`
}

// Begin names the process of an update that begins: its id and its start time (marker_unix.go).
type Begin struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

// Turns is the control socket's answer to GET PathTurns.
type Turns struct {
	// Chats are the chats whose Bot works on a turn.
	Chats []string `json:"chats"`
	// ToolCalls is how many agents' calls of the control plane's tools run now, a worker's too (issue #1060): a
	// command on a node, the browser's, the phone's. A control plane from before it says none.
	ToolCalls int `json:"tool_calls,omitempty"`
	// Renders is how many video revisions the runner is making (issue #1328).
	Renders int `json:"renders,omitempty"`
}

// busy says whether the control plane has work to drain.
func (t Turns) busy() bool { return len(t.Chats) > 0 || t.ToolCalls > 0 || t.Renders > 0 }

// String says what runs, as the update prints it.
func (t Turns) String() string {
	var parts []string

	if len(t.Chats) > 0 {
		parts = append(parts, "in chats "+strings.Join(t.Chats, ", "))
	}

	switch {
	case t.ToolCalls == 1:
		parts = append(parts, "1 tool call")
	case t.ToolCalls > 1:
		parts = append(parts, strconv.Itoa(t.ToolCalls)+" tool calls")
	}

	switch {
	case t.Renders == 1:
		parts = append(parts, "1 video render")
	case t.Renders > 1:
		parts = append(parts, strconv.Itoa(t.Renders)+" video renders")
	}

	return strings.Join(parts, " and ")
}

// ErrBusy means another update holds the lock.
var ErrBusy = errors.New("another update is running")
