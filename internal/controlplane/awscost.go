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
