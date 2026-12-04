package subscription_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// Scenario: a Claude account's week is used up and resets in four days, while
// its five hours have room. The accounts page shows it waiting for the weekly
// reset, in the ordinary cooling display, until that reset passes.
func TestAUsedUpWeekIsShownOnTheAccountUntilItsReset(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(1)
	now := w.clock.Now()
	weekReset := now.Add(4 * 24 * time.Hour)

	w.subs.NoteAnswer("claude", ids[0], claudeWindows(now, 0.2, 2*time.Hour, 1, 4*24*time.Hour))

	resting, err := w.subs.Get(t.Context(), ids[0])
	require.NoError(t, err)
	require.NotNil(t, resting.CoolingUntil)
	assert.Equal(t, weekReset, *resting.CoolingUntil)
	assert.Equal(t, "usage_limit", resting.CoolingCode)
	assert.Contains(t, resting.CoolingReason, "weekly")

	w.clock.advance(4*24*time.Hour + time.Second)

	free, err := w.subs.Get(t.Context(), ids[0])
	require.NoError(t, err)
	assert.Nil(t, free.CoolingUntil, "past the reset the account is shown free")
}

// Scenario: the five hours are used up with two hours left, the week has room.
// The account rests until the five hours start again, not until the week.
func TestAUsedUpFiveHourWindowRestsAClaudeAccountUntilItResets(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(1)
	now := w.clock.Now()

	w.subs.NoteAnswer("claude", ids[0], claudeWindows(now, 1, 2*time.Hour, 0.3, 4*24*time.Hour))

	_, err := w.subs.Token(t.Context(), "claude", "")
	var cooling *subscription.CoolingError
	require.ErrorAs(t, err, &cooling)
	assert.Equal(t, now.Add(2*time.Hour), cooling.Until)

	w.clock.advance(2*time.Hour + time.Second)
	assert.Equal(t, ids[0], w.account(""))
}

// Scenario: a window at 100 % that names no reset, and one whose reset has
// passed, block nothing: only a used-up window with a reset still ahead does.
func TestAUsedUpWindowWithoutAResetBlocksNothing(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(1)
	now := w.clock.Now()

	h := http.Header{}
	h.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "1")

	w.subs.NoteAnswer("claude", ids[0], h)
	assert.Equal(t, ids[0], w.account(""), "a window with no reset is not exhausted")

	past := http.Header{}
	past.Set("Anthropic-Ratelimit-Unified-7d-Utilization", "1")
	past.Set("Anthropic-Ratelimit-Unified-7d-Reset", strconv.FormatInt(now.Add(-time.Minute).Unix(), 10))

	w.clock.advance(time.Minute)
	w.subs.NoteAnswer("claude", ids[0], past)
	assert.Equal(t, ids[0], w.account(""), "a reset that has passed is not exhausted")
}

// Scenario: a Codex account's weekly window is used up and resets in nineteen
// days. It rests until then and not the two hours other named waits are held
// to, and serves again after the reset.
func TestAUsedUpWeekRestsACodexAccountUntilItResets(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	a := w.login()
	now := w.clock.Now()
	reset := now.Add(19 * 24 * time.Hour)

	h := http.Header{}
	h.Set("X-Codex-Primary-Used-Percent", "42")
	h.Set("X-Codex-Primary-Window-Minutes", "300")
	h.Set("X-Codex-Primary-Reset-At", strconv.FormatInt(now.Add(2*time.Hour).Unix(), 10))
	h.Set("X-Codex-Secondary-Used-Percent", "100")
	h.Set("X-Codex-Secondary-Window-Minutes", "10080")
	h.Set("X-Codex-Secondary-Reset-At", strconv.FormatInt(reset.Unix(), 10))
	w.subs.NoteAnswer("codex", a.ID, h)

	_, err := w.subs.Token(t.Context(), "codex", "")
	var cooling *subscription.CoolingError
	require.ErrorAs(t, err, &cooling)
	assert.Equal(t, reset, cooling.Until)

	resting, err := w.subs.Get(t.Context(), a.ID)
	require.NoError(t, err)
	require.NotNil(t, resting.CoolingUntil)
	assert.Equal(t, reset, *resting.CoolingUntil)
	assert.Equal(t, "usage_limit", resting.CoolingCode)
	assert.Contains(t, resting.CoolingReason, "weekly")

	w.clock.advance(19*24*time.Hour + time.Second)

	token, err := w.subs.Token(t.Context(), "codex", "")
	require.NoError(t, err)
	assert.Equal(t, a.ID, token.AccountID)
}
