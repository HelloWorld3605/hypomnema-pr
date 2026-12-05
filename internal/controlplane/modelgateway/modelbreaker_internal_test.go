package modelgateway

import (
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeBreakerClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeBreakerClock() *fakeBreakerClock {
	return &fakeBreakerClock{now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
}

func (c *fakeBreakerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeBreakerClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func TestModelBreakerStateTransitionsAndBackoff(t *testing.T) {
	t.Parallel()

	clk := newFakeBreakerClock()
	reg := newModelBreakers(clk.Now, modelBreakerOptions{
		failureThreshold: 3,
		cooldownBase:     30 * time.Second,
		cooldownMax:      2 * time.Minute,
	})

	// Healthy target takes the zero-allocation fast path.
	probe, retryAfter, ok := reg.allow("p1", "m1")
	require.True(t, ok)
	assert.False(t, probe)
	assert.Zero(t, retryAfter)

	// Failures below threshold keep breaker closed.
	reg.recordFailure("p1", "m1")
	reg.recordFailure("p1", "m1")
	b := reg.lookup("p1", "m1")
	require.NotNil(t, b)
	assert.Equal(t, breakerClosed, b.currentState())
	_, _, ok = reg.allow("p1", "m1")
	require.True(t, ok)

	// Reaching threshold opens breaker for base cooldown (30s).
	reg.recordFailure("p1", "m1")
	assert.Equal(t, breakerOpen, b.currentState())

	// Case-insensitive lookup hits the same breaker.
	probe, retryAfter, ok = reg.allow("P1", "M1")
	assert.False(t, ok)
	assert.False(t, probe)
	assert.Equal(t, 30*time.Second, retryAfter)

	// Sibling model on the same provider stays unaffected.
	_, _, siblingOK := reg.allow("p1", "m2")
	assert.True(t, siblingOK)

	// One second before cooldown elapses: still open.
	clk.Advance(29 * time.Second)
	_, retryAfter, ok = reg.allow("p1", "m1")
	assert.False(t, ok)
	assert.Equal(t, time.Second, retryAfter)

	// At cooldown end: transitions to half-open and admits exactly one probe.
	clk.Advance(time.Second)
	probe, retryAfter, ok = reg.allow("p1", "m1")
	require.True(t, ok)
	assert.True(t, probe)
	assert.Zero(t, retryAfter)
	assert.Equal(t, breakerHalfOpen, b.currentState())

	// Concurrent request while probe is in flight is fast-skipped.
	probe2, retryAfter2, ok2 := reg.allow("p1", "m1")
	assert.False(t, ok2)
	assert.False(t, probe2)
	assert.Positive(t, retryAfter2)

	// Probe failure re-opens with doubled cooldown (60s).
	reg.recordFailure("p1", "m1")
	assert.Equal(t, breakerOpen, b.currentState())
	_, retryAfter, ok = reg.allow("p1", "m1")
	assert.False(t, ok)
	assert.Equal(t, 60*time.Second, retryAfter)

	// Next failed probe doubles to 120s (cap), and a further failed probe stays capped at 120s.
	clk.Advance(60 * time.Second)
	probe, _, ok = reg.allow("p1", "m1")
	require.True(t, ok)
	require.True(t, probe)
	reg.recordFailure("p1", "m1")
	_, retryAfter, ok = reg.allow("p1", "m1")
	assert.False(t, ok)
	assert.Equal(t, 2*time.Minute, retryAfter)

	clk.Advance(2 * time.Minute)
	probe, _, ok = reg.allow("p1", "m1")
	require.True(t, ok)
	require.True(t, probe)
	reg.recordFailure("p1", "m1")
	_, retryAfter, ok = reg.allow("p1", "m1")
	assert.False(t, ok)
	assert.Equal(t, 2*time.Minute, retryAfter, "backoff must remain capped at cooldownMax")

	// Probe success closes breaker and resets escalation back to base cooldown.
	clk.Advance(2 * time.Minute)
	probe, _, ok = reg.allow("p1", "m1")
	require.True(t, ok)
	require.True(t, probe)
	reg.recordSuccess("p1", "m1")
	assert.Equal(t, breakerClosed, b.currentState())

	for range 3 {
		reg.recordFailure("p1", "m1")
	}
	_, retryAfter, ok = reg.allow("p1", "m1")
	assert.False(t, ok)
	assert.Equal(t, 30*time.Second, retryAfter, "after recovery, next trip starts at cooldownBase")
}

func TestModelBreakerReleaseProbeAndStalledProbeGuard(t *testing.T) {
	t.Parallel()

	clk := newFakeBreakerClock()
	reg := newModelBreakers(clk.Now, modelBreakerOptions{
		failureThreshold: 1,
		cooldownBase:     30 * time.Second,
		cooldownMax:      2 * time.Minute,
	})

	reg.recordFailure("p1", "m1")
	clk.Advance(30 * time.Second)

	// Probe admitted, then released (e.g. caller canceled): next caller may probe immediately.
	probe, _, ok := reg.allow("p1", "m1")
	require.True(t, ok)
	require.True(t, probe)
	reg.releaseProbe("p1", "m1")

	probe, _, ok = reg.allow("p1", "m1")
	require.True(t, ok)
	require.True(t, probe)

	// If this probe stalls past the probe window without reporting back, allow() re-opens with backoff.
	clk.Advance(30 * time.Second)
	probe, retryAfter, ok := reg.allow("p1", "m1")
	assert.False(t, ok)
	assert.False(t, probe)
	assert.Equal(t, 60*time.Second, retryAfter)
	assert.Equal(t, breakerOpen, reg.lookup("p1", "m1").currentState())
}

func TestModelBreakerFailureClassification(t *testing.T) {
	t.Parallel()

	assert.True(t, isBreakerFailureResponse(http.StatusServiceUnavailable, CoolingOverloaded))
	assert.True(t, isBreakerFailureResponse(http.StatusBadGateway, CoolingOverloaded))
	assert.True(t, isBreakerFailureResponse(http.StatusGatewayTimeout, CoolingOverloaded))
	assert.True(t, isBreakerFailureResponse(http.StatusInternalServerError, CoolingOverloaded))
	assert.True(t, isBreakerFailureResponse(statusOverloaded, CoolingOverloaded))
	assert.True(t, isBreakerFailureResponse(http.StatusRequestTimeout, CoolingUnknown))

	// Never trip on 4xx caller errors, content policy refusals, or per-account auth/billing/quota/rate-limit.
	assert.False(t, isBreakerFailureResponse(http.StatusBadRequest, CoolingUnknown))
	assert.False(t, isBreakerFailureResponse(http.StatusNotFound, CoolingUnknown))
	assert.False(t, isBreakerFailureResponse(http.StatusUnprocessableEntity, CoolingUnknown))
	assert.False(t, isBreakerFailureResponse(http.StatusServiceUnavailable, CoolingUnknown))
	assert.False(t, isBreakerFailureResponse(http.StatusUnauthorized, CoolingAuth))
	assert.False(t, isBreakerFailureResponse(http.StatusPaymentRequired, CoolingBilling))
	assert.False(t, isBreakerFailureResponse(http.StatusForbidden, CoolingAuth))
	assert.False(t, isBreakerFailureResponse(http.StatusTooManyRequests, CoolingRateLimit))
	assert.False(t, isBreakerFailureResponse(http.StatusTooManyRequests, CoolingUsageLimit))

	// Error classification: transport errors and live all-accounts overload trip; pre-existing cools and others do not.
	assert.True(t, isBreakerFailureError(&chatTransportError{error: errors.New("eof"), reason: "connection closed"}))
	assert.True(t, isBreakerFailureError(&CoolingError{Code: CoolingOverloaded, liveOverload: true}))
	assert.False(t, isBreakerFailureError(&CoolingError{Code: CoolingOverloaded, liveOverload: false}))
	assert.False(t, isBreakerFailureError(&CoolingError{Code: CoolingRateLimit, liveOverload: false}))
	assert.False(t, isBreakerFailureError(ErrNoAccount))
	assert.False(t, isBreakerFailureError(ErrModelNotServed))
}

func TestModelBreakerRegistryEviction(t *testing.T) {
	t.Parallel()

	clk := newFakeBreakerClock()
	reg := newModelBreakers(clk.Now, modelBreakerOptions{failureThreshold: 5})

	// Idle closed entry is evicted after modelBreakerIdleTTL.
	reg.recordFailure("p1", "idle-model")
	clk.Advance(modelBreakerIdleTTL + time.Minute)
	reg.recordFailure("p1", "fresh-model")

	assert.Nil(t, reg.lookup("p1", "idle-model"), "idle closed entry should be evicted")
	assert.NotNil(t, reg.lookup("p1", "fresh-model"), "recently failing entry should remain")

	// Hard cap bounds registry size at maxModelBreakerEntries.
	for i := range maxModelBreakerEntries + 10 {
		clk.Advance(time.Millisecond)
		reg.recordFailure("flood", "m-"+strconv.Itoa(i))
	}
	reg.mu.Lock()
	size := len(reg.entries)
	reg.mu.Unlock()
	assert.LessOrEqual(t, size, maxModelBreakerEntries)
	assert.Nil(t, reg.lookup("flood", "m-0"), "oldest entry should be evicted first")
	assert.NotNil(t, reg.lookup("flood", "m-"+strconv.Itoa(maxModelBreakerEntries+9)), "newest entry should survive")
}

func TestModelBreakerNilRegistryIsSafe(t *testing.T) {
	t.Parallel()

	var reg *modelBreakers
	probe, retryAfter, ok := reg.allow("p1", "m1")
	assert.True(t, ok)
	assert.False(t, probe)
	assert.Zero(t, retryAfter)
	reg.recordFailure("p1", "m1")
	reg.recordSuccess("p1", "m1")
	reg.releaseProbe("p1", "m1")
}

func TestModelBreakerCircuitOpenTakesPrecedenceOverNotServed(t *testing.T) {
	t.Parallel()

	var cooling modelCooling
	cooling.addCircuitOpen(25 * time.Second)
	cooling.add(ErrModelNotServed)

	s := &Server{}
	record := Usage{Model: "gpt"}
	resp := s.coolingResponse(t.Context(), "/v1/chat/completions", cooling, &record, 0)
	require.NotNil(t, resp)
	defer func() { _ = resp.Body.Close() }()

	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, "25", resp.Header.Get("Retry-After"))
	assert.Equal(t, http.StatusServiceUnavailable, record.Status)
}

func TestModelBreakerListAndReset(t *testing.T) {
	t.Parallel()

	clk := newFakeBreakerClock()
	srv := &Server{
		modelBreakers: newModelBreakers(clk.Now, modelBreakerOptions{
			failureThreshold: 2,
			cooldownBase:     30 * time.Second,
			cooldownMax:      2 * time.Minute,
		}),
	}

	// Empty initially and nil-safe.
	assert.Empty(t, srv.ListModelBreakers())
	var nilSrv *Server
	assert.Empty(t, nilSrv.ListModelBreakers())
	assert.False(t, nilSrv.ResetModelBreaker("p1", "m1"))
	assert.Zero(t, nilSrv.ResetAllModelBreakers())

	// One failure below threshold stays closed and is not listed.
	srv.modelBreakers.recordFailureWithReason("openrouter", "openai/gpt-5", "HTTP 503 (overloaded)")
	assert.Empty(t, srv.ListModelBreakers())

	// Second failure trips it.
	srv.modelBreakers.recordFailureWithReason("openrouter", "openai/gpt-5", "HTTP 529 (overloaded)")
	// Trip a second pair on another provider to verify sorting.
	srv.modelBreakers.recordFailureWithReason("anthropic", "claude-opus-4", "upstream timeout")
	srv.modelBreakers.recordFailureWithReason("anthropic", "claude-opus-4", "upstream timeout")

	listed := srv.ListModelBreakers()
	require.Len(t, listed, 2)
	assert.Equal(t, "anthropic", listed[0].Provider)
	assert.Equal(t, "claude-opus-4", listed[0].Model)
	assert.Equal(t, "open", listed[0].State)
	assert.Equal(t, 2, listed[0].Failures)
	assert.Equal(t, 1, listed[0].Cycles)
	assert.Equal(t, 30*time.Second, listed[0].RetryAfter)
	assert.Equal(t, clk.Now().Add(30*time.Second), listed[0].CooldownUntil)
	assert.Equal(t, "upstream timeout", listed[0].LastError)

	assert.Equal(t, "openrouter", listed[1].Provider)
	assert.Equal(t, "openai/gpt-5", listed[1].Model)
	assert.Equal(t, "HTTP 529 (overloaded)", listed[1].LastError)

	// After cooldown elapses, snapshot reports half_open with zero retry_after.
	clk.Advance(30 * time.Second)
	listed = srv.ListModelBreakers()
	require.Len(t, listed, 2)
	assert.Equal(t, "half_open", listed[0].State)
	assert.Zero(t, listed[0].RetryAfter)
	assert.True(t, listed[0].CooldownUntil.IsZero())

	// Resetting one pair is case-insensitive and leaves the other intact.
	assert.True(t, srv.ResetModelBreaker("ANTHROPIC", "CLAUDE-OPUS-4"))
	assert.False(t, srv.ResetModelBreaker("anthropic", "claude-opus-4"))
	listed = srv.ListModelBreakers()
	require.Len(t, listed, 1)
	assert.Equal(t, "openrouter", listed[0].Provider)

	// ResetAll clears all remaining tripped breakers and reports how many were active.
	assert.Equal(t, 1, srv.ResetAllModelBreakers())
	assert.Empty(t, srv.ListModelBreakers())
	assert.Zero(t, srv.ResetAllModelBreakers())
}
