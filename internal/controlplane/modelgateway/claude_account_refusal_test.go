package modelgateway_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

const claudeContentRefused = `{"type":"error","error":{"type":"permission_error",` +
	`"message":"Output blocked by content filtering policy"},"request_id":"req_fake"}`

// Scenario (issue #1794): the account tried last is refused with an account-level answer while every other account
// rests. The client must get the gateway's own 429 with the first time an account is free, as for a 429, not the
// provider's refusal: Claude Code exits on a 403 and ends the Dispatch as worker_error, but waits on a 429. A refusal
// of the request itself (unknown, issue #1413) and a refusal with no rest to name (every account off for good) stay
// the provider's.
func TestAnAccountLevelRefusalWithNoAccountLeftIsTheGatewaysOwn429(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		answer claudeAnswer
		// own says the client gets the gateway's 429 with a Retry-After; otherwise the provider's answer as it is.
		own bool
		// noRest says no account names a rest end (firstFree finds none), as when every account was taken off.
		noRest bool
	}{
		{
			name:   "a 403 permission error",
			answer: claudeAnswer{http.StatusForbidden, claudeOtherForbidden}, own: true,
		},
		{name: "a 429", answer: claudeAnswer{http.StatusTooManyRequests, claudeRateLimited}, own: true},
		{
			name:   "no account names a rest end",
			answer: claudeAnswer{http.StatusForbidden, claudeOtherForbidden}, noRest: true,
		},
		{
			name:   "an organization disabled, taken off for good",
			answer: claudeAnswer{http.StatusForbidden, claudeOrgDisabledWords},
		},
		{
			name:   "an organization refuses OAuth, taken off for good",
			answer: claudeAnswer{http.StatusForbidden, claudeOAuthNotAllowed},
		},
		{
			name:   "a refusal of the request's content",
			answer: claudeAnswer{http.StatusForbidden, claudeContentRefused},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend, got := claudeBackend(t, claudeAnswers(tc.answer))
			until := time.Now().Add(time.Hour).Truncate(time.Second)
			acc := &accounts{ids: []string{"acc_1", "acc_2"}, keepCooling: tc.noRest}
			require.NoError(t, acc.CoolDown(t.Context(), "", "acc_2", until,
				modelgateway.CoolingUsageLimit, "used up"))
			g := newClaudeGateway(t, backend, acc)

			status, headers, body := g.call(t, g.key, askClaude+`,"stream":true}`)

			if tc.noRest {
				assert.Equal(t, 2, got.calls(), "no account rests: both are tried")
			} else {
				assert.Equal(t, 1, got.calls(), "only the account that is not resting is tried")
			}

			if tc.own {
				assert.Equal(t, http.StatusTooManyRequests, status, body)
				assert.NotEmpty(t, headers.Get("Retry-After"), "the first time an account is free")
				assert.Contains(t, body, "account_unavailable")

				if tc.answer.status != http.StatusTooManyRequests { // a 429 rests its own account sooner
					assert.Contains(t, body, fmt.Sprintf(`"resets_at":%d`, until.Unix()), "the earliest reset")
				}

				return
			}

			assert.Equal(t, tc.answer.status, status, body)
			assert.JSONEq(t, tc.answer.body, body)
		})
	}
}

// Scenario (issue #1794, review of PR #1818): Anthropic's 529 overloaded is account-level too (classifyFailure reads
// it as overloaded), so once no account is left it is the gateway's 429 with the first free time, on the Messages
// route (the other account resting) and on count_tokens (the one account, which the refusal rests).
func TestAnAnthropic529WithNoAccountLeftIsTheGatewaysOwn429(t *testing.T) {
	t.Parallel()

	const overloaded = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`

	for _, tc := range []struct {
		route string
		ids   []string
		rest  bool
	}{
		{"/v1/messages", []string{"acc_1", "acc_2"}, true},
		{"/v1/messages/count_tokens", nil, false},
	} {
		t.Run(tc.route, func(t *testing.T) {
			t.Parallel()

			backend, _, _ := anthropicBackend(t, claudeAnswers(claudeAnswer{529, overloaded}))
			acc := &accounts{ids: tc.ids}
			until := time.Now().Add(time.Hour).Truncate(time.Second)
			if tc.rest {
				require.NoError(t, acc.CoolDown(t.Context(), "", "acc_2", until, modelgateway.CoolingUsageLimit, "used up"))
			}
			g := newClaudeGateway(t, backend, acc)

			status, headers, body := g.send(t, tc.route, claudeCodeAsk, "Authorization", "Bearer "+g.key)

			require.Equal(t, http.StatusTooManyRequests, status, body)
			assert.NotEmpty(t, headers.Get("Retry-After"))
			assert.Contains(t, body, "account_unavailable")

			first, err := acc.FirstFree(t.Context(), "", nil)
			require.NoError(t, err)
			require.False(t, first.Until.IsZero(), "the earliest reset must be recorded")
			assert.Contains(t, body, fmt.Sprintf(`"resets_at":%d`,
				first.Until.Add(time.Second-time.Nanosecond).Unix()), "the earliest reset")
		})
	}
}
