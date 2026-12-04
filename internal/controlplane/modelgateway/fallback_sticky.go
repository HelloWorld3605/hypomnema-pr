package modelgateway

import (
	"sync"
	"time"
)

// fallbackWarm is how long a Bot chat stays pinned to a fallback model after
// its last successful request on it (issue #1930; From: 9router-go SessionSticky,
// internal/db/settings.go:31-34, rotation.go:35; 1h matches subscription/rank.go
// claudeWarm). Staying on the warm fallback prevents mid-session cold cache
// writes when the primary model recovers.
const fallbackWarm = time.Hour

type fallbackPinKey struct {
	keyID   string
	primary string
}

type fallbackPin struct {
	model string
	used  time.Time
}

// fallbackPins remembers which fallback model a Bot chat fell over to during
// its cache-warm window.
type fallbackPins struct {
	mu   sync.Mutex
	pins map[fallbackPinKey]fallbackPin
}

func newFallbackPins() *fallbackPins {
	return &fallbackPins{pins: map[fallbackPinKey]fallbackPin{}}
}

// get returns the pinned fallback model if it is still within fallbackWarm.
func (f *fallbackPins) get(keyID, primary string, now time.Time) (string, bool) {
	if f == nil || keyID == "" || primary == "" {
		return "", false
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	k := fallbackPinKey{keyID: keyID, primary: primary}
	p, ok := f.pins[k]
	if !ok {
		return "", false
	}

	if now.Sub(p.used) >= fallbackWarm {
		delete(f.pins, k)

		return "", false
	}

	return p.model, true
}

// set pins (keyID, primary) to fallbackModel at now and forgets expired pins.
func (f *fallbackPins) set(keyID, primary, fallbackModel string, now time.Time) {
	if f == nil || keyID == "" || primary == "" || fallbackModel == "" {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	for k, p := range f.pins {
		if now.Sub(p.used) >= fallbackWarm {
			delete(f.pins, k)
		}
	}

	f.pins[fallbackPinKey{keyID: keyID, primary: primary}] = fallbackPin{model: fallbackModel, used: now}
}

// clear removes any active pin for (keyID, primary).
func (f *fallbackPins) clear(keyID, primary string) {
	if f == nil || keyID == "" || primary == "" {
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.pins, fallbackPinKey{keyID: keyID, primary: primary})
}
