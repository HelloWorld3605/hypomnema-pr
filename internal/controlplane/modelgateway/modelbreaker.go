package modelgateway

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Model-wide circuit breaker for degraded upstream (provider, upstreamModel) pairs (issue #1984).
//
// Complements per-account cooldowns (accounts.go) when an upstream model fails across all accounts or calls:
// once consecutive model-wide upstream failures reach the threshold, the breaker opens and fast-skips the target
// to the next target or Bot fallback without cycling every account on every request. After a bounded cooldown it
// admits a single half-open probe; success closes the breaker and failure re-opens with exponential backoff.
//
// From 9router-go (commit 5659531):
//   - internal/modelbreaker/modelbreaker.go & registry.go: per-(provider, model) keying, bounded registry
//     (4096 entries, 30m idle eviction), capped exponential cooldown (10m max), injected clock;
//   - internal/resilience/circuitbreaker.go: CLOSED -> OPEN -> HALF_OPEN single-probe admission, stalled-probe
//     guard, threshold 5, base cooldown 30s, excluding 4xx caller errors and per-account 401/402/403/429/quota.

type modelBreakerState string

const (
	breakerClosed   modelBreakerState = "closed"
	breakerOpen     modelBreakerState = "open"
	breakerHalfOpen modelBreakerState = "half_open"
)

const (
	defaultBreakerFailureThreshold = 5
	defaultBreakerCooldownBase     = 30 * time.Second
	defaultBreakerCooldownMax      = 10 * time.Minute

	maxModelBreakerEntries = 4096
	modelBreakerIdleTTL    = 30 * time.Minute
	maxBreakerErrorBytes   = 512

	codeModelCircuitOpen = "model_circuit_open"
)

// ModelBreakerStatus is a point-in-time snapshot of one tripped or half-open model circuit breaker.
type ModelBreakerStatus struct {
	Provider      string
	Model         string
	State         string
	Failures      int
	Cycles        int
	RetryAfter    time.Duration
	CooldownUntil time.Time
	LastFailure   time.Time
	LastError     string
}

// modelBreakerOptions configures a modelBreakers registry; zero values use defaults.
type modelBreakerOptions struct {
	failureThreshold int
	cooldownBase     time.Duration
	cooldownMax      time.Duration
}

func (o modelBreakerOptions) withDefaults() modelBreakerOptions {
	if o.failureThreshold <= 0 {
		o.failureThreshold = defaultBreakerFailureThreshold
	}
	if o.cooldownBase <= 0 {
		o.cooldownBase = defaultBreakerCooldownBase
	}
	if o.cooldownMax <= 0 {
		o.cooldownMax = defaultBreakerCooldownMax
	}
	if o.cooldownMax < o.cooldownBase {
		o.cooldownMax = o.cooldownBase
	}
	return o
}

// cooldownFor returns the open window for the nth failed cycle (n >= 1): base doubled per cycle, capped at max.
func (o modelBreakerOptions) cooldownFor(cycle int) time.Duration {
	o = o.withDefaults()
	if cycle < 1 {
		cycle = 1
	}
	d := o.cooldownBase
	for i := 1; i < cycle; i++ {
		if d >= o.cooldownMax/2 {
			return o.cooldownMax
		}
		d *= 2
	}
	return min(d, o.cooldownMax)
}

// modelBreaker tracks admission state for one (provider, upstreamModel) pair.
type modelBreaker struct {
	mu               sync.Mutex
	provider         string
	model            string
	opts             modelBreakerOptions
	state            modelBreakerState
	failures         int
	cycles           int
	until            time.Time
	halfOpenInFlight bool
	halfOpenAt       time.Time
	lastFailure      time.Time
	lastError        string
	now              func() time.Time
}

func newModelBreaker(now func() time.Time, opts modelBreakerOptions) *modelBreaker {
	if now == nil {
		now = time.Now
	}
	return &modelBreaker{
		opts:  opts.withDefaults(),
		state: breakerClosed,
		now:   now,
	}
}

// allow reports whether a request may proceed to this target.
// probe is true when this caller was admitted as the single half-open recovery probe.
// When ok is false, retryAfter is how long until the next probe may be admitted.
func (b *modelBreaker) allow() (probe bool, retryAfter time.Duration, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	switch b.state {
	case breakerClosed:
		return false, 0, true
	case breakerOpen:
		now := b.now()
		if now.Before(b.until) {
			return false, b.until.Sub(now), false
		}
		b.state = breakerHalfOpen
		b.halfOpenInFlight = true
		b.halfOpenAt = now
		return true, 0, true
	case breakerHalfOpen:
		now := b.now()
		if !b.halfOpenInFlight {
			b.halfOpenInFlight = true
			b.halfOpenAt = now
			return true, 0, true
		}
		// Stalled-probe guard (9router-go internal/resilience/circuitbreaker.go:145-153):
		// if an admitted probe never reported back within the current cooldown window,
		// re-open with escalated backoff so the breaker never stalls in half-open.
		probeWindow := b.opts.cooldownFor(max(b.cycles, 1))
		if now.Sub(b.halfOpenAt) >= probeWindow {
			b.cycles++
			b.state = breakerOpen
			b.halfOpenInFlight = false
			b.halfOpenAt = time.Time{}
			b.until = now.Add(b.opts.cooldownFor(b.cycles))
			return false, b.until.Sub(now), false
		}
		wait := max(probeWindow-now.Sub(b.halfOpenAt), time.Second)
		return false, wait, false
	default:
		return false, 0, true
	}
}

// recordSuccess closes the breaker and resets failure and backoff counters.
func (b *modelBreaker) recordSuccess() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.state = breakerClosed
	b.failures = 0
	b.cycles = 0
	b.until = time.Time{}
	b.halfOpenInFlight = false
	b.halfOpenAt = time.Time{}
	b.lastError = ""
}

// recordFailure charges one model-wide upstream failure with an optional error summary.
func (b *modelBreaker) recordFailure(reason string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.now()
	b.lastFailure = now
	if reason = trimBreakerError(reason); reason != "" {
		b.lastError = reason
	}

	switch b.state {
	case breakerHalfOpen:
		b.cycles++
		b.state = breakerOpen
		b.halfOpenInFlight = false
		b.halfOpenAt = time.Time{}
		b.until = now.Add(b.opts.cooldownFor(b.cycles))
	case breakerOpen:
		return
	case breakerClosed:
		b.failures++
		if b.failures >= b.opts.failureThreshold {
			b.cycles = 1
			b.state = breakerOpen
			b.until = now.Add(b.opts.cooldownFor(b.cycles))
		}
	}
}

func trimBreakerError(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxBreakerErrorBytes {
		return s
	}
	return s[:maxBreakerErrorBytes]
}

// snapshot reports the breaker's status if it is currently tripped (open or half-open).
func (b *modelBreaker) snapshot(now time.Time) (ModelBreakerStatus, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.state == breakerClosed {
		return ModelBreakerStatus{}, false
	}

	st := ModelBreakerStatus{
		Provider:    b.provider,
		Model:       b.model,
		State:       string(b.state),
		Failures:    b.failures,
		Cycles:      b.cycles,
		LastFailure: b.lastFailure,
		LastError:   b.lastError,
	}

	switch b.state {
	case breakerClosed:
		return ModelBreakerStatus{}, false
	case breakerOpen:
		if now.Before(b.until) {
			st.RetryAfter = b.until.Sub(now)
			st.CooldownUntil = b.until
		} else {
			st.State = string(breakerHalfOpen)
		}
	case breakerHalfOpen:
		if b.halfOpenInFlight {
			probeWindow := b.opts.cooldownFor(max(b.cycles, 1))
			if rem := probeWindow - now.Sub(b.halfOpenAt); rem > 0 {
				st.RetryAfter = rem
			}
		}
	}

	return st, true
}

// releaseProbe releases an in-flight half-open probe when the request ended without a
// definitive upstream health signal (e.g. caller canceled or received a 4xx caller error).
func (b *modelBreaker) releaseProbe() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.state == breakerHalfOpen && b.halfOpenInFlight {
		b.halfOpenInFlight = false
		b.halfOpenAt = time.Time{}
	}
}

func (b *modelBreaker) currentState() modelBreakerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

func (b *modelBreaker) evictionMeta() (lastFailure time.Time, active bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.lastFailure, b.state != breakerClosed
}

// modelBreakers is a Server-owned, bounded registry of per-(provider, upstreamModel) circuit breakers.
type modelBreakers struct {
	mu      sync.Mutex
	entries map[string]*modelBreaker
	opts    modelBreakerOptions
	now     func() time.Time
}

func newModelBreakers(now func() time.Time, opts modelBreakerOptions) *modelBreakers {
	if now == nil {
		now = time.Now
	}
	return &modelBreakers{
		entries: map[string]*modelBreaker{},
		opts:    opts.withDefaults(),
		now:     now,
	}
}

func modelBreakerKey(provider, upstreamModel string) string {
	return strings.ToLower(provider) + "/" + strings.ToLower(upstreamModel)
}

func (r *modelBreakers) lookup(provider, upstreamModel string) *modelBreaker {
	key := modelBreakerKey(provider, upstreamModel)
	r.mu.Lock()
	b := r.entries[key]
	r.mu.Unlock()
	return b
}

func (r *modelBreakers) getOrCreate(provider, upstreamModel string) *modelBreaker {
	key := modelBreakerKey(provider, upstreamModel)
	r.mu.Lock()
	defer r.mu.Unlock()

	if b, ok := r.entries[key]; ok {
		return b
	}
	r.evictLocked()
	b := newModelBreaker(r.now, r.opts)
	b.provider = provider
	b.model = upstreamModel
	r.entries[key] = b
	return b
}

// evictLocked bounds registry size by dropping idle closed entries first, then oldest by lastFailure
// (9router-go internal/modelbreaker/registry.go:152-202). Caller holds r.mu.
func (r *modelBreakers) evictLocked() {
	idleCutoff := r.now().Add(-modelBreakerIdleTTL)
	for k, b := range r.entries {
		last, active := b.evictionMeta()
		if !active && (last.IsZero() || last.Before(idleCutoff)) {
			delete(r.entries, k)
		}
	}

	if len(r.entries) < maxModelBreakerEntries {
		return
	}

	type entry struct {
		key  string
		last time.Time
	}
	all := make([]entry, 0, len(r.entries))
	for k, b := range r.entries {
		last, _ := b.evictionMeta()
		if last.IsZero() {
			last = idleCutoff
		}
		all = append(all, entry{key: k, last: last})
	}
	slices.SortFunc(all, func(a, b entry) int {
		return a.last.Compare(b.last)
	})
	for _, e := range all {
		if len(r.entries) < maxModelBreakerEntries {
			return
		}
		delete(r.entries, e.key)
	}
}

// allow checks whether a target may be attempted. Healthy targets without prior failures take a
// zero-allocation fast path.
func (r *modelBreakers) allow(provider, upstreamModel string) (probe bool, retryAfter time.Duration, ok bool) {
	if r == nil {
		return false, 0, true
	}
	b := r.lookup(provider, upstreamModel)
	if b == nil {
		return false, 0, true
	}
	return b.allow()
}

// blocked reports whether the target's breaker is open now, without taking a probe: a request that already waits
// for an account's place looks again before it goes upstream.
func (r *modelBreakers) blocked(provider, upstreamModel string) (retryAfter time.Duration, open bool) {
	if r == nil {
		return 0, false
	}
	b := r.lookup(provider, upstreamModel)
	if b == nil {
		return 0, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.state != breakerOpen {
		return 0, false
	}
	now := b.now()
	if !now.Before(b.until) {
		return 0, false
	}
	return b.until.Sub(now), true
}

func (r *modelBreakers) recordSuccess(provider, upstreamModel string) {
	if r == nil {
		return
	}
	if b := r.lookup(provider, upstreamModel); b != nil {
		b.recordSuccess()
	}
}

func (r *modelBreakers) recordFailure(provider, upstreamModel string) {
	r.recordFailureWithReason(provider, upstreamModel, "")
}

func (r *modelBreakers) recordFailureWithReason(provider, upstreamModel, reason string) {
	if r == nil {
		return
	}
	r.getOrCreate(provider, upstreamModel).recordFailure(reason)
}

func (r *modelBreakers) list() []ModelBreakerStatus {
	if r == nil {
		return nil
	}
	now := r.now()
	r.mu.Lock()
	out := make([]ModelBreakerStatus, 0)
	for _, b := range r.entries {
		if st, ok := b.snapshot(now); ok {
			out = append(out, st)
		}
	}
	r.mu.Unlock()

	slices.SortFunc(out, func(a, b ModelBreakerStatus) int {
		return cmp.Or(cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model))
	})
	return out
}

func (r *modelBreakers) reset(provider, upstreamModel string) bool {
	if r == nil {
		return false
	}
	key := modelBreakerKey(provider, upstreamModel)
	r.mu.Lock()
	b, ok := r.entries[key]
	if ok {
		delete(r.entries, key)
	}
	r.mu.Unlock()
	if !ok {
		return false
	}
	wasActive := b.currentState() != breakerClosed
	b.recordSuccess()
	return wasActive
}

func (r *modelBreakers) resetAll() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	entries := make([]*modelBreaker, 0, len(r.entries))
	for k, b := range r.entries {
		entries = append(entries, b)
		delete(r.entries, k)
	}
	r.mu.Unlock()

	resetCount := 0
	for _, b := range entries {
		if b.currentState() != breakerClosed {
			resetCount++
		}
		b.recordSuccess()
	}
	return resetCount
}

// ListModelBreakers returns every currently tripped (open or half-open) model circuit breaker,
// ordered by provider then model.
func (s *Server) ListModelBreakers() []ModelBreakerStatus {
	if s == nil {
		return nil
	}
	return s.modelBreakers.list()
}

// ResetModelBreaker clears the circuit breaker for one (provider, model) pair so the next request
// is admitted immediately. It reports whether a tripped breaker was reset.
func (s *Server) ResetModelBreaker(provider, model string) bool {
	if s == nil {
		return false
	}
	return s.modelBreakers.reset(provider, model)
}

// ResetAllModelBreakers clears every model circuit breaker and returns how many tripped breakers
// were reset.
func (s *Server) ResetAllModelBreakers() int {
	if s == nil {
		return 0
	}
	return s.modelBreakers.resetAll()
}

func (r *modelBreakers) releaseProbe(provider, upstreamModel string) {
	if r == nil {
		return
	}
	if b := r.lookup(provider, upstreamModel); b != nil {
		b.releaseProbe()
	}
}

// isBreakerFailureResponse reports whether an upstream HTTP response represents a model-wide
// upstream failure that should charge the circuit breaker.
//
// Only 5xx/529 overloaded failures (CoolingOverloaded, which already excludes safety/policy
// refusals classified as CoolingUnknown) and 408 Request Timeout count. 4xx caller errors and
// single-account auth/billing/quota/rate-limit errors (401/402/403/429) never trip the breaker.
func isBreakerFailureResponse(status int, code CoolingCode) bool {
	if code == CoolingOverloaded {
		return true
	}
	return status == http.StatusRequestTimeout
}

// isBreakerFailureError reports whether a target error represents a model-wide upstream failure:
// a transport/network failure (*chatTransportError) or an all-accounts live overload (*CoolingError
// with Code == CoolingOverloaded produced by a live upstream refusal, not pre-existing rests).
func isBreakerFailureError(err error) bool {
	if _, ok := errors.AsType[*chatTransportError](err); ok {
		return true
	}
	var cooling *CoolingError
	if errors.As(err, &cooling) && cooling.liveOverload {
		return true
	}
	return false
}

// noteBreakerOutcome updates the target's circuit breaker after a completed attempt.
func (s *Server) noteBreakerOutcome(
	provider, upstreamModel string, probe bool, resp *http.Response, code CoolingCode, err error,
) {
	if s.modelBreakers == nil {
		return
	}
	if err != nil {
		if isBreakerFailureError(err) {
			s.modelBreakers.recordFailureWithReason(provider, upstreamModel, err.Error())
			return
		}
		if probe {
			s.modelBreakers.releaseProbe(provider, upstreamModel)
		}
		return
	}
	if resp == nil {
		if probe {
			s.modelBreakers.releaseProbe(provider, upstreamModel)
		}
		return
	}
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		s.modelBreakers.recordSuccess(provider, upstreamModel)
		return
	}
	if isBreakerFailureResponse(resp.StatusCode, code) {
		reason := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if code != "" {
			reason = fmt.Sprintf("HTTP %d (%s)", resp.StatusCode, code)
		}
		s.modelBreakers.recordFailureWithReason(provider, upstreamModel, reason)
		return
	}
	if probe {
		s.modelBreakers.releaseProbe(provider, upstreamModel)
	}
}

// circuitOpenResponse is the gateway's 503 when every target of a model is short-circuited by an
// open model circuit breaker and no fallback exists.
func circuitOpenResponse(route, model string, retryAfter time.Duration) *http.Response {
	msg := fmt.Sprintf("model %q is temporarily unavailable (circuit breaker open)", model)
	wait := max(1, int((retryAfter+time.Second-time.Nanosecond)/time.Second))
	header := http.Header{
		"Content-Type": {"application/json"},
		"Retry-After":  {strconv.Itoa(wait)},
	}

	if route == "/v1/messages" || route == "/v1/messages/count_tokens" {
		encoded, _ := json.Marshal(map[string]any{ //nolint:errchkjson // Strings always encode.
			"type": "error",
			"error": map[string]string{
				"type":    "overloaded_error",
				"message": msg,
			},
		})
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     header,
			Body:       io.NopCloser(bytes.NewReader(encoded)),
		}
	}

	var body errorBody
	body.Error.Message, body.Error.Type, body.Error.Code = msg, typeServer, codeModelCircuitOpen
	encoded, _ := json.Marshal(body) //nolint:errchkjson // Strings always encode.
	return &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header:     header,
		Body:       io.NopCloser(bytes.NewReader(encoded)),
	}
}
