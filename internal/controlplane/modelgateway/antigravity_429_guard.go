package modelgateway

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// OmniRoute's guard against hammering Antigravity with a request it already
// refused (issue #1841, open-sse/services/antigravity429Guard.ts): Cloud Code
// answers some requests with "429 Resource has been exhausted" whatever the
// account's quota, and the refusal follows the request content. One prompt
// became ~45 refused calls in 20 minutes through the retry layers, which is
// the pattern that gets an account flagged.
//
// Bounded here is the gateway's own failover layer: one request spends a
// budget of upstream 429s (two: the call and one retry), after which the 429
// goes back to the caller. A body that spent its budget is answered locally
// with a 429 until its block ends, so an identical re-send reaches Google
// zero times. The block follows the hint Google gave, capped; without one it
// starts at two minutes and doubles on each repeat, up to thirty.
const (
	antigravity429Budget       = 2
	antigravity429BlockBase    = 2 * time.Minute
	antigravity429BlockMax     = 30 * time.Minute
	antigravity429StrikeWindow = time.Hour
	antigravity429MemoryMax    = 500

	// antigravityRequestRefusedCode is the code of a local answer to a body Antigravity refused with 429. It is
	// OmniRoute's (antigravity429Guard.ts, ANTIGRAVITY_REQUEST_REFUSAL_CODE).
	antigravityRequestRefusedCode = "antigravity_request_refused"
)

// antigravityRefusal is one request body that spent its 429 budget, blocked
// until a time, with how many times in a row it was refused.
type antigravityRefusal struct {
	until   time.Time
	strikes int
}

// antigravity429Fingerprint is "the same request": the provider, the model and
// the request content. OmniRoute keys it by connection, as its budget is one
// connection's (antigravity429Guard.ts, fingerprintAntigravityRequest); here
// the budget spans the provider's accounts, so the key does too, or a re-send
// would reach Google under the next account in turn (review of PR #1862).
// Per-call ids are left out so a client's retry of the same body maps to the
// same key.
func antigravity429Fingerprint(provider, model string, body []byte) string {
	sum := sha256.New()
	sum.Write([]byte(provider))
	sum.Write([]byte{0})
	sum.Write([]byte(model))
	sum.Write([]byte{0})
	sum.Write(body)

	return hex.EncodeToString(sum.Sum(nil))
}

// antigravity429Spent is one request's budget of upstream 429s, and the
// fingerprint its body is blocked under once the budget is spent.
type antigravity429Spent struct {
	max, count  int
	fingerprint string
}

// spend counts one upstream 429 and reports whether the budget is now spent.
func (b *antigravity429Spent) spend() bool {
	b.count++

	return b.count >= b.max
}

// blocked reports the active block for a fingerprint, or false when its body
// may go upstream again.
func (a *antigravityState) blocked(key string, now time.Time) (time.Duration, int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	refusal := a.refusals[key]
	if !refusal.until.After(now) {
		return 0, 0, false
	}

	return refusal.until.Sub(now), refusal.strikes, true
}

// rememberRefusal blocks a fingerprint after its budget was spent: until the
// hint Google gave, capped, or two minutes doubling with each strike. A repeat
// within the strike window after the previous block ended escalates the next.
func (a *antigravityState) rememberRefusal(key string, hint time.Duration, now time.Time) (time.Duration, int) {
	a.mu.Lock()
	defer a.mu.Unlock()

	previous := a.refusals[key]

	strikes := 1
	if !previous.until.IsZero() && previous.until.Add(antigravity429StrikeWindow).After(now) {
		strikes = previous.strikes + 1
	}

	block := min(antigravity429BlockBase<<(strikes-1), antigravity429BlockMax)
	if hint > 0 {
		block = min(hint, antigravity429BlockMax)
	}

	a.refusals[key] = antigravityRefusal{until: now.Add(block), strikes: strikes}
	a.pruneRefusals(now)

	return block, strikes
}

// pruneRefusals drops entries no repeat can escalate, and the oldest while the
// map is over its bound.
func (a *antigravityState) pruneRefusals(now time.Time) {
	for key, refusal := range a.refusals {
		if refusal.until.Add(antigravity429StrikeWindow).Before(now) {
			delete(a.refusals, key)
		}
	}

	for len(a.refusals) > antigravity429MemoryMax {
		var oldestKey string
		var oldest time.Time

		for key, refusal := range a.refusals {
			if oldestKey == "" || refusal.until.Before(oldest) {
				oldestKey, oldest = key, refusal.until
			}
		}

		delete(a.refusals, oldestKey)
	}
}
