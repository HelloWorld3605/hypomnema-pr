package subscription_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// A deactivated ChatGPT workspace (issue #1414): every Codex account of the workspace is taken out of use together,
// as sub2api stops every account with the same chatgpt_account_id (openai_team_linked_error.go), our external_id.

const secondWorkspace = "1e2f3a4b-other-workspace"

// loginAs logs an account in for a ChatGPT workspace under an email.
func (w *world) loginAs(workspace, email string) subscription.Account {
	w.t.Helper()

	w.openai.set(func(o *openAI) { o.account, o.email = workspace, email })

	return w.login()
}

// deactivated answers the limits call 402 deactivated_workspace for one workspace, and the windows for the others.
func (w *world) deactivated(workspace string) {
	w.t.Helper()

	chatgpt := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/backend-api/wham/rate-limit-reset-credits" {
			_, _ = rw.Write([]byte(`[]`))

			return
		}

		if r.Header.Get("Chatgpt-Account-Id") == workspace {
			rw.WriteHeader(http.StatusPaymentRequired)
			_, _ = rw.Write([]byte(`{"detail":{"code":"deactivated_workspace"}}`))

			return
		}

		_, _ = rw.Write([]byte(`{"rate_limit": {"primary_window": {"used_percent": 1, "limit_window_seconds": 18000}}}`))
	}))
	w.t.Cleanup(chatgpt.Close)
	w.codex.ReadLimitsFrom(chatgpt.URL)
}

// Scenario: the limits call of one account of a workspace is answered 402 deactivated_workspace. Both accounts of
// that workspace are taken out of use at once; the account of another workspace keeps serving.
func TestALimitsCallOnADeactivatedWorkspaceTakesItsAccountsOff(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := w.loginAs(chatGPTAccount, "a@example.com")
	second := w.loginAs(chatGPTAccount, "b@example.com")
	other := w.loginAs(secondWorkspace, "c@example.com")
	require.NotEqual(t, first.ID, second.ID)

	w.deactivated(chatGPTAccount)

	_, _ = w.subs.Limits(t.Context(), first.ID, true)

	assert.Equal(t, orchestration.AccountDisabled, w.account(first.ID).Status)
	assert.Equal(t, orchestration.AccountDisabled, w.account(second.ID).Status, "the same workspace")
	assert.Equal(t, orchestration.AccountActive, w.account(other.ID).Status, "another workspace")

	token, err := w.subs.Token(t.Context(), "codex", "")
	require.NoError(t, err)
	assert.Equal(t, other.ID, token.AccountID)
}
