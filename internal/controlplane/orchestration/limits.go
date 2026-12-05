package orchestration

import (
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Timers and limits of the Dispatch lifecycle (issue #19, PR 2 design). Where
// a value comes from a reference it is named; the others are inferred.
const (
	// QueueTimeout: a Dispatch no node accepted by then expires (inferred).
	QueueTimeout = 5 * time.Minute
	// LeaseDuration: a node renews its lease about every LeaseDuration/3
	// (Omnigent pings every 30 s and drops a host after three missed).
	LeaseDuration = 90 * time.Second
	// StopTimeout: a stop the node acknowledged but did not confirm by then
	// becomes stop_unknown (inferred).
	StopTimeout = 30 * time.Second
	// StallAfter: a running Dispatch with no progress for this long is
	// escalated, never killed (inferred; Coder cancels a silent model stream
	// after 10 min). Progress is a tool that succeeded, read from the
	// transcript, not any sign of life (issue #359, OpenMausBot's
	// okToolCalls); the timer is the backstop behind the two guards below.
	StallAfter = 15 * time.Minute
	// StalledErrors: a running Dispatch whose worker called the same tool
	// with the same input and got the same error this many times in a row is
	// stopped and ends failed (issue #359; OpenHands' action_error threshold
	// of 3, OpenMausBot's "3 identical errors").
	StalledErrors = 3
	// StalledAttempts: a Task whose last this many Dispatches each ended
	// failed with tool results and none of them a success fails for good
	// instead of being retried (issue #359; OpenMausBot's two continuations
	// without a successful tool call).
	StalledAttempts = 2
	// MaxDuration: a Dispatch running this long is escalated (inferred).
	MaxDuration = 4 * time.Hour
	// UnknownTimeout: an unknown Dispatch whose node neither reattached nor
	// settled it within this long is reaped as lost (issue #1941; River's
	// JobRescuerRescueAfterDefault of 1 h, internal/maintenance/job_rescuer.go:30,
	// and Coder's hung-job reaper, coderd/jobreaper/detector.go:24-29).
	UnknownTimeout = time.Hour
	// MaxReattaches: how many times a Dispatch may reattach after losing its
	// lease before a further reconnect settles it as lost and releases it
	// (issue #1941; max epoch is 1 + MaxReattaches).
	MaxReattaches = 3
	// ZombieNoProgressAfter: a running or reattaching Dispatch that is not
	// waiting on a question and has made no semantic tool progress for this
	// long is reaped as lost (issue #1941; OpenClaw's watchdog separates
	// transport liveness from semantic progress, session-controller.watchdog.ts:67-68).
	ZombieNoProgressAfter = MaxDuration
	// BreakerFailures: the counted failure that fails the Task (Orca
	// DISPATCH_CIRCUIT_BREAK_FAILURES).
	BreakerFailures = 3
	// BackoffBase and BackoffMax bound the wait before a retry: BackoffBase ×
	// 2^(n−1), at most BackoffMax, ±BackoffJitter (inferred).
	BackoffBase   = 30 * time.Second
	BackoffMax    = 10 * time.Minute
	BackoffJitter = 0.2
	// RateLimitCooldown: how long an account cools down when a rate limit gives
	// no reset time (inferred).
	RateLimitCooldown = time.Minute
	// UsageLimitCooldown: how long an account whose worker said its quota is used up cools down when it names no
	// reset, and SuspendedCooldown one Google suspended for its terms (issue #1956): the waits the model gateway
	// rests an Antigravity account for the same words (modelgateway antigravityQuotaWait, from omp and the opencode
	// plugin; antigravitySuspended, from 9router-go).
	UsageLimitCooldown = 30 * time.Minute
	SuspendedCooldown  = 24 * time.Hour
	// RateLimitEntryRetries: consecutive rate_limited Dispatches on the same
	// chain entry before the scheduler advances to the next entry instead of
	// retrying it again when its reset passes (issue #1827). From:
	// hermes-agent's RATE_LIMIT_RETRIES = 1 (one initial attempt plus one
	// retry on the same credential before falling back,
	// agent/auxiliary_rate_limit_backoff.py:19-20, e93b3da9a8), 9router-go's
	// ComboMemberAttemptCap (internal/db/combo_attempt_cap.go:3-26, 5659531),
	// and CLIProxyAPI's requestRetry cap (sdk/cliproxy/auth/conductor_lifecycle.go:19-34,
	// c5e4a6d6).
	RateLimitEntryRetries = 2
	// RateLimitEntryMaxWait: accumulated rate_limited wait on one chain entry
	// across consecutive retries before advancing to the next entry (issue
	// #1827). From: CLIProxyAPI's maxRetryInterval
	// (sdk/cliproxy/auth/conductor_lifecycle.go:19-34, c5e4a6d6) and
	// hermes-agent's RATE_LIMIT_RETRY_AFTER_CAP
	// (agent/auxiliary_rate_limit_backoff.py:24-26, e93b3da9a8); 10 minutes
	// matches BackoffMax (inferred).
	RateLimitEntryMaxWait = 10 * time.Minute
	// WorkerErrorFallbacks: how many times a Task whose Dispatch ended worker_error moves to the next entry of its
	// chain before it fails (issue #1997). From: oh-my-opencode runtime_fallback max_fallback_attempts: 3
	// (docs/reference/configuration.md:1130-1166); applying it to a run that stops without finishing is inference.
	WorkerErrorFallbacks = 3
	// WorkerErrorFirstProgress: a role-routed Dispatch that made no progress at all this long after it started ends
	// worker_error (issue #1997). From: oh-my-opencode runtime_fallback first_prompt_timeout_seconds: 300.
	WorkerErrorFirstProgress = 5 * time.Minute
	// WorkerErrorEntryCooldown: how long a chain entry whose Dispatch ended worker_error is skipped by the other
	// Tasks of its role and kind (issue #1997). From: oh-my-opencode runtime_fallback cooldown_seconds: 60.
	WorkerErrorEntryCooldown = time.Minute
	// TaskExpiryPenaltyWindow ranks down nodes where this Task went unclaimed (Nomad's rescheduling penalty).
	TaskExpiryPenaltyWindow = time.Hour
	// ExpiriesBeforeUnavailable within NodeExpiryWindow escalate node_unavailable (Nezha's windowed offline rule).
	ExpiriesBeforeUnavailable = 3
	NodeExpiryWindow          = 30 * time.Minute
	// ReceiptRetention and ReceiptKeep bound the receipts kept (Orca).
	ReceiptRetention = 30 * 24 * time.Hour
	ReceiptKeep      = 10000
	// ItemRetention: a Dispatch's transcript items are dropped this long after it
	// settled (OpenClaw's pruneAfter of 30 days, applied to items; the Task,
	// its result and its evidence stay).
	ItemRetention = 30 * 24 * time.Hour
	// ReminderFirst and ReminderEvery: an open question to the owner is
	// escalated after ReminderFirst, then every ReminderEvery (inferred; no
	// reference reminds). A Gate never expires (Orca, Omnara).
	ReminderFirst = time.Hour
	ReminderEvery = 24 * time.Hour
	// CoordinatorQuestionWait: a question to the coordinator left open this long wakes the coordinator once more,
	// and one still open as long again after that is forwarded to the owner (issue #2091; oh-my-opencode re-injects
	// an idle session's prompt a capped number of times, docs/guide/orchestration.md:178).
	CoordinatorQuestionWait = time.Hour
	// MaxQuestionText, MaxAnswerText and MaxOptions bound a question and its
	// answer (inferred; Omnara caps an answer at 50 KB). A question's bounds
	// are declared in nodeproto, which the worker's tools check too (issue
	// #1518).
	MaxQuestionText = nodeproto.MaxQuestionText
	MaxAnswerText   = 4000
	MaxOptions      = nodeproto.MaxOptions
	// MaxMoreQuestions and MaxQuestionHeader bound the decisions a question
	// holds after its first, so 3 in all, and each one's header (issue #1219):
	// Codex's request_user_input asks 1-3 (request_user_input_spec.rs:72) and
	// opencode's header is at most 30 characters (schema/src/question.ts:13).
	MaxMoreQuestions  = nodeproto.MaxMoreQuestions
	MaxQuestionHeader = nodeproto.MaxQuestionHeader
	// MaxFollowUpText bounds a follow-up's note (issue #666; inferred: a
	// review's findings pasted whole run longer than an answer, so it takes
	// the client API's bound of an answer's text, 20,000).
	MaxFollowUpText = 20000
	// EventPageDefault and EventPageMax bound one page of the event log (Omnara).
	EventPageDefault = 100
	EventPageMax     = 500
	// RunPageDefault and RunPageMax bound one page of Runs (Omnara's PageLimit).
	RunPageDefault = 50
	RunPageMax     = 100
	// BotGuaranteeDefault: a Bot's guaranteed share, in unsettled Dispatches
	// across every node, unless the Bot sets its own (issue #731; the Bot's
	// limit, BotDispatchesDefault, until 2026-11-17). The owner's Runs without
	// a Bot are one more group with this guarantee (inferred: no reference has
	// that case). From: Kueue's nominalQuota (clusterqueue_types.go:318-329),
	// YARN's capacity; 4 the owner's, 2026-11-16.
	BotGuaranteeDefault = 4
	// MaxDispatchesLimit bounds a node's optional cap and a Bot's guarantee, as
	// the client API bounds a new node's (api/openapi.yaml, NewNode).
	MaxDispatchesLimit = 64
	// DefaultCPURequestMillis and DefaultMemoryRequest: what a worker asks of a
	// node when its profile asks for nothing, sized for building work: the
	// repository's checks peaked at 2.7 GiB on stc-hy-app, plus a CLI; CPU is
	// elastic, so only the mean is asked (issue #731, measurements of
	// 2026-11-17). From: a Kubernetes container's requests
	// (helper/resource_fit.go:159-178) and a Nomad task's default resources
	// (nomad/structs/structs.go:2388-2394); 1 core and 3 GiB the owner's, 2026-11-17.
	DefaultCPURequestMillis = 1000
	DefaultMemoryRequest    = 3 << 30
	// NodeOfflineAfter: a node not heard from for this long is not connected
	// (Omnara, docs/agents/failure-handling.mdx).
	NodeOfflineAfter = 30 * time.Second
	// ScheduleEvery: the scheduler's pass when nothing wakes it (Orca DEFAULT_POLL_MS).
	ScheduleEvery = 2 * time.Second
	// NodeMemoryFloor: a node whose fresh stats show less memory available
	// than this takes no new Conversation (issue #731). From the kubelet's hard
	// eviction threshold memory.available < 100Mi, which taints the node
	// memory-pressure:NoSchedule (kubelet/eviction/defaults_linux.go:22-27);
	// 1 GiB, room for one worker CLI and its build, the owner's, 2026-11-17.
	NodeMemoryFloor = 1 << 30
	// UnplaceableAfter: a ready Task with no node or account for this long is
	// escalated (inferred).
	UnplaceableAfter = 5 * time.Minute
	// EntryFullWait: how long a ready Task waits for a slot on a chain entry whose accounts are only busy with other
	// workers, each at agyWorkersPerAccount, before it goes down its chain as a rate-limited entry does (issue #2067).
	// From 9router-go's bounded wait for an Antigravity account's slot, antigravityQueueWait = 2 * time.Minute, after
	// which the request fails over to the combo's next model (internal/handlers/chat/antigravity_connlimit.go:31-33).
	EntryFullWait = 2 * time.Minute
	// AccountCoolingAlert: a rate limit this long, with every other account of
	// the runtime also cooling, is escalated (inferred).
	AccountCoolingAlert = time.Hour
)

// backoff is the wait before the n-th retry; r is a random number in [0, 1).
func backoff(n int, r float64) time.Duration {
	d := BackoffBase
	for i := 1; i < n && d < BackoffMax; i++ {
		d *= 2
	}

	d = min(d, BackoffMax)

	return time.Duration(float64(d) * (1 - BackoffJitter + 2*BackoffJitter*r))
}
