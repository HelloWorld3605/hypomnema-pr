package acp

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: the daemon restarts after the session was opened and the turn
// ended without finish. The adopted turn cancels that session on a stop, and
// its outcome is the one the earlier daemon read (issue #403).
func TestAnAdoptedTurnKeepsItsSessionAndOutcome(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{
		rt: rt, session: "ses_fake", done: true, failure: "the turn ended with refusal",
		usage: &nodeproto.Usage{Input: 1200, Output: 300},
	}
	before.text.WriteString("401 Unauthorized")

	after := rt.Adopted(before.State())

	var cancel struct {
		Method string `json:"method"`
		Params struct {
			SessionID string `json:"sessionId"`
		} `json:"params"`
	}
	require.NoError(t, json.Unmarshal(after.Interrupt(), &cancel))
	assert.Equal(t, "session/cancel", cancel.Method)
	assert.Equal(t, "ses_fake", cancel.Params.SessionID)

	assert.Equal(t, before.Result(), after.Result())

	ex := nodeproto.Exit{Kind: "exited"}
	assert.Equal(t, before.Outcome(ex), after.Outcome(ex))
}

// Scenario: the daemon restarts while a native agy worker is still in its handshake. The adopted turn preserves the
// in-flight step and deadline so Poll still ends the stalled startup once the deadline passes (issue #2023, gap 3).
func TestAnAdoptedAgyTurnKeepsItsStartupDeadline(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{
		rt: rt, signsIn: true, startupStep: "session/new", startupBy: time.Now().Add(-time.Second),
	}

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)

	changed, reason := after.Poll(t.Context(), nil, true)
	assert.True(t, changed)
	assert.Contains(t, reason, "timed out")
	assert.Contains(t, reason, "session/new")
	assert.Equal(t, reason, after.Result().Failure)
}

// Scenario: the daemon restarts during a resumed agy turn whose session was poisoned. The adopted turn preserves
// resuming state and notice classification so Outcome still sets ResumeFailed (issue #2023, gap 7).
func TestAnAdoptedResumedAgyTurnKeepsResumeFailedOutcome(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{
		rt: rt, signsIn: true, resume: "s-7", session: "s-7", done: true,
	}
	// The notice arrives as agy sends it, a reply chunk, so the turn classifies it as it would live: the signal is
	// read from the classified notice, never from the joined reply text (issue #2048).
	before.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"agent_message_chunk",`+
		`"content":{"type":"text","text":"Agent connection was lost and could not be re-established: `+
		`Failed to rebuild agent: eof"}}}`))

	after := rt.Adopted(before.State())

	ex := nodeproto.Exit{Kind: "exited"}
	got := after.Outcome(ex)
	assert.Equal(t, "worker_error", got.Class)
	assert.True(t, got.ResumeFailed)
	assert.False(t, got.ContextOverflow)
}

// Scenario (issue #2141): the daemon restarts between the warning sign chunk and the notice body chunk of a split
// agy session-loss notice. The adopted turn preserves the buffered notice line so the completing chunk still sets
// ResumeFailed.
func TestAnAdoptedResumedAgyTurnKeepsSplitNoticeAcrossRestart(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{
		rt: rt, signsIn: true, resume: "s-7", session: "s-7", done: true,
	}
	before.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"agent_message_chunk",`+
		`"content":{"type":"text","text":"⚠ "}}}`))

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)

	after.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"agent_message_chunk",`+
		`"content":{"type":"text","text":"agent executor error: generating and executing: Error 400, `+
		`Message: Corrupted thought signature., Status: INVALID_ARGUMENT"}}}`))

	got := after.Outcome(nodeproto.Exit{Kind: "exited"})
	assert.Equal(t, "worker_error", got.Class, got.Summary)
	assert.True(t, got.ResumeFailed, got.Summary)
	assert.False(t, got.ContextOverflow)
}

func TestAnAdoptedAgyTurnKeepsItsChunkFault(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{
		rt: rt, session: "ses_agy", done: true, signsIn: true,
		fault: &nodeproto.AgyError{
			Kind:    nodeproto.AgyErrQuota,
			Message: "agy quota exhausted: agy: ⚠ Individual quota reached.",
		},
	}
	before.text.WriteString("Running tests.")

	after := rt.Adopted(before.State())

	ex := nodeproto.Exit{Kind: "exited"}
	got := after.Outcome(ex)
	assert.Equal(t, before.Outcome(ex), got)
	assert.Equal(t, "rate_limited", got.Class)
	assert.Equal(t, "usage_limit", got.CoolingCode)
	assert.Contains(t, got.Summary, "Individual quota reached.")
}

// Scenario: the daemon restarts while a native agy worker is waiting on a permission question. The adopted turn
// preserves the pending permission (request id, bridge seq, options and deadline) so Poll still delivers the answer
// or cancels on timeout (issue #2023, gap 8).
func TestAnAdoptedAgyTurnKeepsPendingPermission(t *testing.T) {
	t.Parallel()

	deadline := time.Now().Add(time.Minute).UTC().Truncate(time.Second)
	rt := &ACPRuntime{}
	before := &turn{
		rt: rt, signsIn: true, session: "s-1",
		pendingPermissions: []pendingPermission{{
			ID: json.RawMessage(`77`), Seq: 42, Title: "Run command: git push", Header: "agy permission",
			Options: []pendingPermissionOption{
				{OptionID: "allow", Label: "Allow", Kind: "allow_once"},
				{OptionID: "deny", Label: "Deny", Kind: "reject_once"},
			},
			Deadline: deadline,
		}},
	}

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)
	require.Len(t, after.pendingPermissions, 1)

	got := after.pendingPermissions[0]
	assert.JSONEq(t, "77", string(got.ID))
	assert.Equal(t, 42, got.Seq)
	assert.Equal(t, "Run command: git push", got.Title)
	assert.Equal(t, deadline, got.Deadline.UTC())
	assert.Equal(t, before.pendingPermissions[0].Options, got.Options)
}

// Scenario: the daemon restarts while a native agy worker is waiting on a deferred-status nudge prompt. The adopted
// turn preserves the nudge count and work flag so the in-flight nudge response matches its JSON-RPC request id and
// respects the two-nudge cap (issue #2023, gap 9).
func TestAnAdoptedAgyTurnKeepsDeferredStatusNudgeState(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{rt: rt, signsIn: true, session: "s-1", nudges: 1, turnWorked: true}

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)
	assert.Equal(t, 1, after.nudges)
	assert.True(t, after.turnWorked)
	assert.Equal(t, idNudgeBase, after.activePromptID())
}

// Scenario: the daemon restarts while a native agy worker is waiting on its single-shot NOT_FOUND (code 404)
// auto-continue prompt or after a user interrupt. The adopted turn preserves both fields so the 1-retry cap and
// stop guard hold across restarts.
func TestAnAdoptedAgyTurnKeepsNotFoundContinueState(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{
		rt: rt, signsIn: true, session: "s-1",
		notFoundContinues: 1, interrupted: true, promptID: idNudgeBase,
	}

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)
	assert.Equal(t, 1, after.notFoundContinues)
	assert.True(t, after.interrupted)
	assert.Equal(t, idNudgeBase, after.activePromptID())
}

// Scenario: the daemon restarts while a native agy worker is parked between prompts waiting for a late ask answer.
// The adopted turn preserves its prompt id and idle state so Poll delivers the late answer on the next prompt id
// (issue #2058).
func TestAnAdoptedAgyTurnKeepsLateAskIdleState(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{rt: rt, signsIn: true, session: "s-1", promptID: idNudgeBase, promptIdle: true}

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)
	assert.True(t, after.isPromptIdle())
	assert.Equal(t, idNudgeBase, after.activePromptID())
	assert.Equal(t, idNudgeBase+1, after.nextPromptIDLocked())
}

// Scenario (review round 1 of PR #2077): the parked wait's deadline survives a daemon restart.
func TestAnAdoptedAgyTurnKeepsItsLateAskDeadline(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	by := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	before := &turn{rt: rt, signsIn: true, session: "s-1", promptIdle: true, lateAskBy: by}

	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)
	assert.True(t, after.lateAskBy.Equal(by))
	assert.Equal(t, agyLateAskDeadline, after.lateAskDeadline)
}

// Scenario (issue #2057): a native agy turn tracks active non-daemon execute tool calls across daemon restarts so
// heartbeats keep refreshing control-plane progress while a backgrounded run_command runs, while ignoring pending
// approval calls, daemon commands (IsDaemon: true), non-execute tools, and non-agy turns.
func TestAnAdoptedAgyTurnKeepsBackgroundCommandState(t *testing.T) {
	t.Parallel()

	rt := &ACPRuntime{}
	before := &turn{rt: rt, signsIn: true, session: "s-1"}

	// Pending approval execute call, daemon command, and non-execute tool do not count as active background work.
	before.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c_pend",`+
		`"name":"run_command","kind":"execute","status":"pending","rawInput":{"CommandLine":"rm -rf dist"}}}`))
	before.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c_daemon",`+
		`"name":"run_command","kind":"execute","status":"in_progress","rawInput":{"CommandLine":"npm run dev","IsDaemon":true}}}`))
	before.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c_read",`+
		`"name":"read_file","kind":"read","status":"in_progress"}}`))
	assert.False(t, before.BackgroundWork())

	// Transitioning the pending execute call to in_progress activates background work.
	before.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update",`+
		`"toolCallId":"c_pend","status":"in_progress"}}`))
	assert.True(t, before.BackgroundWork())

	// Daemon restart preserves the active background command.
	after, ok := rt.Adopted(before.State()).(*turn)
	require.True(t, ok)
	assert.True(t, after.BackgroundWork())

	// Completing the execute call clears background work.
	after.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update",`+
		`"toolCallId":"c_pend","status":"completed"}}`))
	assert.False(t, after.BackgroundWork())

	// Non-agy turns never report agy background work.
	other := &turn{rt: rt, signsIn: false, session: "s-2"}
	other.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c_sh",`+
		`"name":"run_command","kind":"execute","status":"in_progress"}}`))
	assert.False(t, other.BackgroundWork())
}
