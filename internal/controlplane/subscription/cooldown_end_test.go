package subscription_test

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	c.onUsage(func(rw http.ResponseWriter) {
		writeJSON(rw, map[string]any{
			"five_hour": map[string]any{"utilization": fiveHours},
			"seven_day": map[string]any{"utilization": week},
			"cedar_ember": map[string]any{"eligible": true, "next_grant_id": "grant", "grants": []map[string]any{
				{"id": "grant", "resets_left": 2, "usable_now": true},
			}},
		})
	})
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
