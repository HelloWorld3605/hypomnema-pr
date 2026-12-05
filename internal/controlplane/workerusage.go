package controlplane

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
)

// workerUsage records a native agy worker's turns (issue #2118). A stub until the implementation.
type workerUsage struct {
	gateway    *modelgateway.Service
	providerOf egress.ProviderOf
}

// Record is a stub: it records nothing.
func (w workerUsage) Record(context.Context, nodeapi.WorkerUsage) error { return nil }
