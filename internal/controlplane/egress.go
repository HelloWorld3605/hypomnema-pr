package controlplane

import (
	"context"
	"net"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The model gateway's node egress pool (issue #1825), wired here: the resolver over orchestration, the node
// tunnel of nodeapi, and the loopback proxy the OpenCode Free relay dials.

// egressRuntimeKinds maps an account's runtime to the kind of the provider its switch belongs to.
var egressRuntimeKinds = map[string]string{
	"claude":        profilestore.ProviderClaudeSubscription,
	"codex":         profilestore.ProviderCodexSubscription,
	"antigravity":   profilestore.ProviderAntigravitySubscription,
	"opencode_go":   profilestore.ProviderOpenCodeGo,
	"opencode_free": profilestore.ProviderOpenCodeFree,
	"openrouter":    profilestore.ProviderOpenRouter,
	"qoder":         profilestore.ProviderQoder,
}

// egressRuntimeForKind is the runtime whose accounts a provider of the kind serves, empty for a free provider.
func egressRuntimeForKind(kind string) string {
	for runtime, k := range egressRuntimeKinds {
		if k == kind {
			return runtime
		}
	}

	return ""
}

// egressProviderOf names the provider a runtime's accounts belong to: the first of its kind the owner keeps, which
// is the one its card shows.
func egressProviderOf(svc *orchestration.Service) egress.ProviderOf {
	return func(ctx context.Context, runtime string) (string, error) {
		kind, ok := egressRuntimeKinds[runtime]
		if !ok {
			return "", nil
		}

		providers, err := svc.Profiles().ListProviders(ctx)
		if err != nil {
			return "", err
		}

		for _, p := range providers {
			if p.Kind == kind {
				return p.Name, nil
			}
		}

		return "", nil
	}
}

// egressAccountDialer is the subscription service's egress: the account's node when its provider's pool is on, the
// control plane's own address otherwise.
type egressAccountDialer struct {
	resolver *egress.Resolver
}

// DialAccount opens addr for an account: through its node when it has one.
func (d egressAccountDialer) DialAccount(
	ctx context.Context, accountID, network, addr string,
) (net.Conn, error) {
	node, err := d.resolver.NodeForAccountID(ctx, accountID)
	if err != nil {
		return nil, err
	}

	if node == "" {
		return (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, network, addr)
	}

	return d.resolver.Dial(ctx, node, addr)
}
