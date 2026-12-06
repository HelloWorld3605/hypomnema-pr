package controlplane

import (
	"context"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// workerUsage records the turns of a worker that calls its model from its node, the native agy worker (issue
// #2118), as the model gateway's usage rows, so the Usage page, the accounts' and the models' shares count them as
// they count the gateway's own Antigravity requests (#2001). The row names the provider the account's runtime belongs
// to, as the gateway names it for its own agy turns.
type workerUsage struct {
	gateway    *modelgateway.Service
	providerOf egress.ProviderOf
}

// defaultAgyProvider is the Antigravity subscription's provider as migration 00027 made it, for an owner who keeps
// none of its kind.
const defaultAgyProvider = "antigravity-subscription"

// Record writes the turn, once.
func (w workerUsage) Record(ctx context.Context, u nodeapi.WorkerUsage) error {
	provider, err := w.providerOf(ctx, u.AccountRuntime)
	if err != nil {
		return err
	}

	if provider == "" {
		provider = defaultAgyProvider
	}

	kind, _ := profilestore.KindForAccountRuntime(u.AccountRuntime)

	return w.gateway.RecordWorkerTurn(ctx, u.DispatchID, modelgateway.WorkerTurn{
		Turn: u.Turn.Turn, At: u.Turn.At, Duration: time.Duration(u.Turn.DurationMs) * time.Millisecond,
		Provider: provider, ProviderKind: kind, UpstreamModel: u.Model, AccountID: u.AccountID, Usage: u.Turn.Usage,
	})
}
