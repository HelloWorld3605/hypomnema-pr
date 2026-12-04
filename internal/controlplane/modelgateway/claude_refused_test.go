package modelgateway_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// A Claude account Anthropic refused for good (issue #1763).
//
// The answers are Anthropic's as the references read them, sanitized: Claude Code 2.1.322 reads a revoked token as
// a 401 whose message starts "OAuth access token has been revoked" or a 403 "OAuth token has been revoked" (its
// isOAuthTokenRevoked and serverAuthDenial `^OAuth (?:access )?token has been revoked\b`), a disabled organization
// by the error code organization_disabled (error.details.error_code, error.error_code or error.code) or the words
// "organization has been disabled" (sub2api ratelimit_service.go:435-439 reads the same words), and
// oauth_not_allowed_for_organization / "OAuth authentication is currently not allowed for this organization" as an
// organization refusing every OAuth call for the account (issue #1915; OpenClaw message-patterns.ts:96; OmniRoute
// open-sse/services/usage/claude.ts:404-416).
const (
	claudeRevoked401 = `{"type":"error","error":{"type":"authentication_error",` +
		`"message":"OAuth access token has been revoked."},"request_id":"req_fake"}`
	claudeOrgDisabledCode = `{"type":"error","error":{"type":"permission_error","message":"Forbidden",` +
		`"details":{"error_code":"organization_disabled"}},"request_id":"req_fake"}`
	claudeOrgDisabledWords = `{"type":"error","error":{"type":"permission_error",` +
		`"message":"This organization has been disabled."},"request_id":"req_fake"}`
	claudeOAuthNotAllowedCode = `{"type":"error","error":{"type":"permission_error","message":"Forbidden",` +
		`"details":{"error_code":"oauth_not_allowed_for_organization"}},"request_id":"req_fake"}`
	claudeOAuthNotAllowed = `{"type":"error","error":{"type":"permission_error",` +
		`"message":"OAuth authentication is currently not allowed for this organization."},"request_id":"req_fake"}`
	claudeOtherForbidden = `{"type":"error","error":{"type":"permission_error",` +
		`"message":"Insufficient permissions for this resource."},"request_id":"req_fake"}`
	claudeInvalidToken = `{"type":"error","error":{"type":"authentication_error",` +
		`"message":"Invalid bearer token"},"request_id":"req_fake"}`
	claudeRateLimited = `{"type":"error","error":{"type":"rate_limit_error","message":"Rate limited"}}`
)

// claudeAnswers answers the requests in turn with the statuses and bodies given; the last one again after that, and
// 200 with a whole answer for a status of 200.
func claudeAnswers(answers ...claudeAnswer) http.HandlerFunc {
	var n int

	return func(w http.ResponseWriter, r *http.Request) {
		a := answers[min(n, len(answers)-1)]
		n++

		if a.status == http.StatusOK {
			stream(claudeHello...)(w, r)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}
}

type claudeAnswer struct {
	status int
	body   string
}

// Scenario: Anthropic refuses a Claude account with each of its answers. Only a refusal for good takes the one
// account out of use, with Anthropic's words, and it is not cooled as well: a revoked token that the refresh does not
// bring back (the fresh token refused too, or the refresh token refused by Anthropic), or a 403 permission_error that
// says the organization is disabled or refuses OAuth. A refresh that works, a refresh that fails for another cause,
// another 401, another 403 and a 429 leave it in use, resting as before.
func TestAClaudeAccountRefusedForGoodIsTakenOff(t *testing.T) {
	t.Parallel()

	// A refresh token refused for good, and a refresh refused for another cause (an invalid scope, an account on
	// hold), as the control plane gives them to the gateway (gateway.go cannotRenew).
	dead := fmt.Errorf("%w: %w", modelgateway.ErrTokenUnavailable, fmt.Errorf("%w: refreshing account acc_1: %w",
		modelgateway.ErrCannotRenew, fmt.Errorf("%w: invalid_grant", vault.ErrLoginRejected)))
	refusedOtherwise := fmt.Errorf("%w: %w", modelgateway.ErrTokenUnavailable,
		fmt.Errorf("refreshing account acc_1: %w", fmt.Errorf("%w: invalid_scope", vault.ErrLoginRejected)))

	for _, tc := range []struct {
		name       string
		answers    []claudeAnswer
		refreshErr error
		off        bool
		reason     string
	}{
		{
			name:    "the fresh token is revoked too",
			answers: []claudeAnswer{{http.StatusUnauthorized, claudeRevoked401}},
			off:     true, reason: "authentication_error: OAuth access token has been revoked.",
		},
		{
			name:    "the refresh token is refused",
			answers: []claudeAnswer{{http.StatusUnauthorized, claudeRevoked401}}, refreshErr: dead,
			off: true, reason: "authentication_error: OAuth access token has been revoked.",
		},
		{
			name:    "the refresh is refused for another cause",
			answers: []claudeAnswer{{http.StatusUnauthorized, claudeRevoked401}}, refreshErr: refusedOtherwise,
		},
		{
			name:    "the organization is disabled, by its code",
			answers: []claudeAnswer{{http.StatusForbidden, claudeOrgDisabledCode}},
			off:     true, reason: "permission_error organization_disabled: Forbidden",
		},
		{
			name:    "the organization is disabled, in words",
			answers: []claudeAnswer{{http.StatusForbidden, claudeOrgDisabledWords}},
			off:     true, reason: "permission_error: This organization has been disabled.",
		},
		{
			name:    "the refresh brings the token back",
			answers: []claudeAnswer{{http.StatusUnauthorized, claudeRevoked401}, {http.StatusOK, ""}},
		},
		{
			name:    "the token endpoint cannot be reached",
			answers: []claudeAnswer{{http.StatusUnauthorized, claudeRevoked401}},
			refreshErr: fmt.Errorf("%w: %w", modelgateway.ErrTokenUnavailable,
				errors.New("token endpoint transport failed")),
		},
		{
			name:    "another 401 stays after the refresh",
			answers: []claudeAnswer{{http.StatusUnauthorized, claudeInvalidToken}},
		},
		{
			name:    "an organization refuses OAuth, by its code",
			answers: []claudeAnswer{{http.StatusForbidden, claudeOAuthNotAllowedCode}},
			off:     true, reason: "permission_error oauth_not_allowed_for_organization: Forbidden",
		},
		{
			name:    "an organization refuses OAuth, in words",
			answers: []claudeAnswer{{http.StatusForbidden, claudeOAuthNotAllowed}},
			off:     true, reason: "permission_error: OAuth authentication is currently not allowed for this organization.",
		},
		{
			name:    "another 403 permission error",
			answers: []claudeAnswer{{http.StatusForbidden, claudeOtherForbidden}},
		},
		{
			name:    "a rate limit",
			answers: []claudeAnswer{{http.StatusTooManyRequests, claudeRateLimited}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend, _ := claudeBackend(t, claudeAnswers(tc.answers...))
			acc := &accounts{refreshErr: tc.refreshErr}
			g := newClaudeGateway(t, backend, acc)

			status, _, body := g.call(t, g.key, askClaude+`,"stream":true}`)

			refused, reasons := acc.accountsRefused()
			if !tc.off {
				assert.Empty(t, refused, "the account stays in use")

				if status != http.StatusOK {
					assert.False(t, acc.cooledUntil().IsZero(), "it rests as before")
				}

				return
			}

			assert.NotEqual(t, http.StatusOK, status, body)
			assert.Equal(t, []string{"acc_1"}, refused, "the one account")
			assert.Equal(t, []string{tc.reason}, reasons)
			assert.True(t, acc.cooledUntil().IsZero(), "an account taken off is not cooled as well")
		})
	}
}

// Scenario: Claude Code, through the gateway's Messages route, meets an organization Anthropic disabled. The account
// is taken out of use there as on the chat route, and Claude Code gets Anthropic's answer.
func TestAClaudeAccountRefusedOnTheMessagesRouteIsTakenOff(t *testing.T) {
	t.Parallel()

	backend, _, _ := anthropicBackend(t, claudeAnswers(claudeAnswer{http.StatusForbidden, claudeOrgDisabledWords}))
	acc := &accounts{}
	g := newClaudeGateway(t, backend, acc)

	status, _, body := g.send(t, "/v1/messages",
		`{"model":"sol","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`, "X-Api-Key", g.key)
	require.Equal(t, http.StatusForbidden, status, body)
	assert.JSONEq(t, claudeOrgDisabledWords, body)

	refused, _ := acc.accountsRefused()
	assert.Equal(t, []string{"acc_1"}, refused)
}
