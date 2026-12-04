package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Nodes as an egress pool for the model gateway (issue #1825). One switch per provider, a sticky binding of every
// subscription account to a node, and per-provider node cooldowns for the free providers. The rules and where each
// is learned from are in docs/architecture (ARCHITECTURE.md, "Model gateway egress pool").
//
// This file is the store and the small rules that need the database together; which node fits, when a binding is
// stale, and the per-request rotation are the gateway's, because they depend on a node being reachable now.

// EgressNode is one node of the egress pool.
type EgressNode struct {
	ID   string
	Name string
	// InPool says the owner left it in the pool; it is in every node's pool by default.
	InPool bool
	// Active says the node takes work (status active). A drained node still lends its address while it is Connected (issue #1945); a drained node that is offline is not a candidate.
	Active bool
	// Connected says it was heard from within NodeOfflineAfter.
	Connected bool
	// Bound counts the accounts bound to it, every runtime.
	Bound      int
	LastSeenAt *time.Time
}

// EgressProvider says whether a provider's accounts leave through the pool.
type EgressProvider struct {
	Provider string
	Enabled  bool
}

// AccountEgress is where one account's requests leave.
type AccountEgress struct {
	AccountID string
	Runtime   string
	// NodeID is empty when the account leaves directly.
	NodeID string
	// Pinned says the owner fixed the node by hand.
	Pinned bool
}

// EgressCooldown is a node parked for one provider after that provider refused its egress.
type EgressCooldown struct {
	NodeID string
	Until  time.Time
	Code   string
	Reason string
}

// EgressEvent is one line of an account's history of where its egress went.
type EgressEvent struct {
	ID             string
	AccountID      string
	Runtime        string
	NodeID         string
	PreviousNodeID string
	Kind           string
	At             time.Time
}

// Kinds of an account's egress history.
const (
	EgressBound   = "bound"
	EgressRebound = "rebound"
	EgressUnbound = "unbound"
)

// EgressProviders lists every provider's switch.
func (s *Service) EgressProviders(ctx context.Context) ([]EgressProvider, error) {
	rows, err := s.read().ListEgressProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the egress switches: %w", err)
	}

	out := make([]EgressProvider, 0, len(rows))
	for _, row := range rows {
		out = append(out, EgressProvider{Provider: row.Provider, Enabled: row.Enabled != 0})
	}

	return out, nil
}

// EgressEnabled says whether a provider's accounts leave through the pool; a provider never switched is off.
func (s *Service) EgressEnabled(ctx context.Context, provider string) (bool, error) {
	enabled, err := s.read().GetEgressProvider(ctx, provider)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading the egress switch of %s: %w", provider, err)
	}

	return enabled != 0, nil
}

// SetEgressEnabled turns a provider's pool on or off. Turning it off sends every account of the provider's runtime
// direct and writes each account's history.
func (s *Service) SetEgressEnabled(ctx context.Context, provider, runtime string, enabled bool) error {
	if err := s.writeTx(ctx, func(tx *sql.Tx, q *store.Queries, now int64) error {
		if err := q.UpsertEgressProvider(ctx, store.UpsertEgressProviderParams{
			Provider: provider, Enabled: boolInt(enabled), Now: now,
		}); err != nil {
			return fmt.Errorf("writing the egress switch of %s: %w", provider, err)
		}

		if enabled {
			return nil
		}

		bound, err := q.ListAccountsWithEgress(ctx, runtime)
		if err != nil {
			return fmt.Errorf("listing the accounts bound for egress: %w", err)
		}

		for _, a := range bound {
			if err := q.DeleteAccountEgress(ctx, a.ID); err != nil {
				return fmt.Errorf("clearing the egress of account %s: %w", a.ID, err)
			}

			if err := q.InsertAccountEgressEvent(ctx, store.InsertAccountEgressEventParams{
				ID: s.newID("ege"), AccountID: a.ID, Runtime: runtime, NodeID: sql.NullString{},
				PreviousNodeID: sql.NullString{String: a.NodeID, Valid: a.NodeID != ""}, Kind: EgressUnbound, Now: now,
			}); err != nil {
				return fmt.Errorf("recording the egress of account %s: %w", a.ID, err)
			}
		}

		return nil
	}); err != nil {
		return err
	}

	if !enabled {
		return nil
	}

	return s.BindUnboundEgress(ctx, runtime)
}

// BindUnboundEgress binds every active account of a runtime that has no node yet, and the provider's pool was just
// turned on: the owner's one action must not wait for a request (issue #1825). The least loaded in-pool node takes
// each; with none, nothing is bound and the first request says the pool has no node.
func (s *Service) BindUnboundEgress(ctx context.Context, runtime string) error {
	if runtime == "" {
		return nil
	}

	nodes, err := s.EgressNodes(ctx)
	if err != nil {
		return err
	}

	inPool := make([]EgressNode, 0, len(nodes))
	for _, n := range nodes {
		if n.InPool && (n.Active || n.Connected) {
			inPool = append(inPool, n)
		}
	}

	if len(inPool) == 0 {
		return nil
	}

	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return err
	}

	counts, err := s.EgressBindings(ctx, runtime)
	if err != nil {
		return err
	}

	bound, err := s.AllAccountEgress(ctx)
	if err != nil {
		return err
	}

	for _, a := range accounts {
		if a.Runtime != runtime || a.Status != AccountActive {
			continue
		}

		if _, ok := bound[a.ID]; ok {
			continue
		}

		chosen := inPool[0]
		for _, n := range inPool[1:] {
			if counts[n.ID] < counts[chosen.ID] ||
				counts[n.ID] == counts[chosen.ID] && (n.Name < chosen.Name || n.Name == chosen.Name && n.ID < chosen.ID) {
				chosen = n
			}
		}

		if err := s.BindAccountEgress(ctx, a.ID, chosen.ID, false); err != nil {
			return err
		}

		counts[chosen.ID]++
	}

	return nil
}

// EgressNodes lists every node that still exists, with whether it is in the pool and how many accounts it holds.
func (s *Service) EgressNodes(ctx context.Context) ([]EgressNode, error) {
	rows, err := s.read().ListEgressNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the egress nodes: %w", err)
	}

	now := s.clock.Now().UnixMilli()
	out := make([]EgressNode, 0, len(rows))
	for _, row := range rows {
		n := EgressNode{
			ID: row.ID, Name: row.Name, InPool: row.Egress != 0,
			Active: NodeStatus(row.Status) == NodeActive, Bound: int(row.Bound),
		}
		if row.LastSeenAt.Valid {
			seen := time.UnixMilli(row.LastSeenAt.Int64)
			n.LastSeenAt = &seen
			n.Connected = now-row.LastSeenAt.Int64 < NodeOfflineAfter.Milliseconds()
		}

		out = append(out, n)
	}

	return out, nil
}

// SetNodeEgress leaves a node in or out of the pool.
func (s *Service) SetNodeEgress(ctx context.Context, nodeID string, in bool) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.SetNodeEgress(ctx, store.SetNodeEgressParams{ID: nodeID, Egress: boolInt(in), Now: now}); err != nil {
			return fmt.Errorf("writing the egress flag of node %s: %w", nodeID, err)
		}

		return nil
	})
}

// AccountEgress returns where an account's requests leave.
func (s *Service) AccountEgress(ctx context.Context, accountID string) (AccountEgress, error) {
	row, err := s.read().GetAccountEgress(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountEgress{}, fmt.Errorf("%w: account %s", ErrNotFound, accountID)
	}

	if err != nil {
		return AccountEgress{}, fmt.Errorf("reading the egress of account %s: %w", accountID, err)
	}

	return AccountEgress{
		AccountID: row.ID, Runtime: row.Runtime, NodeID: row.NodeID.String, Pinned: row.Pinned != 0,
	}, nil
}

// EgressBindings counts the accounts of a runtime bound to each node.
func (s *Service) EgressBindings(ctx context.Context, runtime string) (map[string]int, error) {
	rows, err := s.read().CountAccountsBoundPerNode(ctx, runtime)
	if err != nil {
		return nil, fmt.Errorf("counting the accounts bound for egress: %w", err)
	}

	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.NodeID] = int(row.Accounts)
	}

	return out, nil
}

// BindAccountEgress binds an account to a node, or unbinds it (nodeID empty), and writes its history. bound says the
// account had no binding before; pinned says the owner fixed it. The update and the history row are one transaction.
func (s *Service) BindAccountEgress(ctx context.Context, accountID, nodeID string, pinned bool) error {
	return s.writeTx(ctx, func(_ *sql.Tx, q *store.Queries, now int64) error {
		row, err := q.GetAccountEgress(ctx, accountID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: account %s", ErrNotFound, accountID)
		}

		if err != nil {
			return fmt.Errorf("reading the egress of account %s: %w", accountID, err)
		}

		previous := row.NodeID.String
		if previous == nodeID && (row.Pinned != 0) == pinned {
			return nil
		}

		if nodeID == "" {
			if err := q.DeleteAccountEgress(ctx, accountID); err != nil {
				return fmt.Errorf("clearing the egress of account %s: %w", accountID, err)
			}
		} else if err := q.SetAccountEgress(ctx, store.SetAccountEgressParams{
			ID: accountID, NodeID: nodeID, Pinned: boolInt(pinned), Now: now,
		}); err != nil {
			return fmt.Errorf("writing the egress of account %s: %w", accountID, err)
		}

		kind := EgressBound
		switch {
		case nodeID == "":
			kind = EgressUnbound
		case previous != "" && previous != nodeID:
			kind = EgressRebound
		}

		if err := q.InsertAccountEgressEvent(ctx, store.InsertAccountEgressEventParams{
			ID: s.newID("ege"), AccountID: accountID, Runtime: row.Runtime,
			NodeID:         sql.NullString{String: nodeID, Valid: nodeID != ""},
			PreviousNodeID: sql.NullString{String: previous, Valid: previous != ""}, Kind: kind, Now: now,
		}); err != nil {
			return fmt.Errorf("recording the egress of account %s: %w", accountID, err)
		}

		return nil
	})
}

// AccountEgressHistory is the latest places one account's egress went, newest first.
func (s *Service) AccountEgressHistory(ctx context.Context, accountID string, limit int) ([]EgressEvent, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	rows, err := s.read().ListAccountEgressEvents(ctx, store.ListAccountEgressEventsParams{
		AccountID: accountID, Limit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("reading the egress history of account %s: %w", accountID, err)
	}

	out := make([]EgressEvent, 0, len(rows))
	for _, row := range rows {
		out = append(out, EgressEvent{
			ID: row.ID, AccountID: row.AccountID, Runtime: row.Runtime, NodeID: row.NodeID.String,
			PreviousNodeID: row.PreviousNodeID.String, Kind: row.Kind, At: time.UnixMilli(row.At),
		})
	}

	return out, nil
}

// EgressCooldowns lists the nodes parked for a provider now.
func (s *Service) EgressCooldowns(ctx context.Context, provider string) ([]EgressCooldown, error) {
	rows, err := s.read().ListEgressCooldowns(ctx, store.ListEgressCooldownsParams{
		Provider: provider, Now: s.clock.Now().UnixMilli(),
	})
	if err != nil {
		return nil, fmt.Errorf("reading the egress cooldowns of %s: %w", provider, err)
	}

	out := make([]EgressCooldown, 0, len(rows))
	for _, row := range rows {
		out = append(out, EgressCooldown{
			NodeID: row.NodeID, Until: time.UnixMilli(row.Until), Code: row.Code, Reason: row.Reason,
		})
	}

	return out, nil
}

// ParkEgress keeps a node out of a provider's rotation until a time. A later park only lengthens the window, so
// concurrent refusals cannot race the deadline backwards (9router-go parkProxyCooling).
func (s *Service) ParkEgress(ctx context.Context, provider, nodeID string, until time.Time, code, reason string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.DeleteEgressCooldowns(ctx, now); err != nil {
			return fmt.Errorf("dropping expired egress cooldowns: %w", err)
		}

		if err := q.UpsertEgressCooldown(ctx, store.UpsertEgressCooldownParams{
			Provider: provider, NodeID: nodeID, Until: until.UnixMilli(), Code: code, Reason: reason,
		}); err != nil {
			return fmt.Errorf("parking node %s for %s: %w", nodeID, provider, err)
		}

		return nil
	})
}

// AllAccountEgress is every account that leaves through a node, by account id.
func (s *Service) AllAccountEgress(ctx context.Context) (map[string]AccountEgress, error) {
	rows, err := s.read().ListAllAccountEgress(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the accounts' egress: %w", err)
	}

	out := make(map[string]AccountEgress, len(rows))
	for _, row := range rows {
		out[row.ID] = AccountEgress{
			AccountID: row.ID, Runtime: row.Runtime, NodeID: row.NodeID, Pinned: row.Pinned != 0,
		}
	}

	return out, nil
}
