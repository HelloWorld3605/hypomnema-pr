package clientapi

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/machines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// ListNodes returns the nodes.
func (s *Server) ListNodes(ctx context.Context, _ openapi.ListNodesRequestObject,
) (openapi.ListNodesResponseObject, error) {
	nodes, err := s.svc.ListNodes(ctx)
	if err != nil {
		return nil, err
	}

	out := openapi.ListNodes200JSONResponse{Data: make([]openapi.Node, 0, len(nodes))}
	for _, n := range nodes {
		out.Data = append(out.Data, toNode(n))
	}

	return out, nil
}

// CreateNode adds a node and answers with its first token, shown only here.
func (s *Server) CreateNode(ctx context.Context, req openapi.CreateNodeRequestObject,
) (openapi.CreateNodeResponseObject, error) {
	if provider := val(req.Body.Provider); provider != "" {
		return s.createMachine(ctx, provider, req.Body)
	}

	if val(req.Body.Region) != "" || val(req.Body.Size) != "" || val(req.Body.Device) != "" {
		return nil, fmt.Errorf("%w: a region, a size or a device needs a provider", orchestration.ErrInvalid)
	}

	n, token, err := s.svc.AddNode(ctx, req.Body.Name, val(req.Body.MaxDispatches))
	if err != nil {
		return nil, err
	}

	return openapi.CreateNode201JSONResponse{Node: toNode(n), Token: &token}, nil
}

// createMachine asks a provider for the node's machine. When the provider
// refuses after the node was recorded, the node is answered as it is listed:
// failed, with the reason.
func (s *Server) createMachine(ctx context.Context, provider string, body *openapi.NewNode,
) (openapi.CreateNodeResponseObject, error) {
	if s.machines == nil {
		return nil, fmt.Errorf("%w: this control plane creates no machines", orchestration.ErrInvalid)
	}

	n, err := s.machines.Create(ctx, machines.NewMachine{
		Name: body.Name, Provider: provider, Region: val(body.Region), Size: val(body.Size),
		MaxDispatches: val(body.MaxDispatches), Device: string(val(body.Device)),
	})
	if err != nil && n.Machine == nil {
		return nil, err
	}

	return openapi.CreateNode201JSONResponse{Node: toNode(n)}, nil
}

// StopNodeMachine turns a provider's machine off.
func (s *Server) StopNodeMachine(ctx context.Context, req openapi.StopNodeMachineRequestObject,
) (openapi.StopNodeMachineResponseObject, error) {
	n, err := s.power(ctx, req.NodeId, false)
	if err != nil {
		return nil, err
	}

	return openapi.StopNodeMachine200JSONResponse(toNode(n)), nil
}

// StartNodeMachine turns a stopped machine on.
func (s *Server) StartNodeMachine(ctx context.Context, req openapi.StartNodeMachineRequestObject,
) (openapi.StartNodeMachineResponseObject, error) {
	n, err := s.power(ctx, req.NodeId, true)
	if err != nil {
		return nil, err
	}

	return openapi.StartNodeMachine200JSONResponse(toNode(n)), nil
}

// power stops or starts a machine. When the change was recorded and the
// provider did not act yet, the node is answered as it is: between the two,
// with the reason.
func (s *Server) power(ctx context.Context, nodeID string, on bool) (orchestration.Node, error) {
	if s.machines == nil {
		return orchestration.Node{}, fmt.Errorf("%w: this control plane creates no machines", orchestration.ErrInvalid)
	}

	change := s.machines.Stop
	if on {
		change = s.machines.Start
	}

	n, err := change(ctx, nodeID)
	if err != nil && n.Machine == nil {
		return orchestration.Node{}, err
	}

	return n, nil
}

// ListMachineProviders returns the machine providers, which hold no secret,
// each with how many machines it has.
func (s *Server) ListMachineProviders(ctx context.Context, _ openapi.ListMachineProvidersRequestObject,
) (openapi.ListMachineProvidersResponseObject, error) {
	providers, err := s.svc.ListMachineProviders(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]openapi.MachineProvider, 0, len(providers))

	for _, p := range providers {
		nodes, err := s.svc.ListMachinesOfProvider(ctx, p.ID)
		if err != nil {
			return nil, err
		}

		out = append(out, openapi.MachineProvider{
			Id: p.ID, Name: p.Name, Kind: openapi.MachineProviderKind(p.Kind), Region: p.Region, Size: p.Size,
			MaxMachines: p.MaxMachines, Machines: len(nodes),
		})
	}

	return openapi.ListMachineProviders200JSONResponse{Data: out}, nil
}

// UpdateNode renames a node, or changes its cap or its reserve (issue #731).
func (s *Server) UpdateNode(ctx context.Context, req openapi.UpdateNodeRequestObject,
) (openapi.UpdateNodeResponseObject, error) {
	if req.Body.Name == nil && req.Body.MaxDispatches == nil && req.Body.Reserved == nil {
		return nil, fmt.Errorf("%w: name a node's new name, cap or reserve", orchestration.ErrInvalid)
	}

	// One change, checked whole before anything is written (PR #759).
	change := orchestration.NodeChange{Name: req.Body.Name, MaxDispatches: req.Body.MaxDispatches}
	if r := req.Body.Reserved; r != nil {
		change.ReservedCPUMillis, change.ReservedMemoryBytes = &r.CpuMillis, &r.MemoryBytes
	}

	n, err := s.svc.UpdateNode(ctx, req.NodeId, change)
	if err != nil {
		return nil, err
	}

	return openapi.UpdateNode200JSONResponse(toNode(n)), nil
}

// RemoveNode takes a node out of the registry.
func (s *Server) RemoveNode(ctx context.Context, req openapi.RemoveNodeRequestObject,
) (openapi.RemoveNodeResponseObject, error) {
	remove := s.svc.RemoveNode
	if s.machines != nil {
		remove = s.machines.Remove
	}

	if err := remove(ctx, req.NodeId); err != nil {
		return nil, err
	}

	return openapi.RemoveNode204Response{}, nil
}

// DrainNode stops new work on a node.
func (s *Server) DrainNode(ctx context.Context, req openapi.DrainNodeRequestObject,
) (openapi.DrainNodeResponseObject, error) {
	if err := s.svc.DrainNode(ctx, req.NodeId); err != nil {
		return nil, err
	}

	n, err := s.svc.GetNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	return openapi.DrainNode200JSONResponse(toNode(n)), nil
}

// ResumeNode lets a node take new work again.
func (s *Server) ResumeNode(ctx context.Context, req openapi.ResumeNodeRequestObject,
) (openapi.ResumeNodeResponseObject, error) {
	if err := s.svc.ResumeNode(ctx, req.NodeId); err != nil {
		return nil, err
	}

	n, err := s.svc.GetNode(ctx, req.NodeId)
	if err != nil {
		return nil, err
	}

	return openapi.ResumeNode200JSONResponse(toNode(n)), nil
}
