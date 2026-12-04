// Package coordinatorsync keeps the coordinator's embedded launchers, extensions, AGENTS.md and versioned pi
// installation current on the control plane host without manual setup-coordinator.sh runs (issue #1813).
//
// Embedded files are compared byte-for-byte (and by mode on Unix) before writing, skipping unchanged files so mtime
// and inode stay intact, and replacing changed ones atomically via a sibling temp file, fsync and rename (from
// internal/controlplane/selfupdate/update_unix.go).
//
// pi is installed into immutable versioned folders under <CoordinatorHome>/pi/versions/<version>/ and switched
// atomically via a <CoordinatorHome>/pi/current symlink, keeping the previous version on disk so running Bot chats
// keep their binary while new chats pick up the new one (from Orca 4b75a7e070 managed-runtime-release-install.ts and
// internal/node/agentcli/agentcli.go).
package coordinatorsync

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Default host paths, matching deploy/coordinator/setup-coordinator.sh.
const (
	DefaultBinDir          = "/usr/local/bin"
	DefaultLibDir          = "/usr/local/lib/hypomnema"
	DefaultCoordinatorUser = "coordinator"
	DefaultCoordinatorHome = "/home/coordinator/.hypomnema-coordinator"
	DefaultNodeBin         = "/opt/hypomnema-node/bin"
	DefaultControlPlaneBin = "/usr/local/bin/hypomnema"
)

// MaxTries and retryAfter govern automatic retries of a failed pi install (from Orca managed-runtime-auto-update.ts
// and internal/node/agentcli/agentcli.go): 3 tries total, 1h then 2h apart, reset on a new version or Retry bump.
const (
	MaxTries   = 3
	retryAfter = time.Hour
)

var semverPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// Runner executes a command as the coordinator user in dir with env.
type Runner func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)

// Options configures where the coordinator's files and pi live on the host.
type Options struct {
	BinDir           string
	LibDir           string
	CoordinatorUser  string
	CoordinatorHome  string
	NodeBin          string
	ControlPlaneUser string
	ControlPlaneHome string
	ControlPlaneBin  string

	// HTTP downloads pi tarballs; nil uses a client with a 5-minute timeout.
	HTTP *http.Client
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Run runs npm and pi commands as CoordinatorUser; nil uses the default platform runner.
	Run Runner
	// SkipChown skips chown even when running as root (for tests).
	SkipChown bool
	Logger    *slog.Logger
}

func (o Options) withDefaults() Options {
	if o.BinDir == "" {
		o.BinDir = DefaultBinDir
	}

	if o.LibDir == "" {
		o.LibDir = DefaultLibDir
	}

	if o.CoordinatorUser == "" {
		o.CoordinatorUser = DefaultCoordinatorUser
	}

	if o.CoordinatorHome == "" {
		o.CoordinatorHome = DefaultCoordinatorHome
	}

	if o.NodeBin == "" {
		o.NodeBin = DefaultNodeBin
	}

	if o.ControlPlaneBin == "" {
		o.ControlPlaneBin = DefaultControlPlaneBin
	}

	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: 5 * time.Minute}
	}

	if o.Now == nil {
		o.Now = time.Now
	}

	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}

	return o
}

// FixCommand is the one-line sudo command the owner can run when the control plane lacks privileges to update
// root- or coordinator-owned files on the host.
func (o Options) FixCommand() string {
	o = o.withDefaults()
	if o.ControlPlaneUser != "" && o.ControlPlaneHome != "" {
		return fmt.Sprintf("sudo %s update coordinator --user %s --home %s",
			o.ControlPlaneBin, o.ControlPlaneUser, o.ControlPlaneHome)
	}

	return fmt.Sprintf("sudo %s update coordinator", o.ControlPlaneBin)
}

// Status reports the coordinator's installed pi version, any failed pi install, out-of-date managed files, and the
// one-line fix command when manual elevation is required.
type Status struct {
	PiInstalled    string    `json:"pi_installed,omitempty"`
	PiWanted       string    `json:"pi_wanted,omitempty"`
	PiError        string    `json:"pi_error,omitempty"`
	PiTries        int       `json:"pi_tries,omitempty"`
	PiRetryAt      time.Time `json:"pi_retry_at,omitempty"`
	OutOfDateFiles []string  `json:"out_of_date_files,omitempty"`
	FixCommand     string    `json:"fix_command,omitempty"`
}

// versionMatches checks that `pi --version` output names the expected version.
func versionMatches(output, want string) bool {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" || want == "" {
		return false
	}

	for line := range strings.SplitSeq(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == want || strings.HasSuffix(line, " "+want) || strings.HasSuffix(line, "/"+want) {
			return true
		}
	}

	return false
}
