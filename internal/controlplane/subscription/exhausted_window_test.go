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

// Scenario (issue #1835): a live Limits call that started before a header was
// noted, but whose vendor response arrived after the header, must outrank the
// older header. Conversely, a header noted after the vendor answered must win.
func TestOverlappingLimitsAnswerRanksByObservationTime(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(1)
	id := ids[0]

	inFlight := make(chan struct{})
	release := make(chan struct{})
	w.oauth.answerUsage(func(rw http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
		_, _ = rw.Write([]byte(`{"five_hour":{"utilization":10},"seven_day":{"utilization":10}}`))
	})

	type res struct {
		limits subscription.Limits
		err    error
	}
	done := make(chan res, 1)
	go func() {
		l, err := w.subs.Limits(t.Context(), id, true)
		done <- res{l, err}
	}()

	<-inFlight
	w.clock.advance(time.Second)
	headerAt := w.clock.Now()
	w.subs.NoteAnswer("claude", id, claudeWindows(headerAt, 0.2, 2*time.Hour, 1, 4*24*time.Hour))

	w.clock.advance(time.Second)
	answerAt := w.clock.Now()
	close(release)

	got := <-done
	require.NoError(t, got.err)
	assert.Equal(t, answerAt, got.limits.ReadAt, "ReadAt must record when the vendor answered")
	assert.Equal(t, id, w.account(""), "the newer Limits answer must outrank the older exhausted header")

	// Now a newer header arrives after Limits answered: it must block the account.
	w.clock.advance(time.Second)
	newerHeaderAt := w.clock.Now()
	w.subs.NoteAnswer("claude", id, claudeWindows(newerHeaderAt, 0.2, 2*time.Hour, 1, 4*24*time.Hour))

	_, err := w.subs.Token(t.Context(), "claude", "")
	var cooling *subscription.CoolingError
	require.ErrorAs(t, err, &cooling)
	assert.Equal(t, newerHeaderAt.Add(4*24*time.Hour), cooling.Until)
}

// Scenario (issue #1835): when a resetless refusal sets a 1-hour usage_limit
// fallback cooldown and RefreshLimits learns an earlier exact window reset
// (e.g. 10 minutes), the stored usage_limit cooldown is shortened to that exact
// reset so the account does not cool for 50 minutes past reset. Non-usage
// cooldowns (such as auth or rate_limit) stay untouched.
func TestRefreshLimitsReplacesUsageFallbackCooldownWithExactReset(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(2)
	usageID, authID := ids[0], ids[1]
	now := w.clock.Now()
	exactReset := now.Add(10 * time.Minute).Truncate(time.Second)

	w.oauth.answerUsage(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`{"five_hour":{"utilization":100,"resets_at":"` +
			exactReset.UTC().Format(time.RFC3339) + `"},"seven_day":{"utilization":20}}`))
	})

	require.NoError(t, w.orch.CoolAccount(t.Context(), "claude", usageID, now.Add(time.Hour),
		"usage_limit", "rate limit exceeded"))
	require.NoError(t, w.orch.CoolAccount(t.Context(), "claude", authID, now.Add(time.Hour),
		"auth", "token refused"))

	require.NoError(t, w.subs.RefreshLimits(t.Context(), usageID))
	require.NoError(t, w.subs.RefreshLimits(t.Context(), authID))

	cd, ok, err := w.orch.AccountCooldown(t.Context(), "claude", usageID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, exactReset, cd.Until, "usage_limit fallback must be shortened to the exact window reset")
	assert.Contains(t, cd.Reason, "5-hour")

	authCD, ok, err := w.orch.AccountCooldown(t.Context(), "claude", authID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(time.Hour), authCD.Until, "auth cooldown must not be shortened by RefreshLimits")
	assert.Equal(t, "auth", authCD.Code)

	w.clock.advance(11 * time.Minute)
	assert.Equal(t, usageID, w.account(""), "after the exact reset passes, the account serves again")
}

// Scenario (issue #1835): when the stored usage_limit cooldown already ends at
// the exact weekly reset, the Models card displays the weekly window reason
// rather than a generic refusal message.
func TestModelsCardShowsWeeklyReasonWhenStoredCooldownMatchesReset(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	ids := w.loginN(1)
	now := w.clock.Now()
	weekReset := now.Add(4 * 24 * time.Hour).Truncate(time.Second)

	require.NoError(t, w.orch.CoolAccount(t.Context(), "claude", ids[0], weekReset,
		"usage_limit", "This request would exceed your account's rate limit"))
	w.subs.NoteAnswer("claude", ids[0], claudeWindows(now, 0.2, 2*time.Hour, 1, weekReset.Sub(now)))

	got, err := w.subs.Get(t.Context(), ids[0])
	require.NoError(t, err)
	require.NotNil(t, got.CoolingUntil)
	assert.Equal(t, weekReset, *got.CoolingUntil)
	assert.Equal(t, "usage_limit", got.CoolingCode)
	assert.Equal(t, "The weekly usage window is used up.", got.CoolingReason)
}
