package controlplane

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os/user"
	"path/filepath"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/controlplane/doctor"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
)

// doctorCommand runs the read-only host and control plane diagnostic check (issue #511).
// It opens the SQLite database read-only (never creating or mutating it) so a missing or unmigrated database is
// reported as a failing check rather than aborting the rest of the report.
func doctorCommand(ctx context.Context, cfg Config, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	asJSON := fs.Bool("json", false, "output machine-readable JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return fmt.Errorf("%w: doctor [--json]", ErrUsage)
	}

	dataDir := ""
	if cfg.Database.Path != "" {
		dataDir = filepath.Dir(cfg.Database.Path)
	}

	opts := doctor.Options{
		Version:            platform.Version,
		HTTPAddr:           cfg.HTTPAddr,
		ControlSocketPath:  controlSocket(cfg.Database.Path),
		DataDir:            dataDir,
		VaultConfigured:    cfg.VaultKeys != nil,
		CoordinatorEnabled: len(cfg.CoordinatorCommand) > 0,
		ToolsDir:           filepath.Join(coordinatorsync.DefaultCoordinatorHome, "tools"),
	}

	db, dbErr := sqlite.OpenReadOnly(ctx, cfg.Database)
	if dbErr != nil {
		opts.DBReady = func(context.Context) error { return dbErr }
	} else {
		defer db.Close() //nolint:errcheck // Closing read-only handle at exit.

		readyFn := sqlite.Ready(db)
		schemaErr := orchestration.CheckSchema(ctx, db)

		opts.DBReady = func(pctx context.Context) error {
			if err := readyFn(pctx); err != nil {
				return err
			}

			return schemaErr
		}

		if schemaErr == nil {
			svc := orchestration.New(db, platform.SystemClock{}, platform.NewID,
				orchestration.WithGatewayKeys(modelgateway.Revocations{}))
			secrets := vault.New(db, platform.SystemClock{}, platform.NewID, cfg.VaultKeys, secretReferrers(svc))
			clis := agentclis.New(agentclis.Config{DB: db})

			opts.ListNodes = svc.ListNodes
			opts.AgentCLIsFleet = clis.Fleet
			opts.ListConnections = svc.ListConnections
			opts.ListSecrets = secrets.List
			opts.ListOpenAlerts = func(pctx context.Context) ([]alertingstore.Finding, error) {
				return svc.Alerting().ListOpen(pctx, "")
			}

			if opts.CoordinatorEnabled {
				cpUser := ""
				if cur, err := user.Current(); err == nil {
					cpUser = cur.Username
				}

				cpHome := ""
				if cfg.Database.Path != "" {
					cpHome = filepath.Dir(filepath.Dir(cfg.Database.Path))
				}

				opts.CoordinatorSync = func(pctx context.Context) (coordinatorsync.Status, error) {
					piTarget, _ := clis.PiTarget(pctx)

					return coordinatorsync.ReadStatus(coordinatorsync.Options{
						ControlPlaneUser: cpUser,
						ControlPlaneHome: cpHome,
					}, piTarget, nil), nil
				}
			}
		}
	}

	report := doctor.Run(ctx, opts)

	var writeErr error
	if *asJSON {
		writeErr = doctor.FormatJSON(stdout, report)
	} else {
		writeErr = doctor.FormatHuman(stdout, report)
	}

	if writeErr != nil {
		return writeErr
	}

	if !report.OK {
		return &doctor.ExitError{Code: 1}
	}

	return nil
}
