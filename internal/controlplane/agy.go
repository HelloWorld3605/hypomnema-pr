package controlplane

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/nodeapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Antigravity through the official agy CLI on the nodes (issue #1867), wired here: each provider's mode from
// orchestration, the nodes that may run agy, the agy stream nodeapi holds, and the account's token pair from the
// subscriptions. The nodes are the egress pool's: connected (drained or not, issue #1945) and left in the pool by the owner (issue #1825).

// agyNodes is the gateway's side of the nodes.
type agyNodes struct {
	svc   *orchestration.Service
	nodes *nodeapi.Server
}

var _ modelgateway.AgyNodes = agyNodes{}

// Mode is a provider's mode; agy when the owner never switched it.
func (a agyNodes) Mode(ctx context.Context, provider string) (string, error) {
	return a.svc.AntigravityModeOf(ctx, provider)
}

// Nodes are the nodes that may run agy now, in the egress pool's order.
func (a agyNodes) Nodes(ctx context.Context) ([]string, error) {
	nodes, err := a.svc.EgressNodes(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]string, 0, len(nodes))

	for _, n := range nodes {
		if n.InPool && a.nodes.Online(n.ID) {
			out = append(out, n.ID)
		}
	}

	return out, nil
}

// Open opens an agy stream on a node.
func (a agyNodes) Open(ctx context.Context, nodeID string) (modelgateway.AgyStream, error) {
	stream, err := a.nodes.OpenAgy(ctx, nodeID)
	if err != nil {
		return nil, err
	}

	return stream, nil
}

// AgyCredentials gives the gateway an Antigravity account's token pair for agy.
func (g gatewayAccounts) AgyCredentials(ctx context.Context, accountID string) (nodeproto.AgyCredentials, error) {
	creds, err := g.subs.AgyCredentials(ctx, accountID)
	if err != nil {
		_, err = accountToken(subscription.Token{}, err)
	}

	return creds, err
}

var _ modelgateway.AgyCredentials = gatewayAccounts{}

// agyUsage reads an Antigravity account's quota with `agy -p /usage` on a node, while its provider is on agy.
type agyUsage struct {
	agyNodes

	subs       *subscription.Service
	providerOf egress.ProviderOf
	logger     *slog.Logger
}

var _ subscription.AgyUsage = agyUsage{}

// ReadUsage asks the nodes in turn; a node without agy, or busy, is passed over.
func (u agyUsage) ReadUsage(ctx context.Context, accountID string) ([]byte, bool, error) {
	provider, err := u.providerOf(ctx, "antigravity")
	if err != nil {
		return nil, false, err
	}

	if provider == "" {
		return nil, false, nil
	}

	mode, err := u.Mode(ctx, provider)
	if err != nil {
		return nil, false, err
	}

	if mode != orchestration.AntigravityAgy {
		return nil, false, nil
	}

	creds, err := u.subs.AgyCredentials(ctx, accountID)
	if err != nil {
		return nil, true, err
	}

	nodes, err := u.Nodes(ctx)
	if err != nil {
		return nil, true, err
	}

	req := nodeproto.AgyRequest{Kind: nodeproto.AgyUsage, AccountID: accountID, Credentials: creds}

	for _, node := range nodes {
		ev, err := u.readOn(ctx, node, req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, true, ctx.Err()
			}

			u.logger.WarnContext(ctx, "a node could not read an Antigravity quota", slog.String("node_id", node),
				slog.String("error", err.Error()))

			continue
		}

		switch {
		case ev.Kind == nodeproto.AgyUsageRead:
			return ev.Usage, true, nil
		case ev.Kind == nodeproto.AgyFailed && ev.Error != nil &&
			(ev.Error.Kind == nodeproto.AgyErrUnavailable || ev.Error.Kind == nodeproto.AgyErrBusy):
			continue
		case ev.Kind == nodeproto.AgyFailed && ev.Error != nil:
			return nil, true, &subscription.AgyUsageError{Kind: ev.Error.Kind, Message: ev.Error.Message}
		}
	}

	return nil, true, errors.New("no node can run agy to read the Antigravity quota")
}

func (u agyUsage) readOn(ctx context.Context, node string, req nodeproto.AgyRequest) (nodeproto.AgyEvent, error) {
	stream, err := u.Open(ctx, node)
	if err != nil {
		return nodeproto.AgyEvent{}, err
	}
	defer stream.Close()

	if err := stream.Send(ctx, req); err != nil {
		return nodeproto.AgyEvent{}, err
	}

	ev, err := stream.Next(ctx)
	if err != nil {
		return nodeproto.AgyEvent{}, fmt.Errorf("reading the node's answer: %w", err)
	}

	return ev, nil
}
