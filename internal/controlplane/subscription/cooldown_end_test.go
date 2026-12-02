package subscription_test

import (
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// usedUpClaude is a Claude account that rests on its used-up 5 hours, with a reset to use, whose usage call
// answers what usage holds.
type usedUpClaude struct {
	w     *claudeWorld
	id    string
	until time.Time

	mu    sync.Mutex
	usage func(rw http.ResponseWriter)
	reset func()
}

func newUsedUpClaude(t *testing.T) *usedUpClaude {
	t.Helper()

	w := newClaudeWorld(t)
	a, err := w.login()
	require.NoError(t, err)

	c := &usedUpClaude{w: w, id: a.ID, until: t0.Add(3 * time.Hour)}
	c.answer(100, 40)

	w.oauth.answerUsage(func(rw http.ResponseWriter, _ *http.Request) {
		c.mu.Lock()
		usage := c.usage
		c.mu.Unlock()

		usage(rw)
	})
	w.oauth.answerReset(func(rw http.ResponseWriter, _ *http.Request) {
		c.mu.Lock()
		reset := c.reset
		c.mu.Unlock()

		if reset != nil {
			reset()
		}

		writeJSON(rw, map[string]string{"result": "reset"})
	})

	require.NoError(t, w.orch.CoolAccount(t.Context(), "claude", a.ID, c.until, "usage_limit", "used up"))

	return c
}

// answer makes the usage call say the 5 hours and the week are used this much.
func (c *usedUpClaude) answer(fiveHours, week float64) {
	c.onUsage(func(rw http.ResponseWriter) { writeJSON(rw, usage(fiveHours, week)) })
}

// usage is Claude's usage answer with the 5 hours and the week used this much, and a reset to use.
func usage(fiveHours, week float64) map[string]any {
	return map[string]any{
		"five_hour": map[string]any{"utilization": fiveHours},
		"seven_day": map[string]any{"utilization": week},
		"cedar_ember": map[string]any{"eligible": true, "next_grant_id": "grant", "grants": []map[string]any{
			{"id": "grant", "resets_left": 2, "usable_now": true},
		}},
	}
}

func (c *usedUpClaude) onUsage(f func(rw http.ResponseWriter)) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.usage = f
}

// afterReset runs f when the vendor takes the reset.
func (c *usedUpClaude) afterReset(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.reset = f
}

// resting says whether the account is out of use, and until when.
func (c *usedUpClaude) resting(t *testing.T) (bool, time.Time) {
	t.Helper()

	a, err := c.w.subs.Get(t.Context(), c.id)
	require.NoError(t, err)

	if a.CoolingUntil == nil {
		return false, time.Time{}
	}

	return true, *a.CoolingUntil
}

// Scenario: the owner uses a limit reset of a Claude account that rests on its used-up 5 hours (issue #1438). The
// vendor takes it, and the limits read again show every window with quota left: the account is in use again at once,
// not at the time its cooldown named.
func TestAResetTheVendorTookPutsTheAccountBackInUse(t *testing.T) {
	c := newUsedUpClaude(t)
	c.afterReset(func() { c.answer(0, 40) })

	after, err := c.w.subs.UseReset(t.Context(), c.id, "req-1", "")
	require.NoError(t, err)
	require.NotEmpty(t, after.Windows)

	resting, until := c.resting(t)
	assert.False(t, resting, "the account rests until %s after a reset that started its limits again", until)
}

// Scenario: after a reset the vendor took, the account stays out of use unless the reading after it is evidence that
// its quota is back (issue #1438, step 1): a reading that fails, that the vendor refuses for a while, that has no
// windows or that still has a window used up ends nothing.
func TestAResetWithoutEvidenceLeavesTheAccountResting(t *testing.T) {
	for name, after := range map[string]func(rw http.ResponseWriter){
		"failed":       func(rw http.ResponseWriter) { rw.WriteHeader(http.StatusInternalServerError) },
		"resting":      func(rw http.ResponseWriter) { rw.WriteHeader(http.StatusTooManyRequests) },
		"no windows":   func(rw http.ResponseWriter) { writeJSON(rw, map[string]any{}) },
		"week used up": func(rw http.ResponseWriter) { writeJSON(rw, usage(0, 100)) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newUsedUpClaude(t)
			c.afterReset(func() { c.onUsage(after) })

			_, err := c.w.subs.UseReset(t.Context(), c.id, "req-1", "")
			require.NoError(t, err, "the reset itself was used")

			resting, until := c.resting(t)
			assert.True(t, resting)
			assert.Equal(t, c.until, until)
		})
	}
}

// Scenario: only a usage limit's cooldown ends after a reset; one for any other reason stays.
func TestAResetEndsOnlyAUsageLimit(t *testing.T) {
	for _, code := range []string{"rate_limit", "billing", "auth", "overloaded", "unknown"} {
		t.Run(code, func(t *testing.T) {
			c := newUsedUpClaude(t)
			require.NoError(t, c.w.orch.CoolAccount(t.Context(), "claude", c.id, c.until, code, "words"))
			c.afterReset(func() { c.answer(0, 40) })

			_, err := c.w.subs.UseReset(t.Context(), c.id, "req-1", "")
			require.NoError(t, err)

			resting, _ := c.resting(t)
			assert.True(t, resting)
		})
	}
}

// Scenario: a 429 comes while the reset is being used (issue #1438, step 3). It writes the same until, code and
// reason as the cooldown before the reset, and is still a newer limit: the account stays out of use.
func TestALimitMetDuringTheResetStays(t *testing.T) {
	c := newUsedUpClaude(t)
	c.afterReset(func() {
		c.answer(0, 40)
		assert.NoError(t, c.w.orch.CoolAccount(t.Context(), "claude", c.id, c.until, "usage_limit", "used up"))
	})

	_, err := c.w.subs.UseReset(t.Context(), c.id, "req-1", "")
	require.NoError(t, err)

	resting, until := c.resting(t)
	assert.True(t, resting)
	assert.Equal(t, c.until, until)
}

// Scenario: the account's quota came back at the vendor, with a reset used on its site (issue #1438, step 2). The
// owner puts it back in use: its limits are read again first, and no reset is used.
func TestTheOwnerPutsAnAccountWhoseQuotaCameBackInUse(t *testing.T) {
	c := newUsedUpClaude(t)
	c.afterReset(func() { t.Error("no reset is used") })

	_, err := c.w.subs.Limits(t.Context(), c.id, true)
	require.NoError(t, err)

	_, err = c.w.subs.EndUsageLimit(t.Context(), c.id)
	require.ErrorIs(t, err, subscription.ErrQuotaNotBack, "the 5 hours are still used up")
	require.ErrorContains(t, err, "5 hours")

	c.answer(0, 40)

	_, err = c.w.subs.Limits(t.Context(), c.id, true)
	require.NoError(t, err)

	resting, _ := c.resting(t)
	require.True(t, resting, "an ordinary reading ends no cooldown")

	a, err := c.w.subs.EndUsageLimit(t.Context(), c.id)
	require.NoError(t, err)
	assert.Nil(t, a.CoolingUntil)

	_, err = c.w.subs.EndUsageLimit(t.Context(), c.id)
	require.ErrorIs(t, err, subscription.ErrNotResting)
}

// Scenario: the owner's action ends nothing without a reading made now that shows the quota back, nor a cooldown for
// another reason, nor one a 429 wrote during its reading (issue #1438, steps 2 and 3).
func TestTheOwnersActionNeedsAFreshReadingAndTheSameCooldown(t *testing.T) {
	t.Run("an earlier reading", func(t *testing.T) {
		c := newUsedUpClaude(t)
		c.answer(0, 40)
		_, err := c.w.subs.Limits(t.Context(), c.id, true)
		require.NoError(t, err)
		c.onUsage(func(rw http.ResponseWriter) { rw.WriteHeader(http.StatusInternalServerError) })

		_, err = c.w.subs.EndUsageLimit(t.Context(), c.id)
		require.ErrorIs(t, err, subscription.ErrQuotaNotBack)

		resting, _ := c.resting(t)
		assert.True(t, resting)
	})

	t.Run("another code", func(t *testing.T) {
		c := newUsedUpClaude(t)
		c.answer(0, 40)
		require.NoError(t, c.w.orch.CoolAccount(t.Context(), "claude", c.id, c.until, "auth", "refused"))

		_, err := c.w.subs.EndUsageLimit(t.Context(), c.id)
		require.ErrorIs(t, err, subscription.ErrNotResting)
	})

	t.Run("a limit met during the reading", func(t *testing.T) {
		c := newUsedUpClaude(t)
		c.onUsage(func(rw http.ResponseWriter) {
			if err := c.w.orch.CoolAccount(t.Context(), "claude", c.id, c.until, "usage_limit", "used up"); err != nil {
				t.Error(err)
			}
			writeJSON(rw, usage(0, 40))
		})

		_, err := c.w.subs.EndUsageLimit(t.Context(), c.id)
		require.ErrorIs(t, err, orchestration.ErrCooldownChanged)

		resting, until := c.resting(t)
		assert.True(t, resting)
		assert.Equal(t, c.until, until)
	})

	t.Run("a vendor that does not say its limits", func(t *testing.T) {
		// Every vendor the control plane runs reads its limits since OpenCode Zen went (issue #1707): a control plane
		// given no vendor for an account's runtime stands in for one that does not.
		w := newGoWorld(t)
		a := w.addKey("go", "sk-go-1")
		subs := subscription.New(w.orch, w.vault, w.clock, slog.New(slog.DiscardHandler))

		_, err := subs.EndUsageLimit(t.Context(), a.ID)
		require.ErrorIs(t, err, subscription.ErrNoLimits)
	})
}
