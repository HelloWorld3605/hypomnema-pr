package doctor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/controlplane/doctor"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func healthyOptions(t *testing.T, readyStatus int) doctor.Options {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == platform.PathReady {
			w.WriteHeader(readyStatus)

			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	addr := strings.TrimPrefix(srv.URL, "http://")

	return doctor.Options{
		Version:            "v1.2.3",
		Now:                func() time.Time { return time.Date(2026, 12, 4, 8, 45, 0, 0, time.UTC) },
		HTTPAddr:           addr,
		HTTPClient:         srv.Client(),
		DataDir:            "/var/lib/hypomnema",
		FreeBytes:          func(string) (uint64, error) { return 50 * 1_000_000_000, nil },
		VaultConfigured:    true,
		DBReady:            func(context.Context) error { return nil },
		CoordinatorEnabled: true,
		CoordinatorSync: func(context.Context) (coordinatorsync.Status, error) {
			return coordinatorsync.Status{PiInstalled: "1.8.0", PiWanted: "1.8.0"}, nil
		},
		CheckSudoers: func(context.Context, string) doctor.Check {
			return doctor.Check{
				ID: "coordinator.sudoers", Section: "coordinator", Status: doctor.StatusOK,
				Message: "sudoers rule present",
			}
		},
		ToolsDir: "/home/coordinator/.hypomnema-coordinator/tools",
		Stat:     func(string) (os.FileInfo, error) { return nil, nil },
		GOOS:     "linux",
		GOARCH:   "amd64",
		ListNodes: func(context.Context) ([]orchestration.Node, error) {
			return []orchestration.Node{
				{
					Name: "node-a", Status: orchestration.NodeActive, Connected: true,
					System: orchestration.SystemInfo{DaemonVersion: "v1.2.3"},
				},
			}, nil
		},
		AgentCLIsFleet: func(context.Context) (agentclis.Fleet, error) {
			return agentclis.Fleet{On: true, CLIs: []agentclis.CLI{{Name: "claude", Target: "2.1.0"}}}, nil
		},
		ListConnections: func(context.Context) ([]orchestration.Connection, error) {
			return []orchestration.Connection{{Integration: "lark", Label: "work", Secret: "lark-work"}}, nil
		},
		ListSecrets: func(context.Context) ([]vault.Secret, error) {
			return []vault.Secret{{Name: "lark-work"}}, nil
		},
		ListOpenAlerts: func(context.Context) ([]alertingstore.Finding, error) {
			return nil, nil
		},
	}
}

func findCheck(t *testing.T, r doctor.Report, id string) doctor.Check {
	t.Helper()

	for _, c := range r.Checks {
		if c.ID == id {
			return c
		}
	}

	t.Fatalf("check %q not found in report", id)

	return doctor.Check{}
}

func TestRunHealthyWithWarningsStillOK(t *testing.T) {
	t.Parallel()

	opts := healthyOptions(t, http.StatusNoContent)
	// ControlSocketPath is empty -> warns, but report.OK stays true (warnings do not fail).
	report := doctor.Run(t.Context(), opts)

	assert.True(t, report.OK)
	assert.Equal(t, 0, report.Problems)
	assert.Equal(t, 1, report.Warnings)
	assert.Equal(t, doctor.StatusWarn, report.Status)
	assert.Equal(t, "v1.2.3", report.Version)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "controlplane.ready").Status)
	assert.Equal(t, doctor.StatusWarn, findCheck(t, report, "controlplane.socket").Status)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "database.ready").Status)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "coordinator.sync").Status)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "tools.catalog").Status)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "nodes.fleet").Status)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "nodes.clis").Status)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "connections.health").Status)
	assert.Equal(t, doctor.StatusOK, findCheck(t, report, "alerting.open").Status)
}

func TestRunFailuresAndFixes(t *testing.T) {
	t.Parallel()

	opts := healthyOptions(t, http.StatusServiceUnavailable)
	opts.FreeBytes = func(string) (uint64, error) { return 1 * 1_000_000_000, nil }
	opts.DBReady = func(context.Context) error { return errors.New("schema outdated") }
	opts.VaultConfigured = false
	opts.CoordinatorSync = func(context.Context) (coordinatorsync.Status, error) {
		return coordinatorsync.Status{
			PiInstalled:    "1.5.2",
			PiWanted:       "1.8.0",
			PiError:        "npm ci failed",
			OutOfDateFiles: []string{"/usr/local/bin/hypomnema-pi"},
			FixCommand:     "sudo /usr/local/bin/hypomnema update coordinator",
		}, nil
	}
	opts.Stat = func(string) (os.FileInfo, error) { return nil, fs.ErrNotExist }
	opts.ListNodes = func(context.Context) ([]orchestration.Node, error) {
		return []orchestration.Node{
			{
				Name: "node-down", Status: orchestration.NodeActive, Connected: false,
				Tools: []orchestration.NodeTool{{Name: "codex", Error: "checksum mismatch"}},
			},
		}, nil
	}
	opts.ListConnections = func(context.Context) ([]orchestration.Connection, error) {
		return []orchestration.Connection{
			{Integration: "google", Label: "work", Secret: "google-work", SignInFailed: true},
			{Integration: "lark", Label: "missing", Secret: "lark-missing"},
		}, nil
	}
	opts.ListSecrets = func(context.Context) ([]vault.Secret, error) {
		return []vault.Secret{{Name: "google-work"}}, nil
	}
	opts.ListOpenAlerts = func(context.Context) ([]alertingstore.Finding, error) {
		return []alertingstore.Finding{{Severity: alertingstore.SeverityCritical}}, nil
	}

	report := doctor.Run(t.Context(), opts)

	assert.False(t, report.OK)
	assert.Equal(t, doctor.StatusFail, report.Status)
	assert.Equal(t, 5, report.Problems) // ready, disk, db, coordinator.sync, alerting.open

	assert.Equal(t, doctor.StatusFail, findCheck(t, report, "controlplane.ready").Status)
	assert.Equal(t, doctor.StatusFail, findCheck(t, report, "controlplane.disk").Status)
	assert.Equal(t, doctor.StatusFail, findCheck(t, report, "database.ready").Status)
	assert.Equal(t, "hypomnema migrate", findCheck(t, report, "database.ready").Fix)
	assert.Equal(t, doctor.StatusWarn, findCheck(t, report, "database.vault").Status)

	syncCheck := findCheck(t, report, "coordinator.sync")
	assert.Equal(t, doctor.StatusFail, syncCheck.Status)
	assert.Equal(t, "sudo /usr/local/bin/hypomnema update coordinator", syncCheck.Fix)

	assert.Equal(t, doctor.StatusWarn, findCheck(t, report, "tools.catalog").Status)
	assert.Equal(t, doctor.StatusWarn, findCheck(t, report, "nodes.fleet").Status)
	assert.Equal(t, doctor.StatusWarn, findCheck(t, report, "nodes.clis").Status)
	assert.Contains(t, findCheck(t, report, "nodes.clis").Fix, "retry codex")

	connCheck := findCheck(t, report, "connections.health")
	assert.Equal(t, doctor.StatusWarn, connCheck.Status)
	assert.Contains(t, connCheck.Message, "google:work (sign-in failed)")
	assert.Contains(t, connCheck.Message, "lark:missing (vault secret missing)")

	assert.Equal(t, doctor.StatusFail, findCheck(t, report, "alerting.open").Status)
}

func TestFormatHumanAndJSON(t *testing.T) {
	t.Parallel()

	report := doctor.Report{
		Version:   "v1.2.3",
		CheckedAt: time.Date(2026, 12, 4, 8, 45, 0, 0, time.UTC),
		Status:    doctor.StatusFail,
		OK:        false,
		Problems:  1,
		Warnings:  1,
		Checks: []doctor.Check{
			{ID: "controlplane.version", Section: "controlplane", Status: doctor.StatusOK, Message: "binary v1.2.3"},
			{
				ID: "database.ready", Section: "database", Status: doctor.StatusFail,
				Message: "schema outdated", Fix: "hypomnema migrate",
			},
			{
				ID: "database.vault", Section: "database", Status: doctor.StatusWarn,
				Message: "vault not configured", Fix: "set HYPOMNEMA_VAULT_KEYS",
			},
		},
	}

	var human bytes.Buffer
	require.NoError(t, doctor.FormatHuman(&human, report))
	out := human.String()
	assert.Contains(t, out, "◆ Control plane")
	assert.Contains(t, out, "ok    binary v1.2.3")
	assert.Contains(t, out, "◆ Database & Vault")
	assert.Contains(t, out, "FAIL  schema outdated")
	assert.Contains(t, out, "      fix: hypomnema migrate")
	assert.Contains(t, out, "warn  vault not configured")
	assert.Contains(t, out, "1 problem, 1 warning.")

	var raw bytes.Buffer
	require.NoError(t, doctor.FormatJSON(&raw, report))

	var decoded doctor.Report
	require.NoError(t, json.Unmarshal(raw.Bytes(), &decoded))
	assert.Equal(t, report.Version, decoded.Version)
	assert.Equal(t, report.Status, decoded.Status)
	assert.Equal(t, report.Problems, decoded.Problems)
	assert.Len(t, decoded.Checks, 3)
}

func TestCoordinatorSyncPermissionDeniedWarnsInsteadOfFail(t *testing.T) {
	t.Parallel()

	opts := healthyOptions(t, http.StatusNoContent)
	opts.CoordinatorSync = func(context.Context) (coordinatorsync.Status, error) {
		return coordinatorsync.Status{PiInstalled: ""}, nil
	}
	opts.Stat = func(string) (os.FileInfo, error) {
		return nil, fs.ErrPermission
	}
	opts.ListNodes = func(context.Context) ([]orchestration.Node, error) {
		return []orchestration.Node{
			{
				Name: "node-a", Status: orchestration.NodeActive, Connected: true,
				System: orchestration.SystemInfo{DaemonVersion: "v1.2.3"},
			},
			{Name: "node-old", Status: orchestration.NodeDeleted, Connected: false},
		}, nil
	}

	report := doctor.Run(t.Context(), opts)

	assert.True(t, report.OK)
	assert.Equal(t, 0, report.Problems)
	syncCheck := findCheck(t, report, "coordinator.sync")
	assert.Equal(t, doctor.StatusWarn, syncCheck.Status)
	assert.Contains(t, syncCheck.Message, "without root")

	fleetCheck := findCheck(t, report, "nodes.fleet")
	assert.Equal(t, doctor.StatusOK, fleetCheck.Status)
	assert.Equal(t, "1/1 nodes connected and current", fleetCheck.Message)
}
