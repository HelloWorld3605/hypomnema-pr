package controlplane

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os/user"
	"path/filepath"
	"sync"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/controlplane/selfupdate"
)

// coordinatorSyncBridge connects coordinatorsync, agentclis and control.sock so the control plane syncs coordinator
// files and pi at startup when writable, accepts reports from the root helper over control.sock, and exposes current
// drift status to the Machines page and `nodes clis` (issue #1813).
type coordinatorSyncBridge struct {
	enabled bool
	opts    coordinatorsync.Options
	clis    *agentclis.Service
	logger  *slog.Logger

	mu     sync.Mutex
	report *coordinatorsync.Status
}

func newCoordinatorSyncBridge(cfg Config, clis *agentclis.Service, logger *slog.Logger) *coordinatorSyncBridge {
	cpUser := ""
	if cur, err := user.Current(); err == nil {
		cpUser = cur.Username
	}

	cpHome := ""
	if cfg.Database.Path != "" {
		cpHome = filepath.Dir(filepath.Dir(cfg.Database.Path))
	}

	return &coordinatorSyncBridge{
		enabled: len(cfg.CoordinatorCommand) > 0,
		opts: coordinatorsync.Options{
			ControlPlaneUser: cpUser,
			ControlPlaneHome: cpHome,
			Logger:           logger,
		},
		clis:   clis,
		logger: logger,
	}
}

// SyncAtStartup attempts to sync embedded coordinator files and pi when the control plane starts. On EACCES/EPERM
// it logs the one-line fix command and lets Status surface the drift on the Machines page instead of failing silently.
func (b *coordinatorSyncBridge) SyncAtStartup(ctx context.Context) {
	if !b.enabled {
		return
	}

	fileRes, err := coordinatorsync.SyncFiles(ctx, b.opts)
	if err != nil {
		b.logger.WarnContext(ctx, "coordinator file sync failed at startup",
			slog.String("event", "coordinatorsync.startup_failed"),
			slog.String("error", err.Error()))
	}

	target, err := b.clis.PiTarget(ctx)
	if err != nil {
		b.logger.WarnContext(ctx, "reading pi target failed at startup",
			slog.String("event", "coordinatorsync.pi_target_failed"),
			slog.String("error", err.Error()))

		return
	}

	var piPermDenied bool

	if target.Version != "" {
		piRes, piErr := coordinatorsync.SyncPi(ctx, b.opts, target)
		if piRes.Passed != "" {
			b.clis.RecordHostPassed(ctx, agentclis.Pi, piRes.Passed)
		}

		if piErr != nil {
			if errors.Is(piErr, fs.ErrPermission) {
				piPermDenied = true
			} else {
				b.logger.WarnContext(ctx, "pi sync failed at startup",
					slog.String("event", "coordinatorsync.pi_startup_failed"),
					slog.String("wanted", target.Version),
					slog.String("error", piErr.Error()))
			}
		}
	}

	if len(fileRes.OutOfDate) > 0 || piPermDenied {
		b.logger.WarnContext(ctx, "coordinator files or pi need elevated privileges to sync",
			slog.String("event", "coordinatorsync.elevation_needed"),
			slog.Int("out_of_date_files", len(fileRes.OutOfDate)),
			slog.String("fix_command", b.opts.FixCommand()))
	}
}

// Target answers GET /coordinator/sync on control.sock.
func (b *coordinatorSyncBridge) Target(ctx context.Context) (selfupdate.CoordinatorSyncTarget, error) {
	target, err := b.clis.PiTarget(ctx)
	if err != nil {
		return selfupdate.CoordinatorSyncTarget{}, err
	}

	return selfupdate.CoordinatorSyncTarget{
		On:      target.On,
		Version: target.Version,
		URL:     target.URL,
		SHA512:  target.SHA512,
		Size:    target.Size,
		Retry:   target.Retry,
	}, nil
}

// Report handles POST /coordinator/sync from the privileged root helper.
func (b *coordinatorSyncBridge) Report(ctx context.Context, rep selfupdate.CoordinatorSyncReport) {
	if rep.PiPassed != "" {
		b.clis.RecordHostPassed(ctx, agentclis.Pi, rep.PiPassed)
	}

	cp := coordinatorsync.Status{
		PiInstalled:    rep.PiInstalled,
		PiWanted:       rep.PiWanted,
		PiError:        rep.PiError,
		PiTries:        rep.PiTries,
		PiRetryAt:      rep.PiRetryAt,
		OutOfDateFiles: append([]string(nil), rep.OutOfDateFiles...),
	}

	b.mu.Lock()
	b.report = &cp
	b.mu.Unlock()
}

// Status returns the current coordinator sync and drift status, or nil when no coordinator is configured.
func (b *coordinatorSyncBridge) Status(ctx context.Context) *coordinatorsync.Status {
	if !b.enabled {
		return nil
	}

	target, _ := b.clis.PiTarget(ctx)

	b.mu.Lock()
	rep := b.report
	b.mu.Unlock()

	st := coordinatorsync.ReadStatus(b.opts, target, rep)

	return &st
}
