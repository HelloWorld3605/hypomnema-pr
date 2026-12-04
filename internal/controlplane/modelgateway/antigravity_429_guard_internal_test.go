package modelgateway

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Scenario (ported from OmniRoute's antigravity429Guard.ts, issue #1841): a body that spent its 429 budget is
// blocked for two minutes, the block doubles on a repeat within the strike window, a hint Google gave is taken
// capped at thirty minutes, and an entry no repeat can escalate is pruned.
func TestARefusedBodyIsBlockedUntilItsNextTry(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	state := &antigravityState{refusals: map[string]antigravityRefusal{}}
	key := antigravity429Fingerprint("antigravity-subscription", "gemini-3.8-flash-high", []byte(`{"model":"flash"}`))

	block, strikes := state.rememberRefusal(key, 0, now)
	assert.Equal(t, 2*time.Minute, block)
	assert.Equal(t, 1, strikes)

	remaining, gotStrikes, blocked := state.blocked(key, now.Add(time.Minute))
	assert.True(t, blocked)
	assert.Equal(t, time.Minute, remaining)
	assert.Equal(t, 1, gotStrikes)

	_, _, blocked = state.blocked(key, now.Add(2*time.Minute))
	assert.False(t, blocked, "the block ended")

	// A repeat within the hour after the block ended escalates it.
	block, strikes = state.rememberRefusal(key, 0, now.Add(3*time.Minute))
	assert.Equal(t, 4*time.Minute, block)
	assert.Equal(t, 2, strikes)

	// The hint Google gave wins, capped at thirty minutes.
	block, _ = state.rememberRefusal(key, 45*time.Minute, now.Add(8*time.Minute))
	assert.Equal(t, 30*time.Minute, block)

	// A key outside the strike window starts again at two minutes.
	block, strikes = state.rememberRefusal(key, 0, now.Add(3*time.Hour))
	assert.Equal(t, 2*time.Minute, block)
	assert.Equal(t, 1, strikes)

	// An entry no repeat can escalate any more is forgotten.
	state.rememberRefusal(key, 0, now.Add(10*time.Hour))
	state.pruneRefusals(now.Add(12 * time.Hour))
	assert.Empty(t, state.refusals)
}

// Scenario: a request tolerates two upstream 429s, the call and one retry.
func TestARequestToleratesTwoUpstream429s(t *testing.T) {
	t.Parallel()

	budget := &antigravity429Spent{max: antigravity429Budget}
	assert.False(t, budget.spend())
	assert.True(t, budget.spend())
}
