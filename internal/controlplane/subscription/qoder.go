package subscription

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Qoder (issue #1736): a Personal Access Token the owner pastes (`accounts add qoder <label> --token -`, or the
// Models page), each PAT an account as an OpenCode Go key is (opencode_go.go), with no login and nothing to refresh:
// 9router-go keeps a Qoder connection's PAT and exchanges it for a job token on use
// (internal/proxy/executor/qoder_credentials.go). Its list of models is the account's own, read signed from
// /algo/api/v2/model/list, Sonus and Cantus added when it leaves them out (internal/handlers/chat/live_catalog.go;
// OmniRoute #20351); its limits are its credits, from openapi's /api/v2/quota/usage
// (internal/handlers/dashboard/usage_providers.go fetchQoderUsageAt). The OAuth device login is left out.

// QoderRuntime is the runtime of a Qoder PAT's account (orchestration.QoderRuntime).
const QoderRuntime = orchestration.QoderRuntime

// Qoder is the Vendor for Qoder's Personal Access Tokens.
type Qoder struct {
	client *qoder.Client
}

// NewQoder returns the Vendor for Qoder PATs, calling Qoder at endpoints (its international deployment when zero).
func NewQoder(endpoints qoder.Endpoints, clock platform.Clock) *Qoder {
	if endpoints == (qoder.Endpoints{}) {
		endpoints = qoder.International
	}

	return &Qoder{client: qoder.New(&http.Client{Timeout: limitsTimeout}, endpoints, clock.Now)}
}

// setTransport puts the vendor's calls behind the egress transport (issue #1825).
func (q *Qoder) setTransport(rt http.RoundTripper) { q.client.SetTransport(rt) }

// Runtime implements Vendor.
func (*Qoder) Runtime() string { return QoderRuntime }

// RefreshLead implements Vendor: a PAT does not end here; its job token is the client's business.
func (*Qoder) RefreshLead() time.Duration { return 0 }

// RefreshSpacing implements Vendor.
func (*Qoder) RefreshSpacing() time.Duration { return 0 }

// Begin implements Vendor: the account is a PAT the owner pastes, never a login.
func (*Qoder) Begin(context.Context) (*Attempt, error) {
	return nil, fmt.Errorf("%w: a Qoder account is a Personal Access Token; add it with `accounts add %s <label> "+
		"--token -`", ErrUnknownVendor, QoderRuntime)
}

// Refresh implements Vendor: a PAT has nothing to refresh; `accounts refresh` reads the account again instead
// (Service.Reread).
func (*Qoder) Refresh(context.Context, vault.Payload) (vault.Refreshed, error) {
	return vault.Refreshed{}, errors.New("a Qoder PAT is not refreshed")
}

// Identify implements Vendor: a PAT names nobody until it is exchanged.
func (*Qoder) Identify(context.Context, vault.Payload) (Identity, error) { return Identity{}, nil }

// Models implements ModelLister with the account's own list, each model with its window, largest output and full
// name.
func (q *Qoder) Models(ctx context.Context, token Token) ([]ServedModel, error) {
	creds, err := q.credentials(ctx, token)
	if err != nil {
		return nil, err
	}

	models, err := q.client.Models(ctx, creds)
	if err != nil {
		return nil, err
	}

	served := make([]ServedModel, 0, len(models))
	for _, m := range models {
		served = append(served, ServedModel{
			Name: m.Key, Remaining: -1, Window: m.Window, Output: m.Output, DisplayName: m.DisplayName,
		})
	}

	return sortedModels(served), nil
}

// Limits implements LimitReader with the account's credits: each pool, used out of its total, and when it ends.
func (q *Qoder) Limits(ctx context.Context, token Token) ([]Window, error) {
	creds, err := q.credentials(ctx, token)
	if err != nil {
		return nil, err
	}

	pools, err := q.client.Quota(ctx, creds)
	if err != nil {
		var refused *qoder.RefusedError
		if errors.As(err, &refused) {
			return nil, &limitsRefusedError{status: refused.Status, said: refused.Message}
		}

		return nil, err
	}

	windows := make([]Window, 0, len(pools))
	for _, p := range pools {
		windows = append(windows, Window{Name: p.Name, UsedPercent: percent(p.UsedPercent), ResetsAt: p.ResetsAt})
	}

	return windows, nil
}

// credentials are the account's job token and user, a refused PAT a refusal of the limits' kind.
func (q *Qoder) credentials(ctx context.Context, token Token) (qoder.Creds, error) {
	creds, err := q.client.Credentials(ctx, token.AccessToken)

	var refused *qoder.RefusedError
	if errors.As(err, &refused) {
		return qoder.Creds{}, &limitsRefusedError{status: refused.Status, said: refused.Message}
	}

	return creds, err
}
