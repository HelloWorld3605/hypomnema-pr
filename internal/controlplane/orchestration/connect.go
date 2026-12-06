package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// What a connected node is told (issue #32). On each connect the node lists
// the Dispatches it still holds and is told what to do with each (Omnara's
// process dispositions, internal/daemonprotocol/protocol.go); while it stays
// connected it is offered its queued Dispatches, the stops asked of it and
// the answers its workers wait for.

// Claim is a Dispatch a node still holds when it connects, at the epoch it
// last accepted.
type Claim struct {
	DispatchID string `json:"dispatch_id"`
	Epoch      int    `json:"epoch"`
}

// DispositionKind says what a node does with a Dispatch it claims.
type DispositionKind string

// Dispositions.
const (
	// DispositionRetain: the Dispatch is still the node's at that epoch; carry on.
	// Its lease is renewed with the answer. A stop that was not confirmed in time
	// is retained too, and each heartbeat asks for it again (issue #1548).
	DispositionRetain DispositionKind = "retain"
	// DispositionReattach: its outcome was marked unknown while the node was
	// away; reattach to the same process (ReattachDispatch) or report it ended.
	// The node is told so too when its reattach was taken and its answer lost
	// (issue #1546): the reattach sent again gets the same answer.
	DispositionReattach DispositionKind = "reattach"
	// DispositionRelease: it is no longer the node's (settled, never accepted,
	// another epoch or unknown); stop its worker and clean up.
	DispositionRelease DispositionKind = "release"
)

// Disposition is the answer for one Claim.
type Disposition struct {
	DispatchID string          `json:"dispatch_id"`
	Kind       DispositionKind `json:"kind"`
}

// What a Dispatch settled at a node's hello is told, after Omnara's reasons
// (machine_daemon_runtime_store.go:33, LocalProcessMissingAfterDaemonReconnectReason).
const (
	// summaryMissingAfterReconnect: the node came back and no longer holds the Dispatch.
	summaryMissingAfterReconnect = "Lost: the node reconnected without this Dispatch " +
		"(local_process_missing_after_node_reconnect)."
	// summaryNotStarted: the node holds it, but its worker never started, so there is nothing to reattach to.
	summaryNotStarted = "The worker never started before its outcome became unknown (execution_not_started)."
	// summaryUnknownTimeout: an unknown Dispatch was not recovered within UnknownTimeout (issue #1941).
	summaryUnknownTimeout = "Lost: the Dispatch remained unknown past the recovery timeout (unknown_timeout)."
	// summaryReattachLimit: the Dispatch exceeded MaxReattaches across node reconnects (issue #1941).
	summaryReattachLimit = "Lost: the Dispatch exceeded the reconnect reattach limit (reattach_limit_exceeded)."
	// summaryFirstPromptTimeout: the Dispatch made no progress at all within WorkerErrorFirstProgress (issue #1997).
	summaryFirstPromptTimeout = "Stopped: the worker made no progress within the first-prompt timeout."
	// summaryZombieNoProgress: the Dispatch made no semantic progress past ZombieNoProgressAfter (issue #1941).
	summaryZombieNoProgress = "Lost: the worker made no progress past the zombie timeout (no_progress_timeout)."
)

// Connected is what a node's hello found.
type Connected struct {
	// Dispositions answer each Dispatch the node claims.
	Dispositions []Disposition
	// Rebooted says the hello brought a boot ID other than the one saved, so the node's machine booted again since
	// its last hello that said one (issue #1608). Of hellos that come together with the same new ID, one says it.
	// It is said with the error too when the hello's own transaction committed and the Dispatch step after it
	// failed: the saved ID is the new one, so the node's retry finds no reboot to say.
	Rebooted bool
}

// NodeConnect records a node's hello and answers each Dispatch it claims.
// A node that lists every Dispatch it holds (Hello.ListsHeld) also ends the
// ones it no longer holds (issue #590). The boot ID the hello says changes
// none of the answers.
func (s *Service) NodeConnect(ctx context.Context, nodeID string, h Hello, claims []Claim) (Connected, error) {
	rebooted, err := s.nodeHello(ctx, nodeID, h)
	if err != nil {
		return Connected{}, err
	}

	out := make([]Disposition, 0, len(claims))

	// The hello's transaction committed; what it found stays said if the Dispatch step fails.
	err = s.write(ctx, func(q *store.Queries, now int64) error {
		out = out[:0]

		if h.ListsHeld {
			if err := s.settleMissing(ctx, q, now, nodeID, h.Held, claims); err != nil {
				return err
			}
		}

		for _, c := range claims {
			kind, err := s.disposition(ctx, q, now, nodeID, c)
			if err != nil {
				return err
			}

			out = append(out, Disposition{DispatchID: c.DispatchID, Kind: kind})
		}

		return nil
	})
	if err != nil {
		return Connected{Rebooted: rebooted}, err
	}

	return Connected{Dispositions: out, Rebooted: rebooted}, nil
}

// settleMissing ends, as lost, every Dispatch whose worker may run on the
// node and that the node neither claims nor holds (Omnara's daemon
// reconciliation, machine_daemon_reconciliation_store.go:54-92: a process
// the reconnecting daemon does not claim is completed with
// local_process_missing_after_daemon_reconnect). A held Dispatch the node
// does not claim is one whose accept or final report is still queued in its
// outbox; that report settles it. The settlement is not first-hand, so the
// Conversation is closed; a cancel that was asked for cancels the Task.
func (s *Service) settleMissing(ctx context.Context, q *store.Queries, now int64, nodeID string, held []string,
	claims []Claim,
) error {
	live, err := q.ListLiveDispatchesOfNode(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("listing the dispatches of node %s: %w", nodeID, err)
	}

	holds := make(map[string]bool, len(held)+len(claims))
	for _, id := range held {
		holds[id] = true
	}

	for _, c := range claims {
		holds[c.DispatchID] = true
	}

	for _, d := range live {
		if holds[d.ID] {
			continue
		}

		if err := s.settle(ctx, q, now, d, DispatchFailed, FailureLost,
			&Result{Summary: summaryMissingAfterReconnect}, nil, false); err != nil {
			return err
		}
	}

	return nil
}

func (s *Service) disposition(ctx context.Context, q *store.Queries, now int64, nodeID string,
	c Claim,
) (DispositionKind, error) {
	d, err := q.GetDispatch(ctx, c.DispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return DispositionRelease, nil
	}

	if err != nil {
		return "", fmt.Errorf("reading claimed dispatch %s: %w", c.DispatchID, err)
	}

	status := DispatchStatus(d.Status)
	unknown := status == DispatchUnknown || status == DispatchStopUnknown
	started := status == DispatchRunning || status == DispatchStopping

	// The order is the joint design's for issues #1546 and #1548 (D2): the control plane's committed state decides
	// each claim, as Omnara's reconciliation does (machine_daemon_reconciliation_store.go:356-428).
	switch {
	case d.NodeID != nodeID || status.settled() || status == DispatchQueued:
		// A queued Dispatch was never accepted, so nothing of it runs; it is offered again.
		return DispositionRelease, nil
	case unknown && !d.ProcessRef.Valid:
		// Its worker never started, so a reattach, which names the process, cannot match
		// (Omnara fails a claimed process whose execution was never committed,
		// execution_not_started). The node is told to release it.
		if err := s.settle(ctx, q, now, d, DispatchFailed, FailureStartFailed,
			&Result{Summary: summaryNotStarted}, nil, false); err != nil {
			return "", err
		}

		return DispositionRelease, nil
	case status == DispatchStopUnknown && int(d.Epoch) == c.Epoch:
		// A stop that was not confirmed stays the node's at the same epoch, never assumed stopped (issue #1548): the
		// lease comes back, and each heartbeat asks for the stop again until the node confirms it (Omnara sends an
		// accepted terminate again, machine_daemon_reconciliation_store.go:650-656).
		return retain(ctx, q, now, d)
	case status == DispatchStopUnknown:
		return DispositionRelease, nil
	case status == DispatchUnknown:
		if summary := zombieReattachSummary(d, now); summary != "" {
			if err := s.settle(ctx, q, now, d, DispatchFailed, FailureLost,
				&Result{Summary: summary}, nil, false); err != nil {
				return "", err
			}

			return DispositionRelease, nil
		}

		return DispositionReattach, nil
	case started && d.ProcessRef.Valid && int(d.Epoch) == c.Epoch+1:
		// The node's reattach was taken and it restarted before it read the answer (issue #1546). Its reattach,
		// sent again, gets the same answer (reattachTaken); the lease is renewed meanwhile, as at a retain.
		if err := renewLease(ctx, q, now, d); err != nil {
			return "", err
		}

		return DispositionReattach, nil
	case int(d.Epoch) == c.Epoch:
		return retain(ctx, q, now, d)
	default:
		return DispositionRelease, nil
	}
}

// zombieReattachSummary returns a non-empty settlement summary when an unknown
// Dispatch has exceeded its reattach budget or no-progress timeout and must be
// released instead of reattached (issue #1941).
func zombieReattachSummary(d store.Dispatch, now int64) string {
	if d.Epoch >= 1+MaxReattaches {
		return summaryReattachLimit
	}

	if !d.WaitingSince.Valid && d.ProgressAt.Valid && d.ProgressAt.Int64 <= now-ZombieNoProgressAfter.Milliseconds() {
		return summaryZombieNoProgress
	}

	return ""
}

// retain renews the lease of a Dispatch the node is told to retain: it may
// have run out while the control plane was down, and a lease that ran out is
// never renewed by a heartbeat (issue #833). Omnara's registration ends the
// same way, by renewing the lease of the runtime it reconciled
// (machine_daemon_runtime_store.go:218-233, "finalize daemon runtime
// registration lease").
func retain(ctx context.Context, q *store.Queries, now int64, d store.Dispatch) (DispositionKind, error) {
	if err := renewLease(ctx, q, now, d); err != nil {
		return "", err
	}

	return DispositionRetain, nil
}

func renewLease(ctx context.Context, q *store.Queries, now int64, d store.Dispatch) error {
	if _, err := q.RetainLease(ctx, store.RetainLeaseParams{
		Now: now, LeaseExpiresAt: now + LeaseDuration.Milliseconds(), ID: d.ID, Epoch: d.Epoch,
	}); err != nil {
		return fmt.Errorf("renewing the lease of claimed dispatch %s: %w", d.ID, err)
	}

	return nil
}

// Offer is a queued Dispatch with what the node needs to prepare it.
type Offer struct {
	DispatchID string `json:"dispatch_id"`
	TaskID     string `json:"task_id"`
	RunID      string `json:"run_id"`
	Profile    string `json:"profile"`
	RoleRouted bool   `json:"role_routed,omitempty"`
	// Instruction is the profile's, added to the worker's built-in instructions.
	Instruction string `json:"instruction,omitempty"`
	// Memory is what the agent keeps across its workers, and OwnerMemory what
	// every worker and Bot is told about the owner (issue #21): entries one per
	// line, as they were when the offer was made.
	Memory      string `json:"memory,omitempty"`
	OwnerMemory string `json:"owner_memory,omitempty"`
	// MemoryNotes lists the notes of the agent's memory (issue #589), each its
	// path and size, which the worker reads with the memory's tool when needed.
	MemoryNotes []string `json:"memory_notes,omitempty"`
	Spec        string   `json:"spec"`
	Repo        string   `json:"repo,omitempty"`
	// RepoHost and RepoKind say where Repo is and how that host is used.
	RepoHost string `json:"repo_host,omitempty"`
	RepoKind string `json:"repo_kind,omitempty"`
	// RepoToken is the host's token for this Dispatch. Orchestration never
	// fills it: the node API does, from the vault, as it sends the offer.
	RepoToken string `json:"repo_token,omitempty"`
	// GitName and GitEmail name the commit author. With a personal token they also name the committer.
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	// GitCommitterName and GitCommitterEmail name the App's bot for an App-backed offer (issue #1312).
	GitCommitterName  string `json:"git_committer_name,omitempty"`
	GitCommitterEmail string `json:"git_committer_email,omitempty"`
	// GitCoAuthor is the fallback Co-authored-by trailer when the App's bot authors a commit.
	GitCoAuthor string `json:"git_co_author,omitempty"`
	// RepoSSHURL is where the node clones Repo from over SSH, when the owner
	// registered it with one (issue #625).
	RepoSSHURL string `json:"repo_ssh_url,omitempty"`
	// ModelKey is the model gateway's key for this Dispatch, when the gateway
	// serves its model. Orchestration never fills it: the node API does, as
	// it sends the offer.
	ModelKey string `json:"model_key,omitempty"`
	// ModelAPI is the wire a worker that can choose one speaks to the gateway for the model: "anthropic-messages"
	// for a Claude subscription's, "openai-responses" for a Codex subscription's, empty for chat (issue #549).
	ModelAPI string `json:"model_api,omitempty"`
	// ModelContextWindow and ModelMaxOutput are the gateway's sizes of the model, in tokens, when it knows them
	// (issue #1019). Orchestration never fills them: the node API does, as it sends the offer.
	ModelContextWindow int64 `json:"model_context_window,omitempty"`
	ModelMaxOutput     int64 `json:"model_max_output,omitempty"`
	// AgyCredentials is the token pair of the Antigravity account an agy worker runs under (issue #1956).
	// Orchestration never fills it: the node API does, as it sends the offer.
	AgyCredentials *nodeproto.AgyCredentials `json:"agy_credentials,omitempty"`
	// Uses are the Connections the Run's workers may use; AgentKey is this
	// Dispatch's own key to ask for their tokens. Orchestration never fills
	// the key: the node API does, as it sends the offer.
	Uses     []string `json:"uses,omitempty"`
	AgentKey string   `json:"agent_key,omitempty"`
	// Device is set by the node API as the offer is sent: the device every
	// worker is given, while a node holds one (issue #417).
	Device string `json:"device,omitempty"`
	Base   string `json:"base,omitempty"`
	// PushBranch is the branch publish_branch pushes the Task's commits to, when it is not the Task's own hyp/<id>:
	// the branch of the Task it continues. StartFrom is the branch its worktree starts from and PRBase the base of
	// the pull request it opens, when they are not Base (issue #690).
	PushBranch     string `json:"push_branch,omitempty"`
	StartFrom      string `json:"start_from,omitempty"`
	PRBase         string `json:"pr_base,omitempty"`
	ConversationID string `json:"conversation_id"`
	Worktree       string `json:"worktree"`
	Runtime        string `json:"runtime"`
	AccountRef     string `json:"account_ref"`
	// CLISessionRef is set when the Dispatch continues a Conversation.
	CLISessionRef string `json:"cli_session_ref,omitempty"`
	Model         string `json:"model,omitempty"`
	Effort        string `json:"effort,omitempty"`
	// Skills are the skills the worker is given, each at the revision
	// recorded when the Dispatch was made (issue #21).
	Skills []nodeproto.Skill `json:"skills,omitempty"`
	// Tools are set by the node API as the offer is sent: the names of the
	// tools the worker gets, from which its node writes the "Tools" block
	// (issue #723).
	Tools []string `json:"tools,omitempty"`
	// QuestionParts is set by the node API as the offer is sent: this control
	// plane keeps a question's several decisions (issue #1219).
	QuestionParts bool `json:"question_parts,omitempty"`
	// GitHubApp is set by the node API as the offer is sent: the owner's GitHub App covers the repository, the
	// offer carries no token, and the node asks for one at each use (issue #1262).
	GitHubApp bool `json:"github_app,omitempty"`
	// MemoryLimit is the worker's own memory ceiling, in bytes, from its profile version's limits.memory (issue
	// #1313); 0 for none.
	MemoryLimit int64 `json:"memory_limit,omitempty"`
}

// StopRequest is a stop asked of a Dispatch on the node.
type StopRequest struct {
	DispatchID string `json:"dispatch_id"`
	Epoch      int    `json:"epoch"`
}

// Pending is what a connected node is to be told now.
type Pending struct {
	Offers   []Offer
	Stops    []StopRequest
	Answers  []Question
	Messages []DispatchMessage
}

// NodePending returns the node's queued Dispatches, the stops asked of it and
// the answers not yet acknowledged. Sending them again is harmless: accepting
// twice is refused, and stops and answers are idempotent on the node.
func (s *Service) NodePending(ctx context.Context, nodeID string) (Pending, error) {
	q := s.read()

	queued, err := q.ListQueuedDispatchesOfNode(ctx, nodeID)
	if err != nil {
		return Pending{}, fmt.Errorf("listing queued dispatches of %s: %w", nodeID, err)
	}

	out := Pending{Offers: []Offer{}, Stops: []StopRequest{}, Answers: []Question{}, Messages: []DispatchMessage{}}

	for _, d := range queued {
		o, err := offerOf(ctx, q, d)
		if err != nil {
			return Pending{}, err
		}

		out.Offers = append(out.Offers, o)
	}

	stops, err := q.ListStoppingDispatchesOfNode(ctx, nodeID)
	if err != nil {
		return Pending{}, fmt.Errorf("listing stops of %s: %w", nodeID, err)
	}

	for _, r := range stops {
		out.Stops = append(out.Stops, StopRequest{DispatchID: r.ID, Epoch: int(r.Epoch)})
	}

	answers, err := q.ListUndeliveredAnswersOfNode(ctx, nodeID)
	if err != nil {
		return Pending{}, fmt.Errorf("listing answers for %s: %w", nodeID, err)
	}

	for _, row := range answers {
		a, err := questionFromRow(row)
		if err != nil {
			return Pending{}, err
		}

		out.Answers = append(out.Answers, a)
	}

	msgs, err := q.ListUndeliveredMessagesOfNode(ctx, nodeID)
	if err != nil {
		return Pending{}, fmt.Errorf("listing messages for %s: %w", nodeID, err)
	}

	for _, row := range msgs {
		out.Messages = append(out.Messages, dispatchMessageFromRow(row))
	}

	return out, nil
}

func offerOf(ctx context.Context, q *store.Queries, d store.Dispatch) (Offer, error) {
	task, err := q.GetTask(ctx, d.TaskID)
	if err != nil {
		return Offer{}, notFound(err, "task", d.TaskID)
	}

	run, err := q.GetRun(ctx, task.RunID)
	if err != nil {
		return Offer{}, notFound(err, "run", task.RunID)
	}

	conv, err := q.GetConversation(ctx, d.ConversationID)
	if err != nil {
		return Offer{}, notFound(err, "conversation", d.ConversationID)
	}

	var (
		instruction string
		limit       int64
	)

	agent := task.Profile
	// A Dispatch is the role's when it runs down the role's chain; one down its profile's fallbacks is the profile's,
	// a writer on every model of it (issue #1336).
	role := false

	if d.ProfileVersionID.Valid {
		v, err := q.GetProfileVersion(ctx, d.ProfileVersionID.String)
		if err != nil {
			return Offer{}, notFound(err, "profile version", d.ProfileVersionID.String)
		}

		instruction, agent, limit = v.Instructions.String, v.Profile, v.MemoryLimitBytes.Int64
		role = d.ChainEntry.Valid && roleRouted(v, task)
	}

	memory, err := memorystore.AgentMemoryTx(ctx, q, agent)
	if err != nil {
		return Offer{}, err
	}

	owner, err := memorystore.OwnerMemoryTx(ctx, q)
	if err != nil {
		return Offer{}, err
	}

	notes, err := memorystore.AgentNotesTx(ctx, q, agent)
	if err != nil {
		return Offer{}, err
	}

	// A worker that takes over another's work is told so with the Task.
	spec := task.Spec

	if d.Handoff == 1 {
		if spec, err = handoffSpec(ctx, q, d, task.Spec); err != nil {
			return Offer{}, err
		}
	}

	skills, err := dispatchSkills(ctx, q, d.ID)
	if err != nil {
		return Offer{}, err
	}

	host, kind, sshURL := run.RepoHost.String, "", ""

	if host != "" {
		h, err := gitHostOf(ctx, q, host)
		if err != nil {
			return Offer{}, err
		}

		kind = string(h.Kind)

		if sshURL, err = sshURLOf(ctx, q, host, run.Repo.String); err != nil {
			return Offer{}, err
		}
	}

	api, err := profilestore.ModelAPITx(ctx, q, conv.AccountRef, d.Model.String)
	if err != nil {
		return Offer{}, err
	}

	uses, err := dispatchUses(ctx, q, splitUses(run.Uses))
	if err != nil {
		return Offer{}, err
	}

	return Offer{
		ModelAPI:   api,
		DispatchID: d.ID, TaskID: task.ID, RunID: run.ID, Profile: task.Profile, Instruction: instruction,
		RoleRouted: role,
		Spec:       spec,
		Repo:       run.Repo.String, RepoHost: host, RepoKind: kind, RepoSSHURL: sshURL,
		Base: run.Base.String, ConversationID: conv.ID, Worktree: conv.Worktree,
		PushBranch: task.PushBranch.String, StartFrom: task.StartFrom.String, PRBase: task.PrBase.String,
		Runtime: conv.Runtime, AccountRef: conv.AccountRef, CLISessionRef: conv.CliSessionRef.String,
		Model: d.Model.String, Effort: d.Effort.String, Uses: uses, Skills: skills,
		Memory: datedMemory(memory.Entries), OwnerMemory: datedMemory(owner.Entries), MemoryNotes: notes,
		MemoryLimit: limit,
	}, nil
}

// datedMemory is a memory's entries as a worker's first message gives them, one a line, each after the day it was last
// written (issue #2176, agenttool.MemoryEntry). The offer keeps its one string, so a node of any version prints them.
func datedMemory(entries []memorystore.Entry) string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, agenttool.MemoryEntry(e.Text, e.UpdatedAt))
	}

	return strings.Join(lines, "\n")
}
