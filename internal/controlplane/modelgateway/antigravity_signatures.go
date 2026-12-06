package modelgateway

import (
	"sync"
	"time"
)

// Gemini signs its reasoning before a tool call, and wants the signature back with the call when the history is sent
// again; a chat client keeps no such field. The gateway keeps each signature in memory by the call's id, as 9router-go
// (internal/translator/thought_signature_store.go:386,463), CLIProxyAPI (internal/cache/
// antigravity_reasoning_replay_cache.go), 9router (open-sse/executors/antigravity.js:330-345) and the opencode plugin
// (src/plugin/cache/signature-cache.ts) do. A restart forgets them; the first call of a turn then carries the sentinel,
// as before (issue #2223).
const (
	// antigravitySignatureTTL and antigravitySignatureMax are 9router-go's memory tier: an hour, 2,000 entries.
	antigravitySignatureTTL = time.Hour
	antigravitySignatureMax = 2000
)

type antigravitySignature struct {
	signature string
	until     time.Time
}

// antigravitySignatures keeps thought signatures by tool call id.
type antigravitySignatures struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[string]antigravitySignature
}

func newAntigravitySignatures(now func() time.Time) *antigravitySignatures {
	return &antigravitySignatures{now: now, entries: map[string]antigravitySignature{}}
}

// Keep remembers the signature of a tool call.
func (a *antigravitySignatures) Keep(callID, signature string) {
	if callID == "" || signature == "" {
		return
	}

	now := a.now()

	a.mu.Lock()
	defer a.mu.Unlock()

	if _, known := a.entries[callID]; !known && len(a.entries) >= antigravitySignatureMax {
		a.prune(now)
	}

	a.entries[callID] = antigravitySignature{signature: signature, until: now.Add(antigravitySignatureTTL)}
}

// Signature returns the kept signature of a tool call, "" when none is kept or it expired.
func (a *antigravitySignatures) Signature(callID string) string {
	if callID == "" {
		return ""
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	entry, ok := a.entries[callID]
	if !ok {
		return ""
	}

	if !entry.until.After(a.now()) {
		delete(a.entries, callID)

		return ""
	}

	return entry.signature
}

// prune drops the expired entries and, if the map is still full, the ones closest to expiring, so a new entry fits.
func (a *antigravitySignatures) prune(now time.Time) {
	for id, entry := range a.entries {
		if !entry.until.After(now) {
			delete(a.entries, id)
		}
	}

	for len(a.entries) >= antigravitySignatureMax {
		oldest, at := "", time.Time{}

		for id, entry := range a.entries {
			if oldest == "" || entry.until.Before(at) {
				oldest, at = id, entry.until
			}
		}

		delete(a.entries, oldest)
	}
}
