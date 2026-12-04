// Package doctor inspects a running Hypomnema control plane install read-only and reports what it finds (issue #511).
//
// Each check returns ok, warn or fail with a human-readable message and an optional fix command when not ok.
// The overall status is the worst check; ok is true when problems == 0 (warnings alone do not fail).
// From: OpenMausBot host-doctor.ts:1-3,13-20,252-264; Hermes doctor.py:74-75,200, doctor_report.py:31-51,
// doctor_tools.py:27-31; Coder healthcheck.go:170-345; OpenClaw doctor-output-mode.ts:4-14.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Status is the outcome of a single check or the overall report.
type Status string

// Check statuses, ordered from best to worst.
const (
	StatusOK   Status = "ok"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
)

func (s Status) rank() int {
	switch s {
	case StatusOK:
		return 0
	case StatusWarn:
		return 1
	case StatusFail:
		return 2
	default:
		return 0
	}
}

func (s Status) label() string {
	switch s {
	case StatusOK:
		return "ok"
	case StatusWarn:
		return "warn"
	case StatusFail:
		return "FAIL"
	default:
		return string(s)
	}
}

// Check is the result of one diagnostic check.
type Check struct {
	ID      string `json:"id"`
	Section string `json:"section"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
}

// Report is the complete output of a doctor run.
type Report struct {
	Version   string    `json:"version"`
	CheckedAt time.Time `json:"checked_at"`
	Status    Status    `json:"status"`
	OK        bool      `json:"ok"`
	Problems  int       `json:"problems"`
	Warnings  int       `json:"warnings"`
	Checks    []Check   `json:"checks"`
}

// ExitError signals a non-zero exit code after doctor has already written its report.
type ExitError struct {
	Code int
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("doctor exited with status %d", e.Code)
}

// DefaultCheckTimeout bounds each individual live probe.
const DefaultCheckTimeout = 5 * time.Second

// Options supplies the live probes and host paths for Run.
type Options struct {
	Version           string
	Now               func() time.Time
	CheckTimeout      time.Duration
	HTTPAddr          string
	HTTPClient        *http.Client
	ControlSocketPath string
	DataDir           string
	FreeBytes         func(string) (uint64, error)
	VaultConfigured   bool

	// DBReady verifies the database is readable and its schema is current.
	DBReady func(context.Context) error

	CoordinatorEnabled bool
	CoordinatorHome    string
	CoordinatorSync    func(context.Context) (coordinatorsync.Status, error)
	SudoersPath        string
	CheckSudoers       func(context.Context, string) Check
	ToolsDir           string
	Stat               func(string) (os.FileInfo, error)
	GOOS               string
	GOARCH             string

	ListNodes       func(context.Context) ([]orchestration.Node, error)
	AgentCLIsFleet  func(context.Context) (agentclis.Fleet, error)
	ListConnections func(context.Context) ([]orchestration.Connection, error)
	ListSecrets     func(context.Context) ([]vault.Secret, error)
	ListOpenAlerts  func(context.Context) ([]alertingstore.Finding, error)
}

func (o Options) withDefaults() Options {
	if o.Version == "" {
		o.Version = platform.Version
	}

	if o.Now == nil {
		o.Now = time.Now
	}

	if o.CheckTimeout <= 0 {
		o.CheckTimeout = DefaultCheckTimeout
	}

	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: o.CheckTimeout}
	}

	if o.FreeBytes == nil {
		o.FreeBytes = platform.FreeBytes
	}

	if o.SudoersPath == "" {
		o.SudoersPath = defaultSudoersPath
	}

	if o.CoordinatorHome == "" {
		o.CoordinatorHome = coordinatorsync.DefaultCoordinatorHome
	}

	if o.CheckSudoers == nil {
		o.CheckSudoers = checkSudoersFile
	}

	if o.Stat == nil {
		o.Stat = os.Stat
	}

	if o.GOOS == "" {
		o.GOOS = runtime.GOOS
	}

	if o.GOARCH == "" {
		o.GOARCH = runtime.GOARCH
	}

	return o
}

// Run executes every applicable check read-only and returns the aggregated Report.
func Run(ctx context.Context, opts Options) Report {
	opts = opts.withDefaults()

	var checks []Check
	checks = append(checks, controlPlaneChecks(ctx, opts)...)
	checks = append(checks, databaseChecks(ctx, opts)...)

	if opts.CoordinatorEnabled {
		checks = append(checks, coordinatorChecks(ctx, opts)...)
		checks = append(checks, toolsChecks(opts)...)
	}

	checks = append(checks, nodesChecks(ctx, opts)...)
	checks = append(checks, connectionsChecks(ctx, opts)...)
	checks = append(checks, alertingChecks(ctx, opts)...)

	report := Report{
		Version:   opts.Version,
		CheckedAt: opts.Now().UTC(),
		Status:    StatusOK,
		Checks:    checks,
	}

	for _, c := range checks {
		switch c.Status {
		case StatusFail:
			report.Problems++
		case StatusWarn:
			report.Warnings++
		case StatusOK:
		}

		if c.Status.rank() > report.Status.rank() {
			report.Status = c.Status
		}
	}

	report.OK = report.Problems == 0

	return report
}

var sectionTitles = map[string]string{
	"controlplane": "Control plane",
	"database":     "Database & Vault",
	"coordinator":  "Coordinator",
	"tools":        "Tools",
	"nodes":        "Nodes & CLIs",
	"connections":  "Connections",
	"alerting":     "Alerting",
}

func sectionTitle(id string) string {
	if title, ok := sectionTitles[id]; ok {
		return title
	}

	return id
}

// FormatHuman writes the report grouped by section with aligned status lines and fix hints.
func FormatHuman(w io.Writer, r Report) error {
	lastSection := ""

	for _, c := range r.Checks {
		if c.Section != lastSection {
			if lastSection != "" {
				if _, err := fmt.Fprintln(w); err != nil {
					return err
				}
			}

			if _, err := fmt.Fprintf(w, "◆ %s\n", sectionTitle(c.Section)); err != nil {
				return err
			}

			lastSection = c.Section
		}

		if _, err := fmt.Fprintf(w, "%-6s%s\n", c.Status.label(), c.Message); err != nil {
			return err
		}

		if c.Status != StatusOK && c.Fix != "" {
			if _, err := fmt.Fprintf(w, "      fix: %s\n", c.Fix); err != nil {
				return err
			}
		}
	}

	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}

	_, err := fmt.Fprintln(w, summaryLine(r.Problems, r.Warnings))

	return err
}

func summaryLine(problems, warnings int) string {
	plural := func(n int, word string) string {
		if n == 1 {
			return fmt.Sprintf("1 %s", word)
		}

		return fmt.Sprintf("%d %ss", n, word)
	}

	if problems > 0 {
		if warnings > 0 {
			return fmt.Sprintf("%s, %s.", plural(problems, "problem"), plural(warnings, "warning"))
		}

		return fmt.Sprintf("%s.", plural(problems, "problem"))
	}

	if warnings > 0 {
		return fmt.Sprintf("Ready, with %s.", plural(warnings, "warning"))
	}

	return "Ready."
}

// FormatJSON writes the report as indented JSON.
func FormatJSON(w io.Writer, r Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	return enc.Encode(r)
}
