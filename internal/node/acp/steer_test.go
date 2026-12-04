package acp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestACPSteerRefusesWhenUnsupportedOrInactive(t *testing.T) {
	t.Parallel()

	tr := &turn{session: "s1", steeringSupported: false}
	ok, reason := tr.Steer(t.Context(), nil, nodeproto.SteerMessage{ID: "msg_1", Body: "hi"})
	assert.False(t, ok)
	assert.Contains(t, reason, "_session/steering")

	trDone := &turn{session: "s1", steeringSupported: true, done: true}
	ok, reason = trDone.Steer(t.Context(), nil, nodeproto.SteerMessage{ID: "msg_2", Body: "hi"})
	assert.False(t, ok)
	assert.Contains(t, reason, "not active")
}

func TestACPSteerAnsweredParsesInjectedAndPromptRequired(t *testing.T) {
	t.Parallel()

	tr := &turn{steerWaiters: map[int]chan steerReply{}}

	ch1 := make(chan steerReply, 1)
	tr.steerWaiters[1000] = ch1
	tr.steerAnswered(1000, message{Result: json.RawMessage(`{"outcome":"injected"}`)})
	rep1 := <-ch1
	assert.True(t, rep1.ok)

	ch2 := make(chan steerReply, 1)
	tr.steerWaiters[1001] = ch2
	tr.steerAnswered(1001, message{Result: json.RawMessage(`{"outcome":"promptRequired","reason":"noRunningTurn"}`)})
	rep2 := <-ch2
	assert.False(t, rep2.ok)
	assert.Equal(t, "noRunningTurn", rep2.reason)

	// Pending steer waiters are unblocked immediately when the turn ends.
	ch3 := make(chan steerReply, 1)
	tr.mu.Lock()
	tr.steerWaiters[1002] = ch3
	tr.failSteerWaitersLocked("acp turn ended")
	tr.mu.Unlock()
	rep3 := <-ch3
	assert.False(t, rep3.ok)
	assert.Equal(t, "acp turn ended", rep3.reason)

	// State persistence preserves steeringSupported across daemon adoption.
	tr.steeringSupported = true
	rt := &ACPRuntime{}
	adopted, ok := rt.Adopted(tr.State()).(*turn)
	require.True(t, ok)
	require.True(t, adopted.steeringSupported)
}
