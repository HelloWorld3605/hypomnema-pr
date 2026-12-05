package orchestration

import (
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/policyrefusal"
)

// DispatchStatus is where a Dispatch, one attempt at a Task, stands.
type DispatchStatus string

// Dispatch statuses. unknown and stop_unknown are not final: a report from
// the proven epoch, a reattach, or the node's next hello (NodeConnect) ends
// them.
const (
	DispatchQueued      DispatchStatus = "queued"
	DispatchStarting    DispatchStatus = "starting"
	DispatchRunning     DispatchStatus = "running"
	DispatchStopping    DispatchStatus = "stopping"
	DispatchUnknown     DispatchStatus = "unknown"
	DispatchStopUnknown DispatchStatus = "stop_unknown"
	DispatchSucceeded   DispatchStatus = "succeeded"
	DispatchFailed      DispatchStatus = "failed"
	DispatchCanceled    DispatchStatus = "canceled"
	DispatchExpired     DispatchStatus = "expired"
	DispatchAbandoned   DispatchStatus = "abandoned"
	// DispatchGated: the worker ended to wait for a decision (a Gate); the Conversation can continue.
	DispatchGated DispatchStatus = "gated"
)

// FailureClass says why a Dispatch failed, which decides what the Task does next.
type FailureClass string

// Failure classes.
const (
	// FailureNone: the Dispatch succeeded.
	FailureNone FailureClass = ""
	// FailureStartFailed: the launch failed before the CLI ran. Counts toward the breaker.
	FailureStartFailed FailureClass = "start_failed"
	// FailureNeedsAuth: the account needs a login. The Task is blocked, never retried automatically.
	FailureNeedsAuth FailureClass = "needs_auth"
	// FailureRateLimited: the account hit a limit. Not counted; the account cools down on every node.
	FailureRateLimited FailureClass = "rate_limited"
	// FailureWorkerError: the worker reported a failure. Counts toward the breaker.
	FailureWorkerError FailureClass = "worker_error"
	// FailureLost: an unknown Dispatch was settled as gone. Counts toward the breaker.
	FailureLost FailureClass = "lost"
	// FailurePolicyRefusal: the provider refused the worker's request for its safety policy (issue #1413). The Task
	// is blocked, never retried automatically, and the failure is not counted, as Codex never retries its typed
	// CyberPolicy and BioPolicy errors (codex-rs/protocol/src/error.rs, RetryPolicy::Never).
	FailurePolicyRefusal FailureClass = policyrefusal.Class
)

// UnknownCause says why a Dispatch's outcome is unknown.
type UnknownCause string

// Causes of an unknown outcome.
const (
	UnknownNone UnknownCause = ""
	// UnknownLeaseLost: the node stopped renewing the lease; the worker may still run.
	UnknownLeaseLost UnknownCause = "lease_lost"
	// UnknownExitedUnreported: the process exited without a report.
	UnknownExitedUnreported UnknownCause = "exited_unreported"
	// UnknownStopTimeout: a stop was not confirmed in time.
	UnknownStopTimeout UnknownCause = "stop_timeout"
)

// ConversationStatus is whether a Conversation can be continued.
type ConversationStatus string

// Conversation statuses.
const (
	ConversationOpen   ConversationStatus = "open"
	ConversationClosed ConversationStatus = "closed"
)

// CloseReason says why a Conversation was closed.
type CloseReason string

// Reasons a Conversation is closed.
const (
	CloseNone CloseReason = ""
	// CloseInterrupted: a Dispatch ended without a first-hand report; the next one starts fresh.
	CloseInterrupted CloseReason = "interrupted"
	// CloseNeverStarted: its only Dispatch expired before the CLI session existed.
	CloseNeverStarted CloseReason = "never_started"
	// CloseSuperseded: a new Conversation was opened for the Task.
	CloseSuperseded CloseReason = "superseded"
	// CloseContextOverflow: its CLI session outgrew the model's context window, so resuming it fails again; the
	// next Dispatch starts a new one, as Codex's error says to (codex-rs/protocol/src/error.rs:146-149) and OpenClaw
	// tells the user to /new (src/shared/assistant-error-format.ts:38) (issue #1052).
	CloseContextOverflow CloseReason = "context_overflow"
)

// Settled reports whether the Dispatch has ended for good.
func (d Dispatch) Settled() bool { return d.Status.settled() }

// Dispatch is one attempt at a Task, on one node, inside one Conversation.
type Dispatch struct {
	ID             string
	TaskID         string
	ConversationID string
	NodeID         string
	Status         DispatchStatus
	// Epoch grows each time a node takes the Dispatch; node calls must name the current one.
	Epoch        int
	FailureClass FailureClass
	UnknownCause UnknownCause
	// Recovery: the worker is told the previous attempt was interrupted.
	Recovery        bool
	Result          *Result
	ResetsAt        *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	StartedAt       *time.Time
	LeaseExpiresAt  *time.Time
	ProgressAt      *time.Time
	StopRequestedAt *time.Time
	StalledAt       *time.Time
	OverrunAt       *time.Time
	SettledAt       *time.Time
	// WaitingSince is set while the worker waits for an answer; Waited is the time spent waiting.
	WaitingSince *time.Time
	Waited       time.Duration
	// GateQuestionID is the answered Gate this Dispatch resumes from.
	GateQuestionID string
	// FollowUpID is the follow-up its worker is asked (issue #666).
	FollowUpID string
	// Model and Effort are what the Dispatch was asked to run with: the Task's
	// own, or its profile's; empty leaves the runtime's default.
	Model  string
	Effort string
	// ProfileVersionID is the profile version it ran with; empty before profiles.
	ProfileVersionID string
	ChainEntry       *int
	Runtime          string
	// FallbackFor is the profile the Task asked for, when the Dispatch ran
	// under a backup of it because every account of that profile's runtime
	// waited for a limit to reset; FallbackUntil is when the first was to be
	// free (issue #171).
	FallbackFor   string
	FallbackUntil *time.Time
	// Handoff: the Dispatch takes over a Task another worker began and left
	// when its account met a limit (issue #187). It runs in that worker's
	// worktree with a session of its own, and its worker is told so.
	Handoff bool
	// Activity is one line about the newest thing the worker said or did.
	Activity string
	// StalledReason says why the control plane stopped the worker, which
	// looped (issue #359): the Dispatch ends failed with it as its summary.
	StalledReason string
}

// Conversation is the worker's CLI session for one Task: one node, worktree,
// runtime and account. A later Dispatch can continue it.
type Conversation struct {
	ID            string
	TaskID        string
	NodeID        string
	Worktree      string
	Runtime       string
	AccountRef    string
	CLISessionRef string
	Status        ConversationStatus
	CloseReason   CloseReason
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Result is what a worker reports when it finishes.
type Result struct {
	Summary  string     `json:"summary"`
	Evidence []Evidence `json:"evidence,omitempty"`
	Exit     Exit       `json:"exit"`
	Usage    *Usage     `json:"usage,omitempty"`
	// CoolingCode is why a rate_limited worker's account cools, when its worker said (issue #1956): usage_limit for
	// an agy worker whose quota is used up, auth for one Google suspended. Empty is rate_limit.
	CoolingCode string `json:"cooling_code,omitempty"`
}

// Evidence points at something the work produced (a pull request, a commit, a CI run).
type Evidence struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// Exit is how the worker process ended.
type Exit struct {
	Kind   string `json:"kind"`
	Code   *int   `json:"code,omitempty"`
	Signal string `json:"signal,omitempty"`
	// Reason is oom_killed when the kernel killed a process of the worker for memory (issue #1313).
	Reason string `json:"reason,omitempty"`
}

// Usage is what the runtime reports it used, when it reports it.
type Usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	// Reasoning is the thought tokens, a part of Output, where the runtime says (issues #1996, #2106).
	Reasoning int64 `json:"reasoning,omitempty"`
}

// DispatchSpec says where a new Dispatch runs. Continue asks to continue the
// Task's open Conversation; otherwise a new Conversation is opened on NodeID,
// Worktree, Runtime and AccountRef.
type DispatchSpec struct {
	Continue   bool
	NodeID     string
	Worktree   string
	Runtime    string
	AccountRef string
}

// NodeCall identifies a call from a node about one Dispatch. RequestID makes
// a repeated call return the stored response instead of acting twice.
type NodeCall struct {
	NodeID     string
	DispatchID string
	Epoch      int
	RequestID  string
	// ConfirmsExits says an exited report of this call is confirmed (issue #1548), so it confirms a stop that was not
	// confirmed in time: its payload says so (nodeproto.Exited.Confirmed), or the node said at its last hello that it
	// reports a worker's exit only once it is confirmed (HelloRequest.ConfirmsExits). A node with an exit its earlier
	// release queued does not say the latter, so the report's own word is what counts for a new one (review round 2
	// of PR #1709). It is not part of the call's payload: a receipt matches with or without it, as a control plane
	// that does not read it hashes none.
	ConfirmsExits bool
	// Checkpoint is optional hidden Git snapshot metadata captured by the node at turn start/end (issue #1980).
	// Like ConfirmsExits, it is excluded from receipt payload hashing so retries stay backwards-compatible.
	Checkpoint *ReportedCheckpoint
	// BackgroundWork is set on a ReportHeartbeat when the worker is actively waiting on an in-turn non-daemon
	// backgrounded command (issue #2057), so Heartbeat refreshes progress_at instead of letting StallAfter
	// escalate a healthy silent turn. Like ConfirmsExits and Checkpoint, it is excluded from receipt payload
	// hashing so retries stay backwards-compatible.
	BackgroundWork bool
}

// Outcome is a worker's final report: success when Class is FailureNone.
// ResetsAt is when a rate limit ends, if the runtime said.
type Outcome struct {
	Class    FailureClass
	ResetsAt *time.Time
	Result   Result
	// Gate: the worker ended to wait for this decision.
	Gate *Ask
	// ContextOverflow: the worker_error was the CLI's session outgrowing the model's context window; the
	// Conversation is closed so the next Dispatch starts a new session (issue #1052). Left out of the JSON when
	// false, so a report hashes as before it (payloadHash) and a node's repeat across the upgrade matches its receipt.
	ContextOverflow bool `json:",omitempty"`
	// ResumeFailed: a resumed Dispatch failed before completing a turn, so the Conversation is closed and the next
	// Dispatch falls back to the hand-off path without tripping the breaker (issue #688).
	ResumeFailed bool `json:",omitempty"`
}

// Accepted is the reply to AcceptDispatch and ReattachDispatch.
type Accepted struct {
	Epoch          int       `json:"epoch"`
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	Recovery       bool      `json:"recovery"`
	CLISessionRef  string    `json:"cli_session_ref,omitempty"`
	// Gate is the answered decision this Dispatch resumes from, for the worker's instructions.
	Gate *Question `json:"gate,omitempty"`
	// FollowUp is the note of the follow-up the worker is asked (issue #666).
	FollowUp string `json:"follow_up,omitempty"`
}

// Beat is the reply to a heartbeat. StopRequested tells the node to stop the worker.
type Beat struct {
	LeaseExpiresAt time.Time `json:"lease_expires_at"`
	StopRequested  bool      `json:"stop_requested"`
	// Answers are answered questions the node has not acknowledged yet.
	Answers []Question `json:"answers"`
	// Messages are live steer messages the node has not acknowledged yet (issue #688).
	Messages []DispatchMessage `json:"messages,omitempty"`
}

// EffectPhase is whether an outside effect is about to happen or has happened.
type EffectPhase string

// Effect phases.
const (
	EffectIntent EffectPhase = "intent"
	EffectDone   EffectPhase = "done"
)

// Effect is an outside effect of a Dispatch (push, pull request, message).
// An intent without a done is what the coordinator checks when settling an
// unknown Dispatch; effects are never replayed automatically.
type Effect struct {
	Seq     int
	Kind    string
	Ref     string
	Phase   EffectPhase
	Payload string
}

// EscalationKind names something the coordinator or the owner must look at.
type EscalationKind string

// Escalations raised by the reaper.
const (
	// EscalationStalled: a running Dispatch made no progress for StallAfter.
	EscalationStalled EscalationKind = "stalled"
	// EscalationOverrun: a Dispatch has run for MaxDuration.
	EscalationOverrun EscalationKind = "overrun"
	// EscalationNodeUnavailable: the node let ExpiriesBeforeUnavailable Dispatches expire within NodeExpiryWindow.
	EscalationNodeUnavailable EscalationKind = "node_unavailable"
	// EscalationQuestionReminder: a question to the owner is still open (after ReminderFirst, then every ReminderEvery),
	// or one to the coordinator has been open CoordinatorQuestionWait, once (reason unanswered_by_coordinator, issue #2091).
	EscalationQuestionReminder EscalationKind = "question_reminder"
	// EscalationUnplaceable: a ready Task found no node or no account for UnplaceableAfter.
	EscalationUnplaceable EscalationKind = "unplaceable"
	// EscalationAccountCooling: a rate limit cooled an account for more than
	// AccountCoolingAlert while every other account of its runtime cools too.
	EscalationAccountCooling EscalationKind = "account_cooling"
	// EscalationFallback: a Task runs under a backup of its profile, whose
	// accounts wait for a limit to reset. Once per Run for each stretch of
	// the limit, as OpenMausBot tells a bot's owner once (limit-notices.ts).
	EscalationFallback EscalationKind = "fallback"
	// EscalationRepeatedFailure: a Task's Dispatch failed with the same
	// failure class, and the same unknown cause, as its previous failed
	// Dispatch (issue #856). Raised at each such failure from the second; the
	// Task is not stopped, its retries go on.
	EscalationRepeatedFailure EscalationKind = "repeated_failure"
	// EscalationPullRequest: the pull request a succeeded Task left with auto-merge on merged, was closed,
	// conflicts or failed a required check (issue #1053, pullrequests.go).
	EscalationPullRequest EscalationKind = "pull_request"
	// EscalationMergedCI: the CI on the base of a Task's merged pull request ended, at its merge commit or a later
	// commit that contains it (issue #1780, mergedci.go).
	EscalationMergedCI EscalationKind = "merged_ci"
	// EscalationReview: the control plane could not create the reviewer Task of a green pull request's head (issue
	// #1801, reviewstart.go); once per Task and head.
	EscalationReview EscalationKind = "review"
	// EscalationReviewRound: after the verdict of a followed pull request's head the control plane created the fix
	// round of an incorrect one, or asked the author to turn auto-merge on after a correct one with its checks green
	// (issue #2091, reviewrounds.go); once per head and step.
	EscalationReviewRound EscalationKind = "review_round"
)

// Reasons a Task is unplaceable.
const (
	ReasonNoNode    = "no_node"
	ReasonNoAccount = "no_account"
	// ReasonAccountsCooling: every account of the runtime cools down or is occupied
	// by another native worker. A Task that waits for one is not escalated by it.
	ReasonAccountsCooling = "accounts_cooling"
	// ReasonUsageLimit: every active worker account of the runtime rests in
	// account_cooldowns (none is free or merely occupied by an active worker) and at
	// least one rests on CoolingUsageLimit (issue #2027). Distinguishes exhausted
	// quota from accounts busy running native workers.
	ReasonUsageLimit = "usage_limit"
	// ReasonNeedsGateway: a Claude Code worker runs only through the model
	// gateway, and the Task's profile, or its own runtime, names no provider
	// of kind model_gateway (issue #381).
	ReasonNeedsGateway = "needs_gateway"
	// ReasonNoNodeReaches is followed by the git host: "no_node_reaches:gitlab.company.example".
	ReasonNoNodeReaches = "no_node_reaches:"
	// ReasonNoNodeHasTool is followed by the tool: "no_node_has_tool:gws". The
	// Run uses an account whose tool no connected node has installed yet.
	ReasonNoNodeHasTool = "no_node_has_tool:"
	// ReasonNodesFull: a node could run the Task and would fit its request
	// when empty, but every such node is full now, by the requests of what it
	// runs or by its cap (issues #660, #731). Unlike ReasonNoNode it resolves
	// by itself and is not escalated.
	ReasonNodesFull = "nodes_full"
	// ReasonNoNodeFits: a node could run the Task, but its request is larger
	// than the allocatable of every such node (issue #731), as Kubernetes
	// marks such a pod Unresolvable (helper/resource_fit.go:166, 176). Waiting
	// frees nothing, so it is escalated after UnplaceableAfter like
	// ReasonNoNode.
	ReasonNoNodeFits = "no_node_fits"
	// ReasonNodesLowMemory: a node could run the Task, but every such node has
	// less than NodeMemoryFloor available (issue #731). Nothing Hypomnema does
	// is sure to free the memory, so it is escalated after UnplaceableAfter
	// like ReasonNoNode.
	ReasonNodesLowMemory = "nodes_low_memory"
)

// Escalation is one thing the reaper or the scheduler found.
type Escalation struct {
	Kind       EscalationKind
	DispatchID string
	TaskID     string
	NodeID     string
	QuestionID string
	AccountRef string
	Reason     string
	// Profile, Fallback and Until say which profile was out of quota, which
	// one took the Task, and when the first is free again.
	Profile  string
	Fallback string
	Until    int64
	// Count and Dispatches say how many failed Dispatches in a row a
	// repeated failure counts, and which, newest first.
	Count      int
	Dispatches []string
}

// Reaped is what one Reap did.
type Reaped struct {
	Expired     []string
	Unknown     []string
	StopUnknown []string
	Lost        []string
	Escalations []Escalation
}
