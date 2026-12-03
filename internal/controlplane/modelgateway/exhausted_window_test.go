package modelgateway_test

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claudeUsedUp is Anthropic's refusal of a request that would go past a window.
const claudeUsedUp = `{"error":{"type":"rate_limit_error",` +
	`"message":"This request would exceed your account's rate limit"}}`

// Scenario: Anthropic answers a weekly usage refusal (issue #1826). The
// refusal names the week's own reset four days out and the sooner five-hour
// reset; the account rests until the weekly reset, not the two-hour cap and
// not the five hours.
func TestAUsedUpClaudeWeekRestsUntilItsReset(t *testing.T) {
	t.Parallel()

	now := time.Now()
	fiveReset := now.Add(time.Hour).Truncate(time.Second)
	weekReset := now.Add(4 * 24 * time.Hour).Truncate(time.Second)

	backend, _ := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Anthropic-Ratelimit-Unified-Status", "rejected")
		w.Header().Set("Anthropic-Ratelimit-Unified-Reset", strconv.FormatInt(fiveReset.Unix(), 10))
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "1")
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Reset", strconv.FormatInt(fiveReset.Unix(), 10))
		w.Header().Set("Anthropic-Ratelimit-Unified-7d-Utilization", "1")
		w.Header().Set("Anthropic-Ratelimit-Unified-7d-Reset", strconv.FormatInt(weekReset.Unix(), 10))
		plain(http.StatusTooManyRequests, claudeUsedUp)(w, r)
	})
	subs := &accounts{}
	g := newClaudeGateway(t, backend, subs)

	status, headers, body := g.call(t, g.key, askClaude+`}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.NotEmpty(t, headers.Get("Retry-After"))
	assert.WithinDuration(t, weekReset, subs.cooledUntil(), 2*time.Second,
		"the week's reset is kept exactly, past the two hours other named waits are held to")
	assert.Equal(t, "usage_limit", string(subs.lastCode()))
}

// Scenario: a short throttle keeps its own Retry-After, while a long one is
// held to the two hours that other named waits, not a used-up window, are
// held to (issue #1826).
func TestAThrottleKeepsTheTwoHourCap(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		wait time.Duration
		want time.Duration
	}{
		{"short Retry-After", 30 * time.Second, 30 * time.Second},
		{"long Retry-After", 3 * time.Hour, 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend, _ := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", strconv.Itoa(int(tc.wait.Seconds())))
				plain(http.StatusTooManyRequests, `{"error":{"type":"rate_limit_error","message":"rate limit"}}`)(w, r)
			})
			subs := &accounts{}
			g := newClaudeGateway(t, backend, subs)

			status, _, body := g.call(t, g.key, askClaude+`}`)
			require.Equal(t, http.StatusTooManyRequests, status, body)
			assert.WithinDuration(t, time.Now().Add(tc.want), subs.cooledUntil(), 3*time.Second)
			assert.Equal(t, "rate_limit", string(subs.lastCode()))
		})
	}
}

// Scenario: a used-up Claude window names no reset. The gateway asks for the
// account's limits once, throttled, and rests it for the usage wait until the
// reading says otherwise (issue #1826).
func TestAUsedUpClaudeWindowWithNoResetAsksForItsLimits(t *testing.T) {
	t.Parallel()

	backend, _ := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Anthropic-Ratelimit-Unified-Status", "rejected")
		plain(http.StatusTooManyRequests, claudeUsedUp)(w, r)
	})
	subs := &limitReadingAccounts{accounts: &accounts{}}
	g := newClaudeGateway(t, backend, subs)

	status, _, body := g.call(t, g.key, askClaude+`}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, []string{"acc_1"}, subs.asked())
	assert.WithinDuration(t, time.Now().Add(time.Hour), subs.cooledUntil(), 3*time.Second)
	assert.Equal(t, "usage_limit", string(subs.lastCode()))
}

// Scenario: Codex answers a weekly usage refusal with the week's own reset in
// nineteen days. The account rests until then, not the two hours the generic
// cap would take (issue #1826).
func TestAUsedUpCodexWeekRestsUntilItsReset(t *testing.T) {
	t.Parallel()

	reset := time.Now().Add(19 * 24 * time.Hour).Truncate(time.Second)
	backend, got := codexBackend(t, plain(http.StatusTooManyRequests, fmt.Sprintf(
		`{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_at":%d}}`,
		reset.Unix())))
	subs := &accounts{}
	g := newCodexGateway(t, backend, subs)

	status, headers, body := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.NotEmpty(t, headers.Get("Retry-After"))
	assert.Equal(t, reset, subs.cooledUntil())
	assert.Equal(t, "usage_limit", string(subs.lastCode()))

	status, _, body = g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, 1, got.calls(), "a resting account is not sent to the backend")
}

// Scenario: a Codex usage refusal carries no reset. The gateway reads the
// account's limits once, throttled, and rests it for the usage wait until the
// reading says otherwise (issue #1826).
func TestAUsedUpCodexWindowWithNoResetAsksForItsLimits(t *testing.T) {
	t.Parallel()

	backend, _ := codexBackend(t, plain(http.StatusTooManyRequests,
		`{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached"}}`))
	subs := &limitReadingAccounts{accounts: &accounts{}}
	g := newCodexGateway(t, backend, subs)

	status, _, body := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, []string{"acc_1"}, subs.asked())
	assert.WithinDuration(t, time.Now().Add(time.Hour), subs.cooledUntil(), 3*time.Second)
	assert.Equal(t, "usage_limit", string(subs.lastCode()))
}

// limitReadingAccounts is a subscriptions set whose live limits read a test can
// see (issue #1826).
type limitReadingAccounts struct {
	*accounts

	mu   sync.Mutex
	asks []string
}

func (a *limitReadingAccounts) RefreshLimits(_ context.Context, id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.asks = append(a.asks, id)

	return nil
}

func (a *limitReadingAccounts) asked() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]string(nil), a.asks...)
}
