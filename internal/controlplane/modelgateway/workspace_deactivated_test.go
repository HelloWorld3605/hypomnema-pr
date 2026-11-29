package modelgateway_test

import (
	"net/http"
	"strings"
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

	body := `{"detail":{"code":"deactivated_workspace","message":"Workspace deactivated. Bearer sk-secret-123456789"}}`
	backend, _ := codexBackend(t, plain(http.StatusPaymentRequired, body))
	subs := &accounts{}
	g := newCodexGateway(t, backend, subs)

	status, _, answer := g.call(t, g.key, askSol+`}`)
	require.Equal(t, http.StatusPaymentRequired, status, answer)

	off, reasons := subs.workspacesOff()
	assert.Equal(t, []string{"acc_1"}, off)
	require.Len(t, reasons, 1)
	assert.True(t, strings.HasPrefix(reasons[0], "deactivated_workspace"), reasons[0])
	assert.NotContains(t, reasons[0], "sk-secret", "no token is passed on")
	assert.Empty(t, subs.codeOf("acc_1"), "no timed rest: only the owner turns it on again")
}

// Scenario: a 402 that names deactivated_workspace only in its words, or with no code, is the 402 it always was:
// credits or a payment, a timed rest, and no workspace taken off.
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
			require.Equal(t, http.StatusPaymentRequired, status, answer)

			off, _ := subs.workspacesOff()
			assert.Empty(t, off)
			assert.Equal(t, "billing", string(subs.codeOf("acc_1")))
		})
	}
}
