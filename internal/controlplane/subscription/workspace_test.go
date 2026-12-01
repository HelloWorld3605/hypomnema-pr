package subscription_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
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

// deactivated answers the limits call 402 with code for one workspace, and the windows for the others.
func (w *world) deactivated(workspace, code string) {
	w.t.Helper()

	chatgpt := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/backend-api/wham/rate-limit-reset-credits" {
			_, _ = rw.Write([]byte(`[]`))

			return
		}

		if r.Header.Get("Chatgpt-Account-Id") == workspace {
			rw.WriteHeader(http.StatusPaymentRequired)
			_, _ = rw.Write([]byte(`{"detail":{"code":"` + code + `"}}`))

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

	w.deactivated(chatGPTAccount, "deactivated_workspace")

	_, _ = w.subs.Limits(t.Context(), first.ID, true)

	assert.Equal(t, orchestration.AccountDisabled, w.account(first.ID).Status)
	assert.Equal(t, orchestration.AccountDisabled, w.account(second.ID).Status, "the same workspace")
	assert.Equal(t, orchestration.AccountActive, w.account(other.ID).Status, "another workspace")

	token, err := w.subs.Token(t.Context(), "codex", "")
	require.NoError(t, err)
	assert.Equal(t, other.ID, token.AccountID)
}

// Scenario (issue #1485, item 2): the limits call is answered 402 with a padded deactivated_workspace. The code is not
// ChatGPT's exact code, so no workspace is taken off, as a model call's refusal is read (modelgateway classifyFailure
// and codex.Failure.WorkspaceDeactivated compare the code untrimmed); the code is trimmed only where it is shown.
func TestALimitsCallWithAPaddedCodeTakesNoWorkspaceOff(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	account := w.loginAs(chatGPTAccount, "a@example.com")

	w.deactivated(chatGPTAccount, " deactivated_workspace ")

	_, err := w.subs.Limits(t.Context(), account.ID, true)
	require.Error(t, err)
	require.NotErrorIs(t, err, subscription.ErrWorkspaceDeactivated)
	assert.Contains(t, err.Error(), "(deactivated_workspace)", "shown trimmed")
	assert.Equal(t, orchestration.AccountActive, w.account(account.ID).Status)
}

// notices are the Inbox items about accounts.
func (w *world) notices() []inboxstore.Todo {
	w.t.Helper()

	page, err := w.orch.Inbox().List(w.t.Context(), inboxstore.Filter{SourceKind: inboxstore.FromAccount}, "", 50)
	require.NoError(w.t, err)

	return page.Items
}

// Scenario: the accounts of a deactivated workspace stay out of use whatever happens next, until the owner turns
// them on: after a restart (a new service over the same database), when the hour a 402 used to rest for has passed,
// after a sign-in refresh, after signing in again, and after "Check again" read the limits fine. Their limits are not
// asked meanwhile, a limit reset is refused, and only the owner's switch turns one on, that one alone.
func TestADeactivatedWorkspaceStaysOffUntilTheOwnerTurnsItOn(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	first := w.loginAs(chatGPTAccount, "a@example.com")
	second := w.loginAs(chatGPTAccount, "b@example.com")

	var calls atomic.Int32

	var back atomic.Bool

	chatgpt := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/backend-api/wham/rate-limit-reset-credits" {
			_, _ = rw.Write([]byte(`[]`))

			return
		}

		calls.Add(1)

		if !back.Load() {
			rw.WriteHeader(http.StatusPaymentRequired)
			_, _ = rw.Write([]byte(`{"detail":{"code":"deactivated_workspace",` +
				`"message":"Bearer abcdefghijklmnopqrstuvwxyz0123456789"}}`))

			return
		}

		_, _ = rw.Write([]byte(`{"rate_limit": {"primary_window": {"used_percent": 3, "limit_window_seconds": 18000}}}`))
	}))
	t.Cleanup(chatgpt.Close)
	w.codex.ReadLimitsFrom(chatgpt.URL)

	_, _ = w.subs.Limits(t.Context(), first.ID, true)
	require.EqualValues(t, 1, calls.Load())

	off := func(why string) {
		t.Helper()

		for _, id := range []string{first.ID, second.ID} {
			a := w.account(id)
			assert.Equal(t, orchestration.AccountDisabled, a.Status, why)
			assert.Equal(t, orchestration.OffWorkspaceDeactivated, a.OffCode, why)
			assert.NotContains(t, a.OffReason, "abcdefghijklmnop", "no token is kept")
		}

		_, err := w.subs.Token(t.Context(), "codex", "")
		require.ErrorIs(t, err, subscription.ErrNoAccount, why)
	}

	off("taken off")

	// A restart: a new service over the same database.
	w.subs = subscription.New(w.orch, w.vault, w.clock, slog.New(slog.DiscardHandler), w.codex)
	off("after a restart")

	w.clock.advance(3 * time.Hour)
	off("after the hour a 402 rested for")

	_, err := w.subs.Refresh(t.Context(), second.ID) // the fake accepts the last login's refresh token
	require.NoError(t, err)
	off("after a sign-in refresh")

	again := w.loginAs(chatGPTAccount, "a@example.com")
	require.Equal(t, first.ID, again.ID)
	off("after signing in again")

	_, err = w.subs.Limits(t.Context(), first.ID, true)
	require.ErrorIs(t, err, subscription.ErrWorkspaceDeactivated, "no earlier reading: why there is none")
	assert.EqualValues(t, 1, calls.Load(), "an account of a deactivated workspace is not asked")

	_, err = w.subs.UseReset(t.Context(), first.ID, "req-00000001", "")
	require.ErrorIs(t, err, subscription.ErrWorkspaceDeactivated, "a reset would be spent for nothing")

	// A usage limit it rested on before cannot put it back in use either (issue #1438's "use again").
	require.NoError(t, w.orch.CoolAccount(t.Context(), "codex", first.ID, w.clock.Now().Add(time.Hour),
		"usage_limit", "limit"))
	_, err = w.subs.EndUsageLimit(t.Context(), first.ID)
	require.ErrorIs(t, err, subscription.ErrWorkspaceDeactivated)

	// The workspace answers again: "Check again" reads once and shows it, turning nothing on.
	back.Store(true)

	checked, err := w.subs.CheckWorkspace(t.Context(), first.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, checked.Windows)
	assert.EqualValues(t, 2, calls.Load(), "one call")
	off("after Check again read the limits")

	require.NoError(t, w.orch.EnableAccount(t.Context(), first.ID))
	assert.Equal(t, orchestration.AccountActive, w.account(first.ID).Status)
	assert.Empty(t, w.account(first.ID).OffCode, "the owner's switch ends it")
	assert.Equal(t, orchestration.AccountDisabled, w.account(second.ID).Status, "the other stays off until he turns it on")

	assert.Len(t, w.notices(), 1, "one notice for the workspace and its deactivation")
}

// Scenario: three accounts of one workspace are refused at the same moment. They are taken off together and the
// owner gets one notice naming them; a later refusal of the same deactivation adds none. Once he turned them all on,
// a new deactivation is a new notice.
func TestFailuresAtTheSameTimeMakeOneNotice(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	accounts := []subscription.Account{
		w.loginAs(chatGPTAccount, "a@example.com"), w.loginAs(chatGPTAccount, "b@example.com"),
		w.loginAs(chatGPTAccount, "c@example.com"),
	}

	var wg sync.WaitGroup

	for _, a := range accounts {
		wg.Go(func() {
			assert.NoError(t, w.subs.TakeWorkspaceOff(t.Context(), "codex", a.ID, "deactivated_workspace"))
		})
	}

	wg.Wait()

	notices := w.notices()
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0].Title, "Workspace deactivated by OpenAI")

	for _, a := range accounts {
		assert.Contains(t, notices[0].Notes, a.Label)
	}

	w.clock.advance(time.Minute)
	require.NoError(t, w.subs.TakeWorkspaceOff(t.Context(), "codex", accounts[0].ID, "deactivated_workspace"))
	assert.Len(t, w.notices(), 1, "the same deactivation")

	for _, a := range accounts {
		require.NoError(t, w.orch.EnableAccount(t.Context(), a.ID))
	}

	w.clock.advance(time.Hour)
	require.NoError(t, w.subs.TakeWorkspaceOff(t.Context(), "codex", accounts[1].ID, "deactivated_workspace"))
	assert.Len(t, w.notices(), 2, "a new deactivation once he turned them on")
}
