package subscription_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// TestAntigravityQuotaGroupRankingAndExhaustionIsolation verifies that
// Antigravity's soft-quota reserve (90 % used), account ranking, and cached
// exhausted-window veto (100 % used) are scoped strictly to the requested
// model's quota group (Gemini vs Claude & GPT) and never cross-contaminate
// (From: Orca f696224dc28, src/main/antigravity/agy-quota-group.ts:16-118,230-258).
func TestAntigravityQuotaGroupRankingAndExhaustionIsolation(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, ideSecret)
	now := w.clock.Now()
	reset := now.Add(3 * time.Hour).UTC().Format(time.RFC3339)
	weekReset := now.Add(4 * 24 * time.Hour).UTC().Format(time.RFC3339)

	var (
		mu        sync.Mutex
		summaries = map[string]string{}
	)

	const sharedRoster = `{"models":{
		"gemini-3.8-flash-high":{"maxTokens":1000000,"maxOutputTokens":64000},
		"claude-sonnet-5-5-high":{"maxTokens":200000,"maxOutputTokens":64000},
		"gpt-oss-120b-medium":{"maxTokens":200000,"maxOutputTokens":64000}
	}}`

	w.google.set(func(g *google) {
		g.user, g.email = "u1", "u1@gmail.example"
		g.rosters["u1"] = sharedRoster
		g.rosters["u2"] = sharedRoster
		g.onRead = func(rw http.ResponseWriter, r *http.Request) bool {
			if !strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary") {
				return false
			}

			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			g.mu.Lock()
			owner := g.owners[tok]
			g.mu.Unlock()

			mu.Lock()
			body := summaries[owner]
			mu.Unlock()

			if body == "" {
				return false
			}

			_, _ = rw.Write([]byte(body))

			return true
		}
	})

	a1, err := w.login()
	require.NoError(t, err)

	w.google.set(func(g *google) { g.user, g.email = "u2", "u2@gmail.example" })
	a2, err := w.login()
	require.NoError(t, err)

	// Warm model lists so TokenFor knows both accounts serve all three models.
	_, ok := w.subs.ServedNames(t.Context(), "antigravity")
	require.True(t, ok)

	// Phase 1: Soft-quota reserve (95 % used on Claude & GPT for a1, 10 % on Gemini;
	// a2 is 10 % used on Claude & GPT, 95 % on Gemini).
	mu.Lock()
	summaries["u1"] = fmt.Sprintf(`{"groups":[
		{"displayName":"Gemini Models","buckets":[
			{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.90,"resetTime":%q},
			{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.90,"resetTime":%q}
		]},
		{"displayName":"Claude and GPT models","buckets":[
			{"bucketId":"3p-5h","window":"5h","remainingFraction":0.05,"resetTime":%q},
			{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.90,"resetTime":%q}
		]}
	]}`, reset, weekReset, reset, weekReset)
	summaries["u2"] = fmt.Sprintf(`{"groups":[
		{"displayName":"Gemini Models","buckets":[
			{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.05,"resetTime":%q},
			{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.90,"resetTime":%q}
		]},
		{"displayName":"Claude and GPT models","buckets":[
			{"bucketId":"3p-5h","window":"5h","remainingFraction":0.90,"resetTime":%q},
			{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.90,"resetTime":%q}
		]}
	]}`, reset, weekReset, reset, weekReset)
	mu.Unlock()

	_, err = w.subs.Limits(t.Context(), a1.ID, true)
	require.NoError(t, err)
	_, err = w.subs.Limits(t.Context(), a2.ID, true)
	require.NoError(t, err)

	// Claude & GPT requests must prefer a2 (a1 is in 3p soft-quota reserve).
	tok, err := w.subs.TokenFor(t.Context(), "antigravity", "claude-sonnet-5-5-high", "")
	require.NoError(t, err)
	assert.Equal(t, a2.ID, tok.AccountID, "3p soft-quota reserve must rank a2 ahead of a1")

	tok, err = w.subs.TokenFor(t.Context(), "antigravity", "gpt-oss-120b-medium", "")
	require.NoError(t, err)
	assert.Equal(t, a2.ID, tok.AccountID, "GPT shares 3p soft-quota reserve with Claude")

	// Gemini requests must prefer a1 (a2 is in Gemini soft-quota reserve).
	tok, err = w.subs.TokenFor(t.Context(), "antigravity", "gemini-3.8-flash-high", "")
	require.NoError(t, err)
	assert.Equal(t, a1.ID, tok.AccountID, "Gemini must rank a1 ahead of a2 without 3p contamination")

	// Phase 2: 100 % exhaustion on Claude & GPT for BOTH accounts, while Gemini still has 90 % on a1.
	mu.Lock()
	summaries["u1"] = fmt.Sprintf(`{"groups":[
		{"displayName":"Gemini Models","buckets":[
			{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.90,"resetTime":%q}
		]},
		{"displayName":"Claude and GPT models","buckets":[
			{"bucketId":"3p-5h","window":"5h","remainingFraction":0.0,"resetTime":%q}
		]}
	]}`, reset, reset)
	summaries["u2"] = fmt.Sprintf(`{"groups":[
		{"displayName":"Gemini Models","buckets":[
			{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.80,"resetTime":%q}
		]},
		{"displayName":"Claude and GPT models","buckets":[
			{"bucketId":"3p-5h","window":"5h","remainingFraction":0.0,"resetTime":%q}
		]}
	]}`, reset, reset)
	mu.Unlock()

	_, err = w.subs.Limits(t.Context(), a1.ID, true)
	require.NoError(t, err)
	_, err = w.subs.Limits(t.Context(), a2.ID, true)
	require.NoError(t, err)

	// Claude & GPT requests are vetoed with a CoolingError until the reset.
	_, err = w.subs.TokenFor(t.Context(), "antigravity", "claude-sonnet-5-5-high", "")
	var cooling *subscription.CoolingError
	require.ErrorAs(t, err, &cooling, "exhausted 3p group must veto TokenFor with CoolingError")
	assert.Equal(t, now.Add(3*time.Hour).UTC().Truncate(time.Second), cooling.Until.UTC().Truncate(time.Second))
	assert.False(t, w.subs.Serves(t.Context(), a1.ID, "claude-sonnet-5-5-high"))
	assert.False(t, w.subs.Serves(t.Context(), a1.ID, "gpt-oss-120b-medium"))

	// Gemini requests on the same accounts still succeed!
	assert.True(t, w.subs.Serves(t.Context(), a1.ID, "gemini-3.8-flash-high"))
	tok, err = w.subs.TokenFor(t.Context(), "antigravity", "gemini-3.8-flash-high", "")
	require.NoError(t, err)
	assert.Equal(t, a1.ID, tok.AccountID, "exhausted 3p group must not block Gemini")
}
