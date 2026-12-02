package controlplane

import (
	"context"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// decisionSettings is what the Decisions page shows and changes (issue #1751): the gateway's decision order and
// counts, and its decision models' state and decisions, which the gateway's server keeps while it runs.
type decisionSettings struct {
	*modelgateway.Service

	server *modelgateway.Server
}

func (d decisionSettings) DecisionModels(ctx context.Context) ([]modelgateway.DecisionModel, error) {
	return d.server.DecisionModels(ctx)
}

func (d decisionSettings) Decide(ctx context.Context, raw []byte) (modelgateway.DecisionAnswer, error) {
	return d.server.Decide(ctx, raw)
}
