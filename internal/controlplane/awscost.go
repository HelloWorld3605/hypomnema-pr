package controlplane

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting/awscost"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// awsCostAccounts finds the account an AWS Connection ("aws:<label>") reads for the alerting layer's AWS cost source
// (issue #1757): the account the Connection's role belongs to, and the role's session, as a machine provider takes
// it (machines.go).
type awsCostAccounts struct {
	svc   *orchestration.Service
	roles Roles
}

func (a awsCostAccounts) Account(ctx context.Context, connection string) (awscost.Account, error) {
	label, ok := roleRef(connection)
	if !ok {
		return awscost.Account{}, fmt.Errorf("%w: %q is not a Connection of the AWS Integration, such as aws:main-read",
			orchestration.ErrInvalid, connection)
	}

	conn, err := a.svc.ConnectionOf(ctx, integration.AWSID, label)
	if err != nil {
		return awscost.Account{}, err
	}

	return awscost.Account{ID: conn.Account, Credentials: a.roles(label)}, nil
}

// alertingDirectory checks the Connection and the Bot the owner names for an alerting source (issue #1757): the
// Connection must be one the control plane holds, the Bot one that exists.
type alertingDirectory struct {
	svc *orchestration.Service
}

func (d alertingDirectory) Connection(ctx context.Context, integration, label string) error {
	_, err := d.svc.ConnectionOf(ctx, integration, label)

	return err
}

func (d alertingDirectory) Bot(ctx context.Context, id string) error {
	_, err := d.svc.GetBot(ctx, id)

	return err
}
