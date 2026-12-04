package clientapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	gatewayegress "github.com/kl3inIT/hypomnema/internal/controlplane/egress"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// The model gateway's node egress pool, for the Models and Machines pages (issue #1825): the per-provider switch, the
// nodes in the pool, each account's binding, and the test that answers the address a provider would see.

// GatewayEgress is the part of the egress resolver the API needs.
type GatewayEgress interface {
	Test(ctx context.Context, accountID string) (gatewayegress.EgressIP, error)
}

// WithGatewayEgress wires the egress test.
func (s *Server) WithGatewayEgress(e GatewayEgress) *Server {
	s.gatewayEgress = e

	return s
}

// providerKindRuntime is the runtime a provider kind's accounts use, for turning a provider's switch off.
var providerKindRuntime = map[string]string{
	profilestore.ProviderClaudeSubscription:      "claude",
	profilestore.ProviderCodexSubscription:       "codex",
	profilestore.ProviderAntigravitySubscription: "antigravity",
	profilestore.ProviderOpenCodeGo:              "opencode_go",
	profilestore.ProviderOpenRouter:              "openrouter",
	profilestore.ProviderQoder:                   "qoder",
}

// GetGatewayEgress is the pool's switches and nodes.
func (s *Server) GetGatewayEgress(ctx context.Context, _ openapi.GetGatewayEgressRequestObject,
) (openapi.GetGatewayEgressResponseObject, error) {
	state, err := s.gatewayEgressState(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.GetGatewayEgress200JSONResponse(state), nil
}

// SetGatewayEgressProvider turns one provider's pool on or off; off sends its accounts direct.
func (s *Server) SetGatewayEgressProvider(ctx context.Context, req openapi.SetGatewayEgressProviderRequestObject,
) (openapi.SetGatewayEgressProviderResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: the switch is missing", orchestration.ErrInvalid)
	}

	p, err := s.svc.Profiles().GetProvider(ctx, req.Provider)
	if errors.Is(err, orchestration.ErrNotFound) {
		return nil, fmt.Errorf("%w: provider %s", orchestration.ErrNotFound, req.Provider)
	}

	if err != nil {
		return nil, err
	}

	if err := s.svc.SetEgressEnabled(ctx, p.Name, providerKindRuntime[p.Kind], req.Body.Enabled); err != nil {
		return nil, err
	}

	state, err := s.gatewayEgressState(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetGatewayEgressProvider200JSONResponse(state), nil
}

// SetGatewayAntigravityMode serves an Antigravity provider's turns by agy on the nodes or by the direct call
// (issue #1867). The accounts and their sign-in are the same in both.
func (s *Server) SetGatewayAntigravityMode(ctx context.Context, req openapi.SetGatewayAntigravityModeRequestObject,
) (openapi.SetGatewayAntigravityModeResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: the mode is missing", orchestration.ErrInvalid)
	}

	p, err := s.svc.Profiles().GetProvider(ctx, req.Provider)
	if errors.Is(err, orchestration.ErrNotFound) {
		return nil, fmt.Errorf("%w: provider %s", orchestration.ErrNotFound, req.Provider)
	}

	if err != nil {
		return nil, err
	}

	if p.Kind != profilestore.ProviderAntigravitySubscription {
		return nil, fmt.Errorf("%w: %s is not an Antigravity provider", orchestration.ErrInvalid, p.Name)
	}

	if err := s.svc.SetAntigravityMode(ctx, p.Name, string(req.Body.Mode)); err != nil {
		return nil, err
	}

	state, err := s.gatewayEgressState(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetGatewayAntigravityMode200JSONResponse(state), nil
}

// SetGatewayEgressNode leaves a node in or out of the pool.
func (s *Server) SetGatewayEgressNode(ctx context.Context, req openapi.SetGatewayEgressNodeRequestObject,
) (openapi.SetGatewayEgressNodeResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: the switch is missing", orchestration.ErrInvalid)
	}

	if err := s.svc.SetNodeEgress(ctx, req.NodeId, req.Body.Enabled); err != nil {
		return nil, err
	}

	state, err := s.gatewayEgressState(ctx)
	if err != nil {
		return nil, err
	}

	return openapi.SetGatewayEgressNode200JSONResponse(state), nil
}

// BindAccountEgress fixes an account to a node, or returns it to automatic assignment when the node is empty.
func (s *Server) BindAccountEgress(ctx context.Context, req openapi.BindAccountEgressRequestObject,
) (openapi.BindAccountEgressResponseObject, error) {
	if req.Body == nil {
		return nil, fmt.Errorf("%w: the node is missing", orchestration.ErrInvalid)
	}

	a, err := s.svc.AccountEgress(ctx, req.AccountId)
	if err != nil {
		return nil, err
	}

	node := req.Body.NodeId
	if node != "" {
		nodes, err := s.svc.EgressNodes(ctx)
		if err != nil {
			return nil, err
		}

		var found bool

		for _, n := range nodes {
			if n.ID == node {
				found = true

				break
			}
		}

		if !found {
			return nil, fmt.Errorf("%w: node %s", orchestration.ErrNotFound, node)
		}
	}

	if err := s.svc.BindAccountEgress(ctx, a.AccountID, node, node != ""); err != nil {
		return nil, err
	}

	account, err := s.account(ctx, a.AccountID)
	if err != nil {
		return nil, err
	}

	return openapi.BindAccountEgress200JSONResponse(account), nil
}

// TestAccountEgress asks the address a provider would see for this account, through its node.
func (s *Server) TestAccountEgress(ctx context.Context, req openapi.TestAccountEgressRequestObject,
) (openapi.TestAccountEgressResponseObject, error) {
	if s.gatewayEgress == nil {
		return nil, fmt.Errorf("%w: the egress pool is not wired", orchestration.ErrUnavailable)
	}

	got, err := s.gatewayEgress.Test(ctx, req.AccountId)
	if err != nil {
		if errors.Is(err, orchestration.ErrNotFound) {
			return nil, err
		}

		return nil, fmt.Errorf("%w: %w", orchestration.ErrUnavailable, err)
	}

	out := openapi.GatewayEgressTest{Ip: got.IP, ElapsedMs: int(got.Elapsed / time.Millisecond)}
	if got.NodeID != "" {
		out.NodeId = &got.NodeID
	}

	if got.Node != "" {
		out.Node = &got.Node
	}

	return openapi.TestAccountEgress200JSONResponse(out), nil
}

// gatewayEgressState is every provider's switch and every node's place in the pool.
func (s *Server) gatewayEgressState(ctx context.Context) (openapi.GatewayEgress, error) {
	providers, err := s.svc.Profiles().ListProviders(ctx)
	if err != nil {
		return openapi.GatewayEgress{}, err
	}

	switches, err := s.svc.EgressProviders(ctx)
	if err != nil {
		return openapi.GatewayEgress{}, err
	}

	state := openapi.GatewayEgress{Providers: make([]openapi.GatewayEgressProvider, 0, len(providers)),
		Nodes: []openapi.GatewayEgressNode{}}

	on := make(map[string]bool, len(switches))
	for _, sw := range switches {
		on[sw.Provider] = sw.Enabled
	}

	modes, err := s.svc.AntigravityModes(ctx)
	if err != nil {
		return openapi.GatewayEgress{}, err
	}

	for _, p := range providers {
		out := openapi.GatewayEgressProvider{Provider: p.Name, Enabled: on[p.Name]}

		if p.Kind == profilestore.ProviderAntigravitySubscription {
			// A provider never switched runs agy (issue #1867).
			mode := openapi.GatewayEgressProviderAntigravityModeAgy
			if modes[p.Name] == orchestration.AntigravityDirect {
				mode = openapi.GatewayEgressProviderAntigravityModeDirect
			}

			out.AntigravityMode = &mode
		}

		state.Providers = append(state.Providers, out)
	}

	nodes, err := s.svc.EgressNodes(ctx)
	if err != nil {
		return openapi.GatewayEgress{}, err
	}

	for _, n := range nodes {
		state.Nodes = append(state.Nodes, openapi.GatewayEgressNode{
			Id: n.ID, Name: n.Name, InPool: n.InPool, Active: n.Active, Connected: n.Connected, Bound: n.Bound,
		})
	}

	return state, nil
}

// applyAccountEgress gives an account's API shape the node it leaves through, when it is bound.
func applyAccountEgress(out *openapi.Account, accountID string, bindings map[string]orchestration.AccountEgress) {
	if binding, ok := bindings[accountID]; ok {
		setAccountEgress(out, binding)
	}
}

// setAccountEgress gives an account's API shape its egress binding (issue #1825).
func setAccountEgress(out *openapi.Account, binding orchestration.AccountEgress) {
	if binding.NodeID != "" {
		node := binding.NodeID
		out.EgressNodeId = &node
	}

	if binding.Pinned {
		pinned := true
		out.EgressPinned = &pinned
	}
}

var _ GatewayEgress = (*gatewayegress.Resolver)(nil)
