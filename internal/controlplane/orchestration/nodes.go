package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Nodes and accounts (issue #19, PR 5). The owner adds a node, which mints a
// token shown once (Omnara docs/machines/connect.mdx); the node reports its
// CLIs at each connect (Orca local-agent-cli-presence.ts) and stays connected
// while it is heard from within NodeOfflineAfter. Accounts are managed here;
// their secret values belong to the vault.

// NodeStatus says whether a node takes new work.
type NodeStatus string

// Node statuses.
const (
	NodeActive  NodeStatus = "active"
	NodeDrained NodeStatus = "drained"
	// NodeDeleted: removed by the owner; kept only for the record.
	NodeDeleted NodeStatus = "deleted"
)

// RuntimeInfo is one CLI a node found.
type RuntimeInfo struct {
	Runtime string `json:"runtime"`
	Path    string `json:"path"`
	Version string `json:"version"`
	// Managed says the CLI is a copy the node installed and keeps (issue #919), not one a person installed.
	Managed bool `json:"managed,omitempty"`
}

// Hello is what a node reports when it connects.
type Hello struct {
	TaskBranches bool
	DiskPolicy   bool
	WorktreeRoot string
	Runtimes     []RuntimeInfo
	System       SystemInfo
	// Terminal says the node opens a terminal when asked.
	Terminal bool
	// Device is the device the node holds: DeviceAndroid, or empty for none (issue #417).
	Device string
	// KVM says the node's user can use /dev/kvm, which an Android emulator needs.
	KVM bool
	// TempIsolation says whether the node's workers get their temp directory as /tmp (issue #895); nil: the node
	// does not say.
	TempIsolation *TempIsolation
	// MemoryLimit says whether the node runs its workers under the memory ceiling it is sent (issue #1313); nil:
	// the node does not say.
	MemoryLimit *MemoryLimit
	// Held lists every Dispatch the node holds when ListsHeld is set: the ones
	// it claims, and the ones whose accept or final report is still queued
	// (Omnara's daemon claims its preparing and terminal processes too,
	// daemonprotocol/protocol.go:559-562). NodeConnect ends as lost a Dispatch
	// of the node's that may still run and is in neither list (issue #590). A
	// hello that only checks an install does not set ListsHeld, and nothing is
	// ended.
	Held      []string
	ListsHeld bool
	// BootID is the machine's boot ID, as the kubelet reports NodeSystemInfo.BootID (issue #1608): empty when the
	// node does not say one. A hello with ListsHeld whose BootID differs from the saved one, when that is not empty,
	// records that the machine rebooted. It decides nothing about Dispatches.
	BootID string
}

// DeviceAndroid is a node that holds an Android emulator (issue #417).
const DeviceAndroid = "android"

// TempIsolation is whether a node runs its workers with their Dispatch's temp directory as /tmp and /var/tmp
// (issue #895), and why not when it does not.
type TempIsolation struct {
	On     bool
	Reason string
}

// MemoryLimit is whether a node runs its workers in its systemd slice under the memory ceiling the control plane
// sends it, its allocatable memory (issue #1313), and why not when it does not.
type MemoryLimit struct {
	On     bool
	Reason string
}

// SystemInfo is what a node is: its daemon and its machine. A zero field was
// not reported.
type SystemInfo struct {
	DaemonVersion string
	OS            string
	Arch          string
	CPUs          int
	MemoryBytes   int64
	// DiskBytes is the size of the volume that holds the worktree root.
	DiskBytes int64
}

// SystemStats is what a node measured at one moment.
type SystemStats struct {
	// CPUPercent is the share of all CPUs in use since the measurement before, 0 to 100.
	CPUPercent      float64
	MemoryUsedBytes int64
	// DiskUsedBytes is of the volume that holds the worktree root.
	DiskUsedBytes int64
	// Load1 is the one-minute load average; zero where the system has none.
	Load1 float64
	// GPUs are the machine's GPUs, by index; none for a machine without one.
	GPUs []GPUStats
	At   time.Time
}

// GPUStats is what one GPU measured.
type GPUStats struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	// UsagePercent is how busy the GPU is, 0 to 100.
	UsagePercent     float64 `json:"usage_percent"`
	MemoryUsedBytes  int64   `json:"memory_used_bytes"`
	MemoryTotalBytes int64   `json:"memory_total_bytes"`
	// TemperatureCelsius and PowerWatts are nil when the GPU did not say.
	TemperatureCelsius *float64 `json:"temperature_celsius,omitempty"`
	PowerWatts         *float64 `json:"power_watts,omitempty"`
}

// maxGPUs bounds what one node may report.
const maxGPUs = 16

// validGPUs says whether a node's GPUs can be true.
func validGPUs(gpus []GPUStats) bool {
	if len(gpus) > maxGPUs {
		return false
	}

	for _, g := range gpus {
		if g.Index < 0 || g.Name == "" || len(g.Name) > 128 || g.UsagePercent < 0 || g.UsagePercent > 100 ||
			g.MemoryUsedBytes < 0 || g.MemoryTotalBytes < 0 {
			return false
		}
	}

	return true
}

// Resources is an amount of CPU, in thousandths of a core, and of memory, in bytes (issue #731).
type Resources struct {
	CPUMillis   int64
	MemoryBytes int64
}

// Node is one machine that runs workers.
type Node struct {
	Disk   *DiskStatus
	ID     string
	Name   string
	Status NodeStatus
	// MaxDispatches is the node's optional cap on its unsettled Dispatches, 0
	// for none: the requests against its allocatable decide (issue #731).
	MaxDispatches int
	// Reserved is what the owner keeps back from its capacity; Allocatable
	// what its Dispatches may ask for in all (placement.allocatable); and
	// Requested what its unsettled Dispatches ask for.
	Reserved     Resources
	Allocatable  Resources
	Requested    Resources
	WorktreeRoot string
	Runtimes     []RuntimeInfo
	// GitHosts are the git hosts the node reached when it last tried; nil for
	// a node that has not said, which is taken to reach every host.
	GitHosts []string
	// Tools is what the node has of the tools it was told to have; nil for a
	// node that has not said.
	Tools  []NodeTool
	System SystemInfo
	// Stats is the node's latest measurement; nil until it has sent one.
	Stats *SystemStats
	// Terminal says the node said at its last hello that it opens a terminal when asked.
	Terminal bool
	// Device and KVM are what the node said at its last hello: the device it holds, empty for none, and whether
	// it can use /dev/kvm to run it (issue #417).
	Device string
	KVM    bool
	// TempIsolation is what the node said at its last hello of its workers' temp isolation (issue #895); nil
	// for a node that did not say.
	TempIsolation *TempIsolation
	// MemoryLimit is what the node said at its last hello of its workers' memory ceiling (issue #1313); nil for a
	// node that did not say.
	MemoryLimit *MemoryLimit
	// Machine is set for a node created at a provider; nil for one the owner installed.
	Machine    *Machine
	LastSeenAt *time.Time
	// UnavailableAt is set when the node let Dispatches expire in a row.
	UnavailableAt *time.Time
	// Connected: heard from within NodeOfflineAfter.
	Connected bool
	// Active counts its Dispatches that have not settled.
	Active    int
	CreatedAt time.Time
	UpdatedAt time.Time
}

// CoolingRateLimit is the code of an account a node's Dispatch cooled after a rate limit (CoolAccount).
const CoolingRateLimit = "rate_limit"

// AccountStatus says whether placement may use an account.
type AccountStatus string

// Account statuses.
const (
	AccountActive   AccountStatus = "active"
	AccountDisabled AccountStatus = "disabled"
)

// Account is one credential a runtime runs under. It holds no secret.
type Account struct {
	ID       string
	Runtime  string
	Label    string
	Status   AccountStatus
	Position int
	// CoolingUntil is set while a rate limit cools the account down.
	CoolingUntil *time.Time
	// CoolingCode says why, in one closed set (issue #1305): usage_limit, rate_limit, billing, auth, overloaded or
	// unknown; CoolingRateLimit for a node's Dispatch that hit a limit.
	CoolingCode string
	// CoolingReason is the provider's own words for it, or rate_limited for a node's Dispatch.
	CoolingReason string
	// The rest is set for an account the owner logged in through the control
	// plane (account_logins.go). SecretRef names the secret holding its tokens.
	ExternalID string
	Email      string
	Plan       string
	// Project is the vendor's project the account works in, when it has one.
	Project   string
	SecretRef string
	Refresh   AccountRefresh
	// Verification is set while Google wants the account verified (issue #822).
	Verification *AccountVerification
	// AppealURL is the link Google gave to appeal an account it suspended for its terms (issue #1841); empty when
	// Google suspended none, or named no link. It is shown on the accounts page and never written to a log.
	AppealURL string
	// OffCode says the control plane took the account out of use for a cause only the owner ends (issue #1414):
	// OffWorkspaceDeactivated or OffAccountRefused (issue #1763), while Status is disabled; empty otherwise.
	// OffReason is the provider's code and short message, OffAt when. EnableAccount clears them.
	OffCode   string
	OffReason string
	OffAt     *time.Time
	// CreatedAt is when the account was added (issue #1763); with OffAt, how long it served.
	CreatedAt time.Time
}

// NodeToken is one credential of a node. It holds no secret.
type NodeToken struct {
	ID         string
	NodeID     string
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
	// RevokeReason says why a revoked token stopped (issue #996): the owner's revoke or its node's removal.
	RevokeReason bearertoken.RevokeReason
}

// firstNodeTokenName names the token a node is added with.
const firstNodeTokenName = "first"

// AddNode records a node and returns it with its first token. The token is
// shown only here; only its hash is kept.
func (s *Service) AddNode(ctx context.Context, name string, maxDispatches int) (Node, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || maxDispatches < 0 || maxDispatches > MaxDispatchesLimit {
		return Node{}, "", fmt.Errorf("%w: a node needs a name, and a cap of 1 to %d or none (0)", ErrInvalid,
			MaxDispatchesLimit)
	}

	token, err := bearertoken.Generate(bearertoken.Node)
	if err != nil {
		return Node{}, "", err
	}

	id := s.newID("nod")

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.InsertNode(ctx, store.InsertNodeParams{
			ID: id, Name: name, MaxDispatches: storedLimit(maxDispatches), Now: now,
		}); err != nil {
			return fmt.Errorf("%w: inserting node %q: %w", ErrConflict, name, err)
		}

		return q.InsertNodeToken(ctx, store.InsertNodeTokenParams{
			ID: s.newID("ntk"), NodeID: id, Name: firstNodeTokenName, TokenHash: bearertoken.Hash(token), Now: now,
		})
	})
	if err != nil {
		return Node{}, "", fmt.Errorf("adding a node: %w", err)
	}

	n, err := s.GetNode(ctx, id)

	return n, token, err
}

// RemoveNode takes a node out of the registry: its tokens stop working, it
// is no longer listed and its name is free again. Its row stays for the
// Dispatches that name it (Omnara deletes a machine the same way). A node
// that still runs Dispatches is refused: drain it and let them end first. So
// is a node created at a provider, whose machine must be destroyed first
// (BeginMachineRemoval).
func (s *Service) RemoveNode(ctx context.Context, nodeID string) error {
	return s.writeTx(ctx, func(tx *sql.Tx, q *store.Queries, now int64) error {
		row, err := q.GetNode(ctx, nodeID)
		if err != nil {
			return notFound(err, "node", nodeID)
		}

		if row.ProviderID.Valid && NodeStatus(row.Status) != NodeDeleted {
			return fmt.Errorf("%w: node %s is a provider's machine and is removed with it", ErrConflict, nodeID)
		}

		active, err := q.CountActiveDispatchesOfNode(ctx, store.CountActiveDispatchesOfNodeParams{
			NodeID: nodeID, Statuses: activeDispatchStatuses(),
		})
		if err != nil {
			return fmt.Errorf("counting the dispatches of node %s: %w", nodeID, err)
		}

		if active > 0 {
			return fmt.Errorf("%w: node %s still runs %d Dispatches; drain it and let them end", ErrConflict, nodeID,
				active)
		}

		n, err := q.DeleteNode(ctx, store.DeleteNodeParams{Now: now, ID: nodeID})
		if err := oneRow(n, err, "node", nodeID); err != nil {
			return err
		}

		return s.revokeNodeCredentials(ctx, tx, q, nodeID, now)
	})
}

// revokeNodeCredentials ends what a node being removed holds (issue #996), each with the reason node_removed: its
// tokens, and the agent sessions and gateway keys of the Dispatches it ran, which the keys sweep ends anyway once
// they settle (dispatchkeys.go); Omnara revokes a machine's daemon tokens as it deletes the machine
// (executionstore/machine_lifecycle_store.go).
func (s *Service) revokeNodeCredentials(ctx context.Context, tx *sql.Tx, q *store.Queries, nodeID string, now int64,
) error {
	reason := revokeReason(bearertoken.RevokedNodeRemoved)

	if err := q.RevokeNodeTokens(ctx, store.RevokeNodeTokensParams{
		Now: validInt(now), Reason: reason, NodeID: nodeID,
	}); err != nil {
		return fmt.Errorf("revoking the tokens of node %s: %w", nodeID, err)
	}

	if err := q.RevokeAgentSessionsOfNode(ctx, store.RevokeAgentSessionsOfNodeParams{
		Now: validInt(now), Reason: reason, NodeID: nodeID,
	}); err != nil {
		return fmt.Errorf("revoking the agent sessions of node %s: %w", nodeID, err)
	}

	if s.gatewayKeys == nil {
		return nil
	}

	return s.gatewayKeys.RevokeNodeKeysTx(ctx, tx, nodeID, now)
}

// NodeChange is what UpdateNode changes on a node; a part left nil keeps
// what the node has.
type NodeChange struct {
	// Name is the node's new name.
	Name *string
	// MaxDispatches is its optional cap, 0 for none (issues #660, #731).
	MaxDispatches *int
	// ReservedCPUMillis and ReservedMemoryBytes are what the owner keeps back
	// from its capacity (issue #731); each part may be changed alone.
	ReservedCPUMillis   *int64
	ReservedMemoryBytes *int64
}

// UpdateNode renames a node, or changes its cap or its reserve. Every part is
// checked before anything is written, and all are written in one transaction,
// so a part that is refused changes nothing; a reserve part left out keeps
// what the node has when the change is written (PR #759).
func (s *Service) UpdateNode(ctx context.Context, nodeID string, c NodeChange) (Node, error) {
	if c.Name != nil {
		name := strings.TrimSpace(*c.Name)
		if name == "" || len(name) > maxNodeName {
			return Node{}, fmt.Errorf("%w: a node's name is 1 to %d characters", ErrInvalid, maxNodeName)
		}

		c.Name = &name
	}

	if c.MaxDispatches != nil && (*c.MaxDispatches < 0 || *c.MaxDispatches > MaxDispatchesLimit) {
		return Node{}, fmt.Errorf("%w: a node's cap is 1 to %d Dispatches, or none (0)", ErrInvalid,
			MaxDispatchesLimit)
	}

	if (c.ReservedCPUMillis != nil && *c.ReservedCPUMillis < 0) ||
		(c.ReservedMemoryBytes != nil && *c.ReservedMemoryBytes < 0) {
		return Node{}, fmt.Errorf("%w: a node's reserve is 0 or more", ErrInvalid)
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		if c.Name != nil {
			if err := renameNode(ctx, q, now, nodeID, *c.Name); err != nil {
				return err
			}
		}

		if c.MaxDispatches != nil {
			n, err := q.SetNodeMaxDispatches(ctx, store.SetNodeMaxDispatchesParams{
				Now: now, MaxDispatches: storedLimit(*c.MaxDispatches), ID: nodeID,
			})
			if err := oneRow(n, err, "node", nodeID); err != nil {
				return fmt.Errorf("changing its cap: %w", err)
			}
		}

		if c.ReservedCPUMillis != nil || c.ReservedMemoryBytes != nil {
			if err := reserveNode(ctx, q, now, nodeID, c.ReservedCPUMillis, c.ReservedMemoryBytes); err != nil {
				return fmt.Errorf("changing its reserve: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		return Node{}, fmt.Errorf("changing a node: %w", err)
	}

	return s.GetNode(ctx, nodeID)
}

// renameNode gives a node another name in the transaction of q.
func renameNode(ctx context.Context, q *store.Queries, now int64, nodeID, name string) error {
	n, err := q.RenameNode(ctx, store.RenameNodeParams{Now: now, Name: name, ID: nodeID})
	if err != nil {
		return fmt.Errorf("%w: another node is named %q: %w", ErrConflict, name, err)
	}

	if n != 1 {
		return fmt.Errorf("%w: node %s", ErrNotFound, nodeID)
	}

	return nil
}

// reserveNode writes a node's reserve in the transaction of q; a part left
// nil keeps what the node has, read in the same transaction so that a change
// written meanwhile is not lost.
func reserveNode(ctx context.Context, q *store.Queries, now int64, nodeID string, cpuMillis, memoryBytes *int64,
) error {
	row, err := q.GetNode(ctx, nodeID)
	if err != nil {
		return notFound(err, "node", nodeID)
	}

	params := store.SetNodeReservedParams{
		Now: now, ReservedCpuMillis: row.ReservedCpuMillis, ReservedMemoryBytes: row.ReservedMemoryBytes, ID: nodeID,
	}

	if cpuMillis != nil {
		params.ReservedCpuMillis = *cpuMillis
	}

	if memoryBytes != nil {
		params.ReservedMemoryBytes = *memoryBytes
	}

	n, err := q.SetNodeReserved(ctx, params)

	return oneRow(n, err, "node", nodeID)
}

// SetNodeLimit sets or clears a node's optional cap on the Dispatches it runs
// at once (issues #660, #731), 0 for none, as Nomad's node_max_allocs
// (client/config/config.go:400-402). The next scheduling pass places by it;
// Dispatches it runs over a lower cap go on.
func (s *Service) SetNodeLimit(ctx context.Context, nodeID string, maxDispatches int) (Node, error) {
	return s.UpdateNode(ctx, nodeID, NodeChange{MaxDispatches: &maxDispatches})
}

// SetNodeReserved sets what the owner keeps back from a node's capacity for
// what else runs on it (issue #731), as the kubelet's system-reserved and
// Nomad's client reserved; 0 by default. A reserve larger than the capacity
// leaves an allocatable of 0. The next scheduling pass places by it;
// Dispatches it runs over the smaller room go on.
func (s *Service) SetNodeReserved(ctx context.Context, nodeID string, reserved Resources) (Node, error) {
	return s.UpdateNode(ctx, nodeID, NodeChange{
		ReservedCPUMillis: &reserved.CPUMillis, ReservedMemoryBytes: &reserved.MemoryBytes,
	})
}

// maxNodeName bounds a node's name, as the client API does.
const maxNodeName = 64

// RenameNode gives a node another name. The name of another node that has
// not been removed is refused; its id, its tokens and what it runs stay.
func (s *Service) RenameNode(ctx context.Context, nodeID, name string) (Node, error) {
	return s.UpdateNode(ctx, nodeID, NodeChange{Name: &name})
}

// AddNodeToken gives a node one more token and returns it with its secret,
// which is shown only here.
func (s *Service) AddNodeToken(ctx context.Context, nodeID, name string) (NodeToken, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return NodeToken{}, "", fmt.Errorf("%w: a node token needs a name", ErrInvalid)
	}

	token, err := bearertoken.Generate(bearertoken.Node)
	if err != nil {
		return NodeToken{}, "", err
	}

	id := s.newID("ntk")

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.GetNode(ctx, nodeID)
		if err != nil {
			return notFound(err, "node", nodeID)
		}

		if nodeLeaving(n) {
			return fmt.Errorf("%w: node %s is removed or being removed", ErrNotFound, nodeID)
		}

		return q.InsertNodeToken(ctx, store.InsertNodeTokenParams{
			ID: id, NodeID: nodeID, Name: name, TokenHash: bearertoken.Hash(token), Now: now,
		})
	})
	if err != nil {
		return NodeToken{}, "", fmt.Errorf("adding a node token: %w", err)
	}

	row, err := s.read().GetNodeToken(ctx, id)
	if err != nil {
		return NodeToken{}, "", fmt.Errorf("reading node token %s: %w", id, err)
	}

	return nodeTokenOut(row), token, nil
}

// ListNodeTokens returns a node's tokens, oldest first, revoked ones included.
func (s *Service) ListNodeTokens(ctx context.Context, nodeID string) ([]NodeToken, error) {
	rows, err := s.read().ListNodeTokens(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("listing the tokens of node %s: %w", nodeID, err)
	}

	out := make([]NodeToken, 0, len(rows))
	for _, r := range rows {
		out = append(out, nodeTokenOut(r))
	}

	return out, nil
}

// RevokeNodeToken makes a node token stop working. A node connected with it
// is refused at its next heartbeat.
func (s *Service) RevokeNodeToken(ctx context.Context, tokenID string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.RevokeNodeToken(ctx, store.RevokeNodeTokenParams{
			Now: validInt(now), Reason: revokeReason(bearertoken.RevokedByOwner), ID: tokenID,
		})

		return oneRow(n, err, "live node token", tokenID)
	})
}

// AuthenticateNodeToken returns the node a token belongs to and the token's
// id, which CheckNodeToken takes while the node stays connected. A revoked
// token and a removed node's token are unknown.
func (s *Service) AuthenticateNodeToken(ctx context.Context, token string) (Node, string, error) {
	found, err := s.lookupCredential(ctx, s.read(), token, bearertoken.Node)

	return found.node, found.nodeTokenID, err
}

func (s *Service) authenticateNodeToken(ctx context.Context, q *store.Queries, hash string) (Node, string, error) {
	row, err := q.GetLiveNodeTokenByHash(ctx, hash)
	if errors.Is(err, sql.ErrNoRows) {
		return Node{}, "", fmt.Errorf("%w: no node has this token", ErrNotFound)
	}

	if err != nil {
		return Node{}, "", fmt.Errorf("authenticating a node: %w", err)
	}

	before := s.clock.Now().Add(-bearertoken.TouchEvery).UnixMilli()
	if !row.LastUsedAt.Valid || row.LastUsedAt.Int64 <= before {
		err := s.write(ctx, func(q *store.Queries, now int64) error {
			return q.TouchNodeToken(ctx, store.TouchNodeTokenParams{Now: now, ID: row.ID, Before: before})
		})
		if err != nil {
			return Node{}, "", fmt.Errorf("recording the use of node token %s: %w", row.ID, err)
		}
	}

	n, err := s.GetNode(ctx, row.NodeID)

	return n, row.ID, err
}

// CheckNodeToken says whether a token a node connected with still works:
// ErrNotFound once it is revoked or its node removed.
func (s *Service) CheckNodeToken(ctx context.Context, tokenID string) error {
	row, err := s.read().GetNodeToken(ctx, tokenID)
	if err != nil {
		return notFound(err, "node token", tokenID)
	}

	if row.RevokedAt.Valid {
		return fmt.Errorf("%w: node token %s is revoked", ErrNotFound, tokenID)
	}

	return nil
}

// nodeLeaving says whether a node is removed or being removed, a provider's machine deleting or failing to be:
// no credential is issued for it (issue #996), as BeginMachineRemoval revoked what it had.
func nodeLeaving(n store.Node) bool {
	state := MachineState(n.MachineState.String)

	return NodeStatus(n.Status) == NodeDeleted || state == MachineDeleting || state == MachineDeleteFailed
}

func nodeTokenOut(r store.NodeToken) NodeToken {
	return NodeToken{
		ID: r.ID, NodeID: r.NodeID, Name: r.Name, CreatedAt: millis(r.CreatedAt),
		LastUsedAt: optionalTime(r.LastUsedAt), RevokedAt: optionalTime(r.RevokedAt),
		RevokeReason: bearertoken.RevokeReason(r.RevokeReason.String),
	}
}

// NodeHello records what a node found when it connected. It also clears an
// unavailable mark: the node has restarted.
func (s *Service) NodeHello(ctx context.Context, nodeID string, h Hello) error {
	_, err := s.nodeHello(ctx, nodeID, h)

	return err
}

// nodeHello is NodeHello that says whether the hello found the node's machine rebooted (saveBootID).
func (s *Service) nodeHello(ctx context.Context, nodeID string, h Hello) (bool, error) {
	for _, r := range h.Runtimes {
		if r.Runtime == "" {
			return false, fmt.Errorf("%w: a runtime needs a name", ErrInvalid)
		}
	}

	if h.Device != "" && h.Device != DeviceAndroid {
		return false, fmt.Errorf("%w: a node holds no device %q", ErrInvalid, h.Device)
	}

	runtimes, err := json.Marshal(nonNil(h.Runtimes))
	if err != nil {
		return false, fmt.Errorf("encoding runtimes: %w", err)
	}

	rebooted := false
	err = s.write(ctx, func(q *store.Queries, now int64) error {
		var terminal, kvm int64
		if h.Terminal {
			terminal = 1
		}

		if h.KVM {
			kvm = 1
		}

		isolation, reason := sql.NullInt64{}, ""
		if h.TempIsolation != nil {
			isolation, reason = sql.NullInt64{Int64: boolInt(h.TempIsolation.On), Valid: true}, h.TempIsolation.Reason
		}

		limit, limitReason := sql.NullInt64{}, ""
		if h.MemoryLimit != nil {
			limit, limitReason = sql.NullInt64{Int64: boolInt(h.MemoryLimit.On), Valid: true}, h.MemoryLimit.Reason
		}

		n, err := q.NodeHello(ctx, store.NodeHelloParams{
			TempIsolation: isolation, TempIsolationReason: reason,
			MemoryLimit: limit, MemoryLimitReason: limitReason,
			DiskPolicy: boolInt(h.DiskPolicy), TaskBranches: boolInt(h.TaskBranches),
			Now: now, WorktreeRoot: nullString(h.WorktreeRoot), Runtimes: string(runtimes),
			DaemonVersion: nullString(h.System.DaemonVersion), Os: nullString(h.System.OS),
			Arch: nullString(h.System.Arch), Cpus: nullPositive(int64(h.System.CPUs)),
			MemoryBytes: nullPositive(h.System.MemoryBytes), DiskBytes: nullPositive(h.System.DiskBytes),
			Terminal: terminal, Device: h.Device, Kvm: kvm, ID: nodeID,
		})
		if err := oneRow(n, err, "node", nodeID); err != nil {
			return err
		}

		rebooted, err = saveBootID(ctx, q, nodeID, h)

		return err
	})

	return rebooted && err == nil, err
}

// saveBootID keeps the boot ID a connecting node said, and says the machine rebooted when the ID differs from a saved
// one, as the kubelet's MachineInfo setter does (pkg/kubelet/nodestatus/setters.go:244-255). It runs in the hello's
// own transaction, which begins with the write lock, so of hellos that come together with the same new ID one finds
// the reboot (Nomad's upsertNodeTxn compares and saves in one transaction, state_store.go:951-1000; the kubelet,
// which cannot, emits its event once per process for that, kubernetes PR #129151). A hello that only checks an
// install, or says no ID, saves nothing and keeps the saved ID (Omnara keeps an observed platform a heartbeat leaves
// empty, machine_daemon.sql UpdateMachineObservation). It decides nothing about Dispatches (issue #1608).
func saveBootID(ctx context.Context, q *store.Queries, nodeID string, h Hello) (bool, error) {
	if !h.ListsHeld || h.BootID == "" {
		return false, nil
	}

	saved, err := q.GetNodeBootID(ctx, nodeID)
	if err != nil {
		return false, fmt.Errorf("reading the boot ID of node %s: %w", nodeID, err)
	}

	if saved == h.BootID {
		return false, nil
	}

	if err := q.SetNodeBootID(ctx, store.SetNodeBootIDParams{BootID: h.BootID, ID: nodeID}); err != nil {
		return false, fmt.Errorf("saving the boot ID of node %s: %w", nodeID, err)
	}

	return saved != "", nil
}

// NodeRuntimes records the agent CLIs a node has now, which it says in a
// heartbeat when they changed since its hello: one the control plane had it
// install is found once installed (issue #107).
func (s *Service) NodeRuntimes(ctx context.Context, nodeID string, runtimes []RuntimeInfo) error {
	for _, r := range runtimes {
		if r.Runtime == "" {
			return fmt.Errorf("%w: a runtime needs a name", ErrInvalid)
		}
	}

	raw, err := json.Marshal(nonNil(runtimes))
	if err != nil {
		return fmt.Errorf("encoding runtimes: %w", err)
	}

	return s.write(ctx, func(q *store.Queries, _ int64) error {
		n, err := q.SetNodeRuntimes(ctx, store.SetNodeRuntimesParams{Runtimes: string(raw), ID: nodeID})

		return oneRow(n, err, "node", nodeID)
	})
}

// NodeHeartbeat records that the node is still there. Every node call about
// a Dispatch counts as one too.
func (s *Service) NodeHeartbeat(ctx context.Context, nodeID string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.GetNode(ctx, nodeID)
		if err != nil {
			return notFound(err, "node", nodeID)
		}

		if NodeStatus(n.Status) == NodeDeleted {
			return fmt.Errorf("%w: node %s", ErrNotFound, nodeID)
		}

		return q.TouchNode(ctx, store.TouchNodeParams{Now: now, ID: nodeID})
	})
}

// NodeStats records what a node measured, replacing its last measurement.
func (s *Service) NodeStats(ctx context.Context, nodeID string, st SystemStats) error {
	if st.CPUPercent < 0 || st.CPUPercent > 100 || st.MemoryUsedBytes < 0 || st.DiskUsedBytes < 0 || st.Load1 < 0 ||
		!validGPUs(st.GPUs) {
		return fmt.Errorf("%w: a measurement out of range", ErrInvalid)
	}

	// A machine without a GPU keeps NULL, not an empty list.
	var gpus sql.NullString

	if len(st.GPUs) > 0 {
		encoded, err := json.Marshal(st.GPUs)
		if err != nil {
			return fmt.Errorf("encoding GPUs: %w", err)
		}

		gpus = sql.NullString{String: string(encoded), Valid: true}
	}

	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetNodeStats(ctx, store.SetNodeStatsParams{
			CpuPercent:      sql.NullFloat64{Float64: st.CPUPercent, Valid: true},
			MemoryUsedBytes: validInt(st.MemoryUsedBytes), DiskUsedBytes: validInt(st.DiskUsedBytes),
			Load1: sql.NullFloat64{Float64: st.Load1, Valid: true}, Gpus: gpus, Now: validInt(now), ID: nodeID,
		})

		return oneRow(n, err, "node", nodeID)
	})
}

// MaxNodeGitHosts bounds what one node may report.
const MaxNodeGitHosts = 256

// NodeReaches records the git hosts a node reached when it last tried,
// replacing what it said before. Placement gives a Task on a host only to a
// node that reaches it.
func (s *Service) NodeReaches(ctx context.Context, nodeID string, hosts []string) error {
	if len(hosts) > MaxNodeGitHosts {
		return fmt.Errorf("%w: more than %d git hosts", ErrInvalid, MaxNodeGitHosts)
	}

	clean := make([]string, 0, len(hosts))

	for _, h := range hosts {
		if h == "" || len(h) > 253 {
			return fmt.Errorf("%w: a git host's name", ErrInvalid)
		}

		clean = append(clean, strings.ToLower(h))
	}

	slices.Sort(clean)
	clean = slices.Compact(clean)

	raw, err := json.Marshal(clean)
	if err != nil {
		return fmt.Errorf("encoding the git hosts of node %s: %w", nodeID, err)
	}

	return s.write(ctx, func(q *store.Queries, _ int64) error {
		n, err := q.SetNodeGitHosts(ctx, store.SetNodeGitHostsParams{GitHosts: nullString(string(raw)), ID: nodeID})

		return oneRow(n, err, "node", nodeID)
	})
}

// NodeTool is what a node has of one tool the control plane named (issue
// #103): the version installed, or why the install failed. For an agent CLI
// the node keeps its own copy of (issue #919), Version is the one new
// Dispatches use, and Wanted the release named when the node uses another,
// with Error saying why, Tries how often it tried and RetryAt when it tries
// again; nil when it will not by itself.
type NodeTool struct {
	Name    string     `json:"name"`
	Version string     `json:"version,omitempty"`
	Error   string     `json:"error,omitempty"`
	Wanted  string     `json:"wanted,omitempty"`
	Tries   int        `json:"tries,omitempty"`
	RetryAt *time.Time `json:"retry_at,omitempty"`
}

const (
	// MaxNodeTools bounds what one node may report.
	MaxNodeTools = 64
	// maxNodeToolError bounds the reason of a failed install as stored.
	maxNodeToolError = 500
)

// NodeTools records what a node has of the tools it was told to have,
// replacing what it said before.
func (s *Service) NodeTools(ctx context.Context, nodeID string, tools []NodeTool) error {
	if len(tools) > MaxNodeTools {
		return fmt.Errorf("%w: more than %d tools", ErrInvalid, MaxNodeTools)
	}

	clean := make([]NodeTool, 0, len(tools))

	for _, t := range tools {
		if t.Name == "" || len(t.Name) > 64 || len(t.Version) > 64 || len(t.Wanted) > 64 || t.Tries < 0 {
			return fmt.Errorf("%w: a tool's name, version or tries", ErrInvalid)
		}

		if len(t.Error) > maxNodeToolError {
			t.Error = t.Error[:maxNodeToolError]
		}

		clean = append(clean, t)
	}

	slices.SortFunc(clean, func(a, b NodeTool) int { return strings.Compare(a.Name, b.Name) })

	raw, err := json.Marshal(clean)
	if err != nil {
		return fmt.Errorf("encoding the tools of node %s: %w", nodeID, err)
	}

	return s.write(ctx, func(q *store.Queries, _ int64) error {
		n, err := q.SetNodeTools(ctx, store.SetNodeToolsParams{Tools: nullString(string(raw)), ID: nodeID})

		return oneRow(n, err, "node", nodeID)
	})
}

// DrainNode stops new work on a node; its running Dispatches go on.
func (s *Service) DrainNode(ctx context.Context, nodeID string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetNodeStatus(ctx, store.SetNodeStatusParams{Now: now, Status: string(NodeDrained), ID: nodeID})

		return oneRow(n, err, "node", nodeID)
	})
}

// ResumeNode lets a node take new work again and clears its unavailable mark.
func (s *Service) ResumeNode(ctx context.Context, nodeID string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.ResumeNode(ctx, store.ResumeNodeParams{Now: now, ID: nodeID})

		return oneRow(n, err, "node", nodeID)
	})
}

// GetNode returns one node, with whether it is connected and its load.
func (s *Service) GetNode(ctx context.Context, id string) (Node, error) {
	p, err := loadPlacement(ctx, s.read(), s.clock.Now().UnixMilli())
	if err != nil {
		return Node{}, err
	}

	n, ok := p.nodes[id]
	if !ok {
		return Node{}, fmt.Errorf("%w: node %s", ErrNotFound, id)
	}

	return p.nodeOut(n), nil
}

// ListNodes returns every node by name.
func (s *Service) ListNodes(ctx context.Context) ([]Node, error) {
	p, err := loadPlacement(ctx, s.read(), s.clock.Now().UnixMilli())
	if err != nil {
		return nil, err
	}

	out := make([]Node, 0, len(p.order))
	for _, n := range p.order {
		out = append(out, p.nodeOut(n))
	}

	return out, nil
}

// AddAccount records an account for a runtime, placed after the others.
func (s *Service) AddAccount(ctx context.Context, runtime, label string) (Account, error) {
	if runtime == "" || strings.TrimSpace(label) == "" {
		return Account{}, fmt.Errorf("%w: an account needs a runtime and a label", ErrInvalid)
	}

	id := s.newID("acc")

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.InsertAccount(ctx, store.InsertAccountParams{
			ID: id, Runtime: runtime, Label: strings.TrimSpace(label), Now: now,
		}); err != nil {
			return fmt.Errorf("%w: inserting account %s/%s: %w", ErrConflict, runtime, label, err)
		}

		return nil
	})
	if err != nil {
		return Account{}, fmt.Errorf("adding an account: %w", err)
	}

	return s.getAccount(ctx, id)
}

// DisableAccount keeps placement off an account.
func (s *Service) DisableAccount(ctx context.Context, id string) error {
	return s.setAccountStatus(ctx, id, AccountDisabled)
}

// EnableAccount lets placement use an account again.
func (s *Service) EnableAccount(ctx context.Context, id string) error {
	return s.setAccountStatus(ctx, id, AccountActive)
}

func (s *Service) setAccountStatus(ctx context.Context, id string, status AccountStatus) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.SetAccountStatus(ctx, store.SetAccountStatusParams{Now: now, Status: string(status), ID: id})

		return oneRow(n, err, "account", id)
	})
}

// MoveAccount moves an account one place up or down among the accounts of
// its runtime, which placement and the gateway take in order. An account at
// the end it is moved towards stays where it is. Positions are written again
// from 1, so two accounts never share one.
func (s *Service) MoveAccount(ctx context.Context, id string, up bool) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		moved, err := q.GetAccount(ctx, id)
		if err != nil {
			return notFound(err, "account", id)
		}

		all, err := q.ListAccounts(ctx)
		if err != nil {
			return fmt.Errorf("listing accounts: %w", err)
		}

		var order []store.Account

		at := -1

		for _, a := range all {
			if a.Runtime != moved.Runtime {
				continue
			}

			if a.ID == id {
				at = len(order)
			}

			order = append(order, a)
		}

		to := at + 1
		if up {
			to = at - 1
		}

		if to >= 0 && to < len(order) {
			order[at], order[to] = order[to], order[at]
		}

		for i, a := range order {
			if a.Position == int64(i+1) {
				continue
			}

			n, err := q.SetAccountPosition(ctx, store.SetAccountPositionParams{Now: now, Position: int64(i + 1), ID: a.ID})
			if err := oneRow(n, err, "account", a.ID); err != nil {
				return err
			}
		}

		return nil
	})
}

// ListAccounts returns every account by runtime and position.
func (s *Service) ListAccounts(ctx context.Context) ([]Account, error) {
	p, err := loadPlacement(ctx, s.read(), s.clock.Now().UnixMilli())
	if err != nil {
		return nil, err
	}

	out := make([]Account, 0, len(p.accounts))
	for _, a := range p.accounts {
		out = append(out, p.accountOut(a))
	}

	return out, nil
}

func (s *Service) getAccount(ctx context.Context, id string) (Account, error) {
	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return Account{}, err
	}

	for _, a := range accounts {
		if a.ID == id {
			return a, nil
		}
	}

	return Account{}, fmt.Errorf("%w: account %s", ErrNotFound, id)
}

// nullPositive keeps a size a node reported; zero or less means it did not.
func nullPositive(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: v > 0} }

func validInt(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: true} }

func oneRow(n int64, err error, kind, id string) error {
	if err != nil {
		return fmt.Errorf("updating %s %s: %w", kind, id, err)
	}

	if n != 1 {
		return fmt.Errorf("%w: %s %s", ErrNotFound, kind, id)
	}

	return nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}

	return s
}
