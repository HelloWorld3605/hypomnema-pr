package clientapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// Approvals and the answers an action of a Connection has (issue #154). Only
// the owner reads and answers them: an agent that could approve its own
// request would not be asking.

// Approvals records the owner's answer to a held request and lets the
// request, or its agent, know: the control plane's service proxy.
type Approvals interface {
	Decide(ctx context.Context, id string, approve bool, scope orchestration.ApprovalScope) (orchestration.Approval, error)
}

// WithApprovals sets the service proxy that holds requests for the owner.
func (s *Server) WithApprovals(a Approvals) *Server {
	s.approvals = a

	return s
}

var errNoApprovals = fmt.Errorf("%w: this control plane has no service proxy", orchestration.ErrUnavailable)

func toApproval(a orchestration.Approval) openapi.Approval {
	out := openapi.Approval{
		Id: a.ID, Integration: a.Integration, Label: a.Label, Action: a.Action, ActionName: a.ActionName,
		AskedBy: a.AskedBy, Title: a.Title, Payload: make([]openapi.ApprovalField, 0, len(a.Payload)),
		Status: openapi.ApprovalStatus(a.Status), Used: a.Used, CreatedAt: a.CreatedAt, DecidedAt: a.DecidedAt,
		DispatchId: opt(a.DispatchID), TaskId: opt(a.TaskID), RunId: opt(a.RunID), ChatId: opt(a.ChatID),
		RoutineId: opt(a.RoutineID), RoutineRunId: opt(a.RoutineRunID),
	}

	for _, f := range a.Payload {
		out.Payload = append(out.Payload, openapi.ApprovalField{Label: f.Label, Value: f.Value})
	}

	if a.Scope != "" {
		scope := openapi.ApprovalScope(a.Scope)
		out.Scope = &scope
	}

	return out
}

// opt is a string as an optional field: absent when empty.
func opt(s string) *string {
	if s == "" {
		return nil
	}

	return &s
}

// ListApprovals lists the requests that wait for, or had, the owner's answer.
func (s *Server) ListApprovals(ctx context.Context, req openapi.ListApprovalsRequestObject,
) (openapi.ListApprovalsResponseObject, error) {
	status := orchestration.ApprovalStatus("")
	if req.Params.Status != nil {
		status = orchestration.ApprovalStatus(*req.Params.Status)
	}

	all, err := s.svc.ListApprovals(ctx, orchestration.ApprovalFilter{
		Status: status, ChatID: val(req.Params.ChatId), TaskID: val(req.Params.TaskId),
		RoutineID: val(req.Params.RoutineId),
	})
	if err != nil {
		return nil, err
	}

	out := openapi.ListApprovals200JSONResponse{Data: make([]openapi.Approval, 0, len(all))}
	for _, a := range all {
		out.Data = append(out.Data, toApproval(a))
	}

	return out, nil
}

// DecideApproval records the owner's answer to one request.
func (s *Server) DecideApproval(ctx context.Context, req openapi.DecideApprovalRequestObject,
) (openapi.DecideApprovalResponseObject, error) {
	if s.approvals == nil {
		return nil, errNoApprovals
	}

	approve, scope := true, orchestration.ScopeOnce

	switch req.Body.Decision {
	case openapi.Approve:
	case openapi.ApproveSession:
		scope = orchestration.ScopeSession
	case openapi.ApproveRoutine:
		scope = orchestration.ScopeRoutine
	case openapi.Reject:
		approve = false
	default:
		return nil, fmt.Errorf("%w: answer approve, approve_session, approve_routine or reject", orchestration.ErrInvalid)
	}

	decided, err := s.approvals.Decide(ctx, req.ApprovalId, approve, scope)
	if err != nil {
		return nil, err
	}

	return openapi.DecideApproval200JSONResponse(toApproval(decided)), nil
}

func toConnectionAction(a serviceproxy.Action, set map[string]string, access orchestration.ConnectionAccess,
) openapi.ConnectionAction {
	policy := a.Default()
	if answer, ok := set[a.ID]; ok {
		policy = answer
	}

	got := access.Of(a.ID)

	return openapi.ConnectionAction{
		Id: a.ID, Service: a.Service, Name: a.Name, Text: a.Text, Kind: openapi.ConnectionActionKind(a.Kind),
		Policy: openapi.ActionPolicy(policy), Default: openapi.ActionPolicy(a.Default()),
		Access: openapi.ActionAccess(got.Access), Reason: opt(got.Reason),
	}
}

// connectionAccess is what a Connection's account can do, as last read; nothing for one that does not exist.
func (s *Server) connectionAccess(ctx context.Context, integration, label string,
) (orchestration.ConnectionAccess, error) {
	conn, err := s.svc.ConnectionOf(ctx, integration, label)
	if errors.Is(err, orchestration.ErrNotFound) {
		return orchestration.ConnectionAccess{}, nil
	}

	return conn.Access, err
}

// ListConnectionActions lists what agents may do with a Connection.
func (s *Server) ListConnectionActions(ctx context.Context, req openapi.ListConnectionActionsRequestObject,
) (openapi.ListConnectionActionsResponseObject, error) {
	out := openapi.ListConnectionActions200JSONResponse{Data: []openapi.ConnectionAction{}}

	catalog, ok := serviceproxy.CatalogIn(ctx, s.svc, req.Integration)
	if !ok {
		// An Integration that does not go through the proxy has no actions to answer for.
		return out, nil
	}

	set, err := s.svc.ActionPolicies(ctx, req.Integration, req.Label)
	if err != nil {
		return nil, err
	}

	access, err := s.connectionAccess(ctx, req.Integration, req.Label)
	if err != nil {
		return nil, err
	}

	actions := catalog.Listed()
	if req.Integration == serviceproxy.MCPID {
		if actions, err = s.mcpActions(ctx, req.Label); err != nil {
			return nil, err
		}
	}

	listed := map[string]bool{}

	for _, a := range actions {
		listed[a.ID] = true
		out.Data = append(out.Data, toConnectionAction(a, set, access))
	}

	// An Integration whose actions are named by the request (AWS) lists those the owner set an answer for.
	for _, id := range slices.Sorted(maps.Keys(set)) {
		if a, ok := catalog.Action(id); ok && !listed[id] {
			out.Data = append(out.Data, toConnectionAction(a, set, access))
		}
	}

	return out, nil
}

// SetConnectionAction sets the answer of one action of a Connection.
func (s *Server) SetConnectionAction(ctx context.Context, req openapi.SetConnectionActionRequestObject,
) (openapi.SetConnectionActionResponseObject, error) {
	var err error

	catalog, ok := serviceproxy.CatalogIn(ctx, s.svc, req.Integration)
	if !ok {
		return nil, fmt.Errorf("%w: %s does not go through the service proxy", orchestration.ErrInvalid, req.Integration)
	}

	action, ok := catalog.Action(req.Action)
	if req.Integration == serviceproxy.MCPID {
		// An MCP server's actions are its tools, as it lists them now (issue #1772).
		action, ok, err = s.mcpAction(ctx, req.Label, req.Action)
		if err != nil {
			return nil, err
		}
	}

	if !ok {
		return nil, fmt.Errorf("%w: %s has no action %s", orchestration.ErrNotFound, req.Integration, req.Action)
	}

	policy := string(req.Body.Policy)
	if policy == action.Default() {
		// The default is kept by keeping nothing: an action follows its default when that changes.
		policy = ""
	}

	if err = s.svc.SetActionPolicy(ctx, req.Integration, req.Label, action.ID, policy); err != nil {
		return nil, err
	}

	set, err := s.svc.ActionPolicies(ctx, req.Integration, req.Label)
	if err != nil {
		return nil, err
	}

	access, err := s.connectionAccess(ctx, req.Integration, req.Label)
	if err != nil {
		return nil, err
	}

	return openapi.SetConnectionAction200JSONResponse(toConnectionAction(action, set, access)), nil
}

// mcpActions are the actions of a remote MCP server's Connection: each tool agents are given (issue #1772, decision
// 9), as the server lists it now.
func (s *Server) mcpActions(ctx context.Context, label string) ([]serviceproxy.Action, error) {
	if s.integrations == nil {
		return nil, errNoIntegrations
	}

	tools, err := s.integrations.MCPTools(ctx, label)
	if err != nil {
		return nil, err
	}

	out := make([]serviceproxy.Action, 0, len(tools))
	for _, t := range tools {
		out = append(out, serviceproxy.MCPAction(t.Tool, t.Title, t.Description))
	}

	return out, nil
}

// mcpAction is the action of one of a remote MCP server's tools, by the tool's own name.
func (s *Server) mcpAction(ctx context.Context, label, id string) (serviceproxy.Action, bool, error) {
	actions, err := s.mcpActions(ctx, label)
	if err != nil {
		return serviceproxy.Action{}, false, err
	}

	i := slices.IndexFunc(actions, func(a serviceproxy.Action) bool { return a.ID == id })
	if i < 0 {
		return serviceproxy.Action{}, false, nil
	}

	return actions[i], true, nil
}
