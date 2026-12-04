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
	before.text.WriteString("Agent connection was lost and could not be re-established: Failed to rebuild agent: eof")

	after := rt.Adopted(before.State())

	ex := nodeproto.Exit{Kind: "exited"}
	got := after.Outcome(ex)
	assert.Equal(t, "worker_error", got.Class)
	assert.True(t, got.ResumeFailed)
	assert.False(t, got.ContextOverflow)
}
