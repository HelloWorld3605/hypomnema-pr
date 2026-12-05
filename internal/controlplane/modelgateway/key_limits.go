package modelgateway

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
)

const (
	rateLimitWindow = time.Minute
	// maxTrackedKeys bounds in-memory rate-limiter state against unbounded growth across ephemeral keys
	// (From: 9router-go/internal/middleware/ratelimit.go:118-137,813-861,
	// omniroute/src/shared/utils/rateLimiter.ts:168-220).
	maxTrackedKeys = 10000
)

// KeyLimitKind tells which per-key policy limit refused a request.
type KeyLimitKind string

const (
	KeyLimitRPM        KeyLimitKind = "rpm"
	KeyLimitTPM        KeyLimitKind = "tpm"
	KeyLimitTokenQuota KeyLimitKind = "token_quota"
)

// KeyLimitError is returned when a gateway key exceeds its RPM, TPM, or token quota.
type KeyLimitError struct {
	Kind       KeyLimitKind
	Limit      int64
	Current    int64
	RetryAfter time.Duration
}

func (e *KeyLimitError) Error() string {
	switch e.Kind {
	case KeyLimitRPM:
		return fmt.Sprintf("gateway key exceeded its rate limit of %d requests per minute", e.Limit)
	case KeyLimitTPM:
		return fmt.Sprintf("gateway key exceeded its rate limit of %d tokens per minute", e.Limit)
	case KeyLimitTokenQuota:
		return fmt.Sprintf("gateway key exceeded its token quota of %d tokens", e.Limit)
	default:
		return "gateway key limit exceeded"
	}
}

type tokenSample struct {
	at    time.Time
	count int64
}

type keyWindow struct {
	reqs     []time.Time
	tokens   []tokenSample
	lastSeen time.Time
}

// keyRateLimiter tracks in-memory 1-minute sliding windows for per-key RPM and TPM enforcement
// (learned from 9router-go internal/middleware/ratelimit.go, omniroute src/shared/utils/rateLimiter.ts).
type keyRateLimiter struct {
	mu        sync.Mutex
	windows   map[string]*keyWindow
	maxKeys   int
	lastSweep time.Time
}

func newKeyRateLimiter() *keyRateLimiter {
	return newKeyRateLimiterWithCap(maxTrackedKeys)
}

func newKeyRateLimiterWithCap(maxKeys int) *keyRateLimiter {
	if maxKeys <= 0 {
		maxKeys = maxTrackedKeys
	}

	return &keyRateLimiter{
		windows: make(map[string]*keyWindow),
		maxKeys: maxKeys,
	}
}

func (l *keyRateLimiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()

	return len(l.windows)
}

func (l *keyRateLimiter) cap() int {
	if l.maxKeys <= 0 {
		return maxTrackedKeys
	}

	return l.maxKeys
}

func (l *keyRateLimiter) sweepExpiredLocked(cutoff time.Time) {
	for id, w := range l.windows {
		if !w.lastSeen.After(cutoff) {
			delete(l.windows, id)
		}
	}
}

func (l *keyRateLimiter) evictOldestLocked() {
	var (
		oldestID   string
		oldestTime time.Time
		found      bool
	)

	for id, w := range l.windows {
		if !found || w.lastSeen.Before(oldestTime) || (w.lastSeen.Equal(oldestTime) && id < oldestID) {
			oldestID = id
			oldestTime = w.lastSeen
			found = true
		}
	}

	if found {
		delete(l.windows, oldestID)
	}
}

func (l *keyRateLimiter) ensureWindowLocked(keyID string, now, cutoff time.Time) *keyWindow {
	if w := l.windows[keyID]; w != nil {
		return w
	}

	limit := l.cap()
	if len(l.windows) >= limit || (!l.lastSweep.IsZero() && now.Sub(l.lastSweep) >= rateLimitWindow) {
		l.sweepExpiredLocked(cutoff)
		l.lastSweep = now
	} else if l.lastSweep.IsZero() {
		l.lastSweep = now
	}

	for len(l.windows) >= limit {
		l.evictOldestLocked()
	}

	w := &keyWindow{lastSeen: now}
	l.windows[keyID] = w

	return w
}

func (l *keyRateLimiter) allow(keyID string, now time.Time, rpmLimit, tpmLimit *int64) error {
	hasRPM := rpmLimit != nil && *rpmLimit > 0
	hasTPM := tpmLimit != nil && *tpmLimit > 0
	if !hasRPM && !hasTPM {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-rateLimitWindow)
	w := l.windows[keyID]
	if w != nil {
		w.reqs = pruneTimes(w.reqs, cutoff)
		w.tokens = pruneTokens(w.tokens, cutoff)
	}

	if hasTPM && w != nil {
		var used int64
		for _, sample := range w.tokens {
			used += sample.count
		}
		if used >= *tpmLimit {
			w.lastSeen = now
			retryAfter := time.Second
			if len(w.tokens) > 0 {
				if d := w.tokens[0].at.Add(rateLimitWindow).Sub(now); d > retryAfter {
					retryAfter = d
				}
			}

			return &KeyLimitError{Kind: KeyLimitTPM, Limit: *tpmLimit, Current: used, RetryAfter: retryAfter}
		}
	}

	if hasRPM {
		if w != nil && int64(len(w.reqs)) >= *rpmLimit {
			w.lastSeen = now
			retryAfter := time.Second
			if len(w.reqs) > 0 {
				if d := w.reqs[0].Add(rateLimitWindow).Sub(now); d > retryAfter {
					retryAfter = d
				}
			}

			return &KeyLimitError{
				Kind: KeyLimitRPM, Limit: *rpmLimit, Current: int64(len(w.reqs)), RetryAfter: retryAfter,
			}
		}
		if w == nil {
			w = l.ensureWindowLocked(keyID, now, cutoff)
		}
		w.reqs = append(w.reqs, now)
		w.lastSeen = now

		return nil
	}

	if w != nil && len(w.reqs) == 0 && len(w.tokens) == 0 {
		delete(l.windows, keyID)
	}

	return nil
}

func (l *keyRateLimiter) recordTokens(keyID string, now time.Time, tokens int64) {
	if keyID == "" || tokens <= 0 {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-rateLimitWindow)
	w := l.ensureWindowLocked(keyID, now, cutoff)

	w.tokens = pruneTokens(w.tokens, cutoff)
	w.tokens = append(w.tokens, tokenSample{at: now, count: tokens})
	w.lastSeen = now
}

func pruneTimes(stamps []time.Time, cutoff time.Time) []time.Time {
	idx := 0
	for idx < len(stamps) && !stamps[idx].After(cutoff) {
		idx++
	}
	if idx == 0 {
		return stamps
	}
	remaining := copy(stamps, stamps[idx:])

	return stamps[:remaining]
}

func pruneTokens(samples []tokenSample, cutoff time.Time) []tokenSample {
	idx := 0
	for idx < len(samples) && !samples[idx].at.After(cutoff) {
		idx++
	}
	if idx == 0 {
		return samples
	}
	remaining := copy(samples, samples[idx:])

	return samples[:remaining]
}

func (k Key) hasTPMLimit() bool {
	return k.TPMLimit != nil && *k.TPMLimit > 0
}

// CheckKeyLimits enforces per-key token_quota (persistent, respecting quota_reset_at watermark) and
// in-memory sliding-window RPM/TPM limits.
func (s *Service) CheckKeyLimits(ctx context.Context, k Key) error {
	if k.RPMLimit == nil && k.TPMLimit == nil && k.TokenQuota == nil {
		return nil
	}

	if k.TokenQuota != nil && *k.TokenQuota > 0 {
		var since int64
		if k.QuotaResetAt != nil {
			since = k.QuotaResetAt.UnixMilli()
		}

		used, err := s.read().GatewayKeyUsedTokens(ctx, store.GatewayKeyUsedTokensParams{
			KeyID: k.ID, Since: since,
		})
		if err != nil {
			return fmt.Errorf("reading token usage for key %s: %w", k.ID, err)
		}

		if used >= *k.TokenQuota {
			return &KeyLimitError{Kind: KeyLimitTokenQuota, Limit: *k.TokenQuota, Current: used}
		}
	}

	if k.RPMLimit != nil || k.TPMLimit != nil {
		return s.limiter.allow(k.ID, s.clock.Now(), k.RPMLimit, k.TPMLimit)
	}

	return nil
}
