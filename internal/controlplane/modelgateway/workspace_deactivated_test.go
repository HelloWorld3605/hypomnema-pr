package modelgateway_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A deactivated ChatGPT workspace (issue #1414): its accounts are taken out of use together, until the owner turns
// them on again, never rested for a time as spent credits are.

// Scenario: the Codex backend answers a model call 402 with detail.code deactivated_workspace. The gateway asks for
// the account's workspace to be taken out of use, with the code and the message only, and rests the account for no
// time: no cooldown ends it by itself (sub2api marks the account failed instead of a timed rest,
// backend/internal/service/ratelimit_service.go:557-563).
func TestACodexModelCallOnADeactivatedWorkspaceTakesItOff(t *testing.T) {
	t.Parallel()

	body := `{"detail":{"code":"deactivated_workspace","message":"Workspace deactivated."}}`
	backend, _ := codexBackend(t, plain(http.StatusPaymentRequired, body))
	subs := &accounts{}
	g := newCodexGateway(t, backend, subs)

	status, _, answer := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusPaymentRequired, status, answer)

	off, reasons := subs.workspacesOff()
	assert.Equal(t, []string{"acc_1"}, off)
	require.Len(t, reasons, 1)
	assert.Equal(t, "deactivated_workspace: Workspace deactivated.", reasons[0], "the code and the message only")
	assert.Empty(t, subs.codeOf("acc_1"), "no timed rest: only the owner turns it on again")
}

// Scenario: a 402 that names deactivated_workspace only in its words, or with no code, is the 402 it always was:
// credits or a payment, a timed rest, and no workspace taken off. With no other account to try, the client gets the
// gateway's 429 naming the billing rest, not the 402 (issue #1794).
func TestA402WithoutTheCodeTakesNoWorkspaceOff(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"words": `{"detail":"deactivated_workspace"}`,
		"none":  `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			backend, _ := codexBackend(t, plain(http.StatusPaymentRequired, body))
			subs := &accounts{}
			g := newCodexGateway(t, backend, subs)

			status, _, answer := g.call(t, g.key, askSol+`}`)
			require.Equal(t, http.StatusTooManyRequests, status, answer)
			assert.Contains(t, answer, `"cooling_code":"billing"`)

			off, _ := subs.workspacesOff()
			assert.Empty(t, off)
			assert.Equal(t, "billing", string(subs.codeOf("acc_1")))
		})
	}
}

// Scenario (issue #1414, row 7): a Codex 402 whose code says credits are spent keeps that code with the words, so the
// account's card can offer "Add credits"; a bare 402 keeps the words alone.
func TestACodex402KeepsItsBillingCodeWithItsWords(t *testing.T) {
	t.Parallel()

	backend, _ := codexBackend(t, plain(http.StatusPaymentRequired,
		`{"error":{"code":"insufficient_quota","message":"You exceeded your current quota."}}`))
	subs := &accounts{}
	g := newCodexGateway(t, backend, subs)

	status, _, answer := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusTooManyRequests, status, answer)
	assert.Equal(t, "billing", string(subs.codeOf("acc_1")))
	assert.Equal(t, "insufficient_quota: You exceeded your current quota.", subs.lastReason())
}

// Scenario (issue #1485, item 1): a Codex 402 whose body echoes a bearer token and an sk- key reaches the client
// without either, as an answer or as a failure inside the stream: the gateway answers with its own words, the status
// and the backend's code, as sub2api answers an upstream 402 with a message of its own
// (backend/internal/service/openai_gateway_upstream_errors.go:792-795).
func TestACodex402BodyIsNotPassedOnToTheClient(t *testing.T) {
	t.Parallel()

	const (
		bearer = "Bearer eyJhbGciOiJIUzI1NiJ9.c2VjcmV0.c2lnbg" //nolint:gosec // a made-up token the test looks for
		key    = "sk-proj-abcdef0123456789"
		failed = `{"type":"billing_error","code":"insufficient_quota","status":402,` +
			`"message":"no credits for ` + bearer + ` or ` + key + `"}`
	)

	for name, backend := range map[string]http.HandlerFunc{
		"answer": plain(http.StatusPaymentRequired, `{"error":`+failed+`,"echo":"`+key+`"}`),
		"stream": stream(
			event(`{"type":"response.created","response":{}}`),
			event(`{"type":"response.failed","response":{"error":`+failed+`}}`)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv, _ := codexBackend(t, backend)
			g := newCodexGateway(t, srv, &accounts{})

			status, _, answer := g.call(t, g.key, askSol+`,"stream":true}`)
			// The only account rests on the 402, so the client gets the gateway's own 429, which carries none of the
			// backend's words (issue #1794); the usage row keeps the backend's billing reason (issue #1821).
			require.Equal(t, http.StatusTooManyRequests, status, answer)
			assert.NotContains(t, answer, "eyJhbGciOiJIUzI1NiJ9")
			assert.NotContains(t, answer, "sk-proj")
			assert.Contains(t, answer, `"cooling_code":"billing"`)
			assert.Contains(t, g.lastUsage(t).Error, "no credits for")
		})
	}
}

// Scenario (review round 1 of PR #1634): the only Codex account answers 402 deactivated_workspace and the model has a
// healthy second target. The workspace is taken off and the request goes on to that target, as before #1485: only the
// words the client sees of a 402 change, never what the gateway decides from the backend's answer.
func TestADeactivatedWorkspaceStillMovesOnToTheNextTarget(t *testing.T) {
	t.Parallel()

	backend, _ := codexBackend(t, plain(http.StatusPaymentRequired,
		`{"detail":{"code":"deactivated_workspace","message":"Workspace deactivated."}}`))
	second, secondCalls := provider(t, plain(http.StatusOK, answer))
	subs := &accounts{}
	g := newCodexGateway(t, backend, subs, second)

	status, _, body := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, secondCalls.calls())

	off, _ := subs.workspacesOff()
	assert.Equal(t, []string{"acc_1"}, off)
}

// Scenario (issue #1485, item 1): Claude Code asks for a Codex model on the Messages route, and the only account's
// workspace is deactivated, with a made-up sk- key echoed in the 402. The account does not rest, so the 402 itself is
// the answer: the client gets it in Anthropic's shape with the gateway's words; the usage row keeps the backend's.
func TestACodex402OnTheMessagesRouteHidesTheBackendsWords(t *testing.T) {
	t.Parallel()

	backend, _ := codexBackend(t, plain(http.StatusPaymentRequired,
		`{"detail":{"code":"deactivated_workspace","message":"Workspace of sk-proj-abcdef0123456789 deactivated."}}`))
	g := newCodexGateway(t, backend, &accounts{})

	status, _, answer := g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(g.key)...)
	require.Equal(t, http.StatusPaymentRequired, status, answer)
	assert.NotContains(t, answer, "sk-proj")
	assert.Contains(t, answer, "payment required")
	assert.Contains(t, g.lastUsage(t).Error, "Workspace of")
}
