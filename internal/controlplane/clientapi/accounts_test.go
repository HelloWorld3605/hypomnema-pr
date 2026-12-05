package clientapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// signedIn stands in for the service that signs accounts in: it adds the
// state of a sign-in to the accounts orchestration keeps, and removes the
// ones that were signed in here.
type signedIn struct {
	svc     *orchestration.Service
	states  map[string]subscription.State
	expires time.Time
	removed map[string]bool
	// limits are the readings of the accounts that have one; refused is why another has none.
	limits  map[string]subscription.Limits
	refused map[string]error
	fresh   map[string]bool
	// usedResets are the requests that used a reset.
	usedResets map[string]bool
	// checks counts the "Check again" calls, by account.
	checks map[string]int
	// ended are the accounts put back in use before their usage limit's time.
	ended map[string]bool
}

// CheckWorkspace reads an account's limits once, as the vendor answers them now (issue #1414).
func (s *signedIn) CheckWorkspace(ctx context.Context, id string) (subscription.Limits, error) {
	if s.checks == nil {
		s.checks = map[string]int{}
	}

	s.checks[id]++

	return s.Limits(ctx, id, true)
}

func (s *signedIn) Limits(ctx context.Context, id string, fresh bool) (subscription.Limits, error) {
	accounts, err := s.svc.ListAccounts(ctx)
	if err != nil {
		return subscription.Limits{}, err
	}

	if !slices.ContainsFunc(accounts, func(a orchestration.Account) bool { return a.ID == id }) {
		return subscription.Limits{}, fmt.Errorf("%w: account %s", orchestration.ErrNotFound, id)
	}

	if s.fresh == nil {
		s.fresh = map[string]bool{}
	}

	s.fresh[id] = fresh

	if err := s.refused[id]; err != nil {
		return subscription.Limits{}, err
	}

	return s.limits[id], nil
}

func (s *signedIn) List(ctx context.Context) ([]subscription.Account, error) {
	accounts, err := s.svc.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]subscription.Account, 0, len(accounts))

	for _, a := range accounts {
		if s.removed[a.ID] {
			continue
		}

		view := subscription.Account{Account: a, State: s.states[a.ID]}
		if view.State == subscription.StateActive {
			view.AccessTokenExpiresAt = &s.expires
		}

		out = append(out, view)
	}

	return out, nil
}

func (s *signedIn) Remove(_ context.Context, id string) error {
	if s.states[id] == "" {
		return subscription.ErrNoTokens
	}

	s.removed[id] = true

	return nil
}

// Begin starts a sign-in the way the two kinds do: claude asks for the
// address the browser ends on, codex shows a code.
func (s *signedIn) BeginInBrowser(_ context.Context, runtime string) (*subscription.Attempt, error) {
	switch runtime {
	case "claude", "codex":
		return &subscription.Attempt{
			Runtime: runtime, URL: "https://" + runtime + ".example/authorize?state=abc", Paste: true,
			ExpiresIn: 10 * time.Minute,
		}, nil
	default:
		return nil, fmt.Errorf("%w: %q", subscription.ErrUnknownVendor, runtime)
	}
}

// Complete signs the account in when the pasted address carries a code, as a
// vendor accepts one; a sign-in with a code needs nothing pasted.
func (s *signedIn) Complete(ctx context.Context, a *subscription.Attempt, pasted, label string,
) (subscription.Account, error) {
	switch {
	case a.Paste && strings.Contains(pasted, "error="):
		return subscription.Account{}, fmt.Errorf("%w: the vendor refused", subscription.ErrLoginFailed)
	case a.Paste && !strings.Contains(pasted, "code="):
		return subscription.Account{}, fmt.Errorf("%w: %w: the address has no code", subscription.ErrLoginFailed,
			subscription.ErrBadPaste)
	}

	if label == "" {
		label = "owner@example.com"
	}

	made, err := s.svc.AddAccount(ctx, a.Runtime, label)
	if err != nil {
		return subscription.Account{}, err
	}

	s.states[made.ID] = subscription.StateActive

	return subscription.Account{Account: made, State: subscription.StateActive}, nil
}

// Import keeps the session of a file that holds Claude Code's credentials, as
// the vendor reads it; any other file is a bad paste.
func (s *signedIn) Import(ctx context.Context, runtime string, raw []byte, label string,
) (subscription.Account, error) {
	if !strings.Contains(string(raw), "claudeAiOauth") {
		return subscription.Account{}, fmt.Errorf("%w: no claudeAiOauth", subscription.ErrBadPaste)
	}

	if label == "" {
		label = "owner@example.com"
	}

	made, err := s.svc.AddAccount(ctx, runtime, label)
	if err != nil {
		return subscription.Account{}, err
	}

	s.states[made.ID] = subscription.StateActive

	return subscription.Account{Account: made, State: subscription.StateActive}, nil
}

// UseReset uses one of the account's resets as a vendor does: the same
// request sent again uses no second one, an account with none is refused,
// and the windows start again.
// EndUsageLimit puts an account back in use when its reading has no window used up, as the service does after
// reading the limits again.
func (s *signedIn) EndUsageLimit(_ context.Context, id string) (subscription.Account, error) {
	limits, ok := s.limits[id]
	if !ok {
		return subscription.Account{}, fmt.Errorf("%w: account %s", orchestration.ErrNotFound, id)
	}

	for _, w := range limits.Windows {
		if w.UsedPercent >= 100 {
			return subscription.Account{}, fmt.Errorf("%w: its %s window is used up", subscription.ErrQuotaNotBack, w.Name)
		}
	}

	if s.ended == nil {
		s.ended = map[string]bool{}
	}

	s.ended[id] = true

	return subscription.Account{}, nil
}

func (s *signedIn) UseReset(_ context.Context, id, requestID, _ string) (subscription.Limits, error) {
	if strings.ContainsAny(requestID, " !") {
		return subscription.Limits{}, subscription.ErrBadResetRequest
	}

	limits, ok := s.limits[id]
	if !ok {
		return subscription.Limits{}, fmt.Errorf("%w: account %s", orchestration.ErrNotFound, id)
	}

	if s.usedResets == nil {
		s.usedResets = map[string]bool{}
	}

	if !s.usedResets[requestID] {
		if limits.Resets.Available == 0 {
			return subscription.Limits{}, subscription.ErrNoResets
		}

		s.usedResets[requestID] = true
		limits.Resets.Available--
	}

	for i := range limits.Windows {
		limits.Windows[i].UsedPercent = 0
	}

	s.limits[id] = limits

	return limits, nil
}

type servedModels []modelgateway.Model

func (m servedModels) ListModels(context.Context) ([]modelgateway.Model, error) { return m, nil }

func (servedModels) Resolve(context.Context, modelgateway.Model) (modelgateway.Resolved, error) {
	return modelgateway.Resolved{}, nil
}

func (servedModels) ResolveAll(_ context.Context, models []modelgateway.Model) ([]modelgateway.Resolved, error) {
	return make([]modelgateway.Resolved, len(models)), nil
}

func (servedModels) ServedName(context.Context, string, string) (string, bool) { return "", false }

func (servedModels) ApplyModelSpec(
	context.Context, string, []modelgateway.Target, modelgateway.Attributes,
) (modelgateway.Model, error) {
	return modelgateway.Model{}, modelgateway.ErrNotFound
}

func (servedModels) DeleteModel(context.Context, string) error {
	return modelgateway.ErrNotFound
}

func (servedModels) SetAttributes(context.Context, string, modelgateway.Attributes) (modelgateway.Model, error) {
	return modelgateway.Model{}, modelgateway.ErrNotFound
}

// Scenario: the owner opens the Models page (issue #199). Each account shows
// whether it is in use and the state of its sign-in; the owner takes one out
// of use, puts it back, and removes the one that was signed in here. The one
// signed in on a node is not removed from here. A coordinator reads the list
// and changes nothing. The models the gateway serves come with their targets
// in the order they are tried.
func TestTheOwnerManagesAccountsFromTheModelsPage(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	here, err := w.svc.AddAccount(ctx, "codex", "main")
	require.NoError(t, err)
	onNode, err := w.svc.AddAccount(ctx, "claude", "laptop")
	require.NoError(t, err)

	expires := time.Date(2026, 11, 19, 8, 12, 0, 0, time.UTC)
	w.srv.WithAccounts(&signedIn{
		svc: w.svc, states: map[string]subscription.State{here.ID: subscription.StateActive}, expires: expires,
		removed: map[string]bool{},
	}).WithGatewayModels(servedModels{{
		Name: "claude-sonnet", UpdatedAt: expires,
		Targets: []modelgateway.Target{
			{Provider: "claude-subscription", UpstreamModel: "claude-sonnet-5-5"},
			{Provider: "openrouter", UpstreamModel: "deepseek-v4"},
		},
	}})

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	listed, err := pi.ListAccountsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	require.Len(t, listed.JSON200.Data, 2)

	byID := map[string]openapi.Account{}
	for _, a := range listed.JSON200.Data {
		byID[a.Id] = a
	}

	assert.Equal(t, openapi.AccountSignInActive, val(byID[here.ID].SignIn))
	assert.Equal(t, expires, val(byID[here.ID].TokenExpiresAt))
	assert.Nil(t, byID[onNode.ID].SignIn, "an account signed in on a node has no sign-in to show")

	refused, err := pi.DisableAccountWithResponse(ctx, here.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode(), "a coordinator changes no account")

	off, err := owner.DisableAccountWithResponse(ctx, here.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, off.StatusCode(), string(off.Body))
	assert.Equal(t, openapi.AccountStatusDisabled, off.JSON200.Status)
	assert.Equal(t, openapi.AccountSignInActive, val(off.JSON200.SignIn), "its sign-in is kept")

	on, err := owner.EnableAccountWithResponse(ctx, here.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, on.StatusCode(), string(on.Body))
	assert.Equal(t, openapi.AccountStatusActive, on.JSON200.Status)

	missing, err := owner.DisableAccountWithResponse(ctx, "acc_none")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())

	kept, err := owner.RemoveAccountWithResponse(ctx, onNode.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, kept.StatusCode(), "its login is on a node, not here")

	notPi, err := pi.RemoveAccountWithResponse(ctx, here.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, notPi.StatusCode())

	removed, err := owner.RemoveAccountWithResponse(ctx, here.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, removed.StatusCode(), string(removed.Body))

	left, err := owner.ListAccountsWithResponse(ctx)
	require.NoError(t, err)
	require.Len(t, left.JSON200.Data, 1)
	assert.Equal(t, onNode.ID, left.JSON200.Data[0].Id)

	models, err := pi.ListGatewayModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, models.StatusCode(), string(models.Body))
	require.Len(t, models.JSON200.Data, 1)
	assert.Equal(t, []openapi.GatewayModelTarget{
		{Provider: "claude-subscription", UpstreamModel: "claude-sonnet-5-5"},
		{Provider: "openrouter", UpstreamModel: "deepseek-v4"},
	}, models.JSON200.Data[0].Targets, "the targets come in the order they are tried")
}

// Scenario (issue #1305, row 5): an account rests. The list says why in the closed set (cooling_code) and keeps the
// provider's own words (cooling_reason); a node's Dispatch that hit a limit rests its account as a rate limit.
func TestAnAccountThatRestsSaysWhy(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	goKey, err := w.svc.AddAccount(ctx, orchestration.OpenCodeGoRuntime, "go")
	require.NoError(t, err)
	laptop, err := w.svc.AddAccount(ctx, "claude", "laptop")
	require.NoError(t, err)
	idle, err := w.svc.AddAccount(ctx, "codex", "idle")
	require.NoError(t, err)

	until := time.Date(2099, 1, 1, 0, 42, 0, 0, time.UTC)
	require.NoError(t, w.svc.CoolAccount(ctx, orchestration.OpenCodeGoRuntime, goKey.ID, until, "usage_limit",
		"5-hour usage limit reached. Resets in 2hr 15min."))
	require.NoError(t, w.svc.CoolAccount(ctx, "claude", laptop.ID, until, orchestration.CoolingRateLimit,
		"rate_limited"))

	w.srv.WithAccounts(&signedIn{svc: w.svc, states: map[string]subscription.State{}, removed: map[string]bool{}})

	pi, _ := w.token("pi", bearertoken.Coordinator)

	listed, err := pi.ListAccountsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))

	byID := map[string]openapi.Account{}
	for _, a := range listed.JSON200.Data {
		byID[a.Id] = a
	}

	assert.Equal(t, openapi.CoolingUsageLimit, val(byID[goKey.ID].CoolingCode))
	assert.Equal(t, "5-hour usage limit reached. Resets in 2hr 15min.", val(byID[goKey.ID].CoolingReason))
	assert.Equal(t, openapi.CoolingRateLimit, val(byID[laptop.ID].CoolingCode))
	assert.Nil(t, byID[idle.ID].CoolingCode, "an account that does not rest has no code")
	assert.Contains(t, string(listed.Body), `"cooling_code":"usage_limit"`)
}

// Scenario: the Models page asks for an account's limits (issue #199). The
// owner gets each window with the part used and when it starts again; an
// account with nothing to show is answered without windows and with the
// reason, not with an error; a coordinator is refused.
func TestTheOwnerReadsAnAccountsLimits(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	codex, err := w.svc.AddAccount(ctx, "codex", "main")
	require.NoError(t, err)
	pasted, err := w.svc.AddAccount(ctx, "claude", "kept")
	require.NoError(t, err)
	google, err := w.svc.AddAccount(ctx, "antigravity", "trial")
	require.NoError(t, err)

	reset := time.Date(2026, 11, 12, 15, 30, 0, 0, time.UTC)
	read := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	fake := &signedIn{
		svc: w.svc, states: map[string]subscription.State{}, removed: map[string]bool{},
		limits: map[string]subscription.Limits{codex.ID: {
			ReadAt: read,
			Windows: []subscription.Window{
				{Name: "5 hours", UsedPercent: 12, ResetsAt: reset},
				{Name: "week", UsedPercent: 45.5},
			},
		}},
		refused: map[string]error{
			pasted.ID: errors.New("the vendor refused the account's token for its limits (403)"),
			google.ID: subscription.ErrNoLimits,
		},
	}
	w.srv.WithAccounts(fake)

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	got, err := owner.GetAccountLimitsWithResponse(ctx, codex.ID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, got.StatusCode(), string(got.Body))
	require.Len(t, got.JSON200.Windows, 2)
	assert.Equal(t, "5 hours", got.JSON200.Windows[0].Name)
	assert.InDelta(t, 12, got.JSON200.Windows[0].UsedPercent, 0.001)
	assert.Equal(t, reset, val(got.JSON200.Windows[0].ResetsAt))
	assert.Nil(t, got.JSON200.Windows[1].ResetsAt, "the vendor did not say when the week starts again")
	assert.Equal(t, read, val(got.JSON200.ReadAt))
	assert.Nil(t, got.JSON200.Unavailable)
	assert.False(t, fake.fresh[codex.ID])

	fresh := true
	_, err = owner.GetAccountLimitsWithResponse(ctx, codex.ID, &openapi.GetAccountLimitsParams{Fresh: &fresh})
	require.NoError(t, err)
	assert.True(t, fake.fresh[codex.ID], "the refresh button asks the vendor now")

	failed, err := owner.GetAccountLimitsWithResponse(ctx, pasted.ID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, failed.StatusCode(), string(failed.Body))
	assert.Empty(t, failed.JSON200.Windows)
	assert.Equal(t, openapi.AccountLimitsUnavailableFailed, val(failed.JSON200.Unavailable))
	assert.Contains(t, val(failed.JSON200.Detail), "403")

	none, err := owner.GetAccountLimitsWithResponse(ctx, google.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, openapi.AccountLimitsUnavailableNotGiven, val(none.JSON200.Unavailable))
	assert.Nil(t, none.JSON200.Detail)

	missing, err := owner.GetAccountLimitsWithResponse(ctx, "acc_none", nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())

	refused, err := pi.GetAccountLimitsWithResponse(ctx, codex.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())
}

// Scenario (issue #1198): an account read once is not read again: the vendor
// asked to wait, refused its token, or the call failed. Its last windows are
// answered with why they are not fresh, beside them: the kind, the server's
// words and, for a rest, when the vendor is asked again.
func TestAnEarlierReadingOfLimitsSaysWhy(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	read := time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)
	retry := time.Date(2026, 11, 27, 2, 30, 0, 0, time.UTC)
	refusal := fmt.Errorf("%w (401): OAuth token has been revoked", subscription.ErrLimitsRefused)
	failure := errors.New("the vendor answered 500 to the limits call")

	fake := &signedIn{svc: w.svc, states: map[string]subscription.State{}, removed: map[string]bool{},
		limits: map[string]subscription.Limits{}}

	ids := map[string]string{}
	for label, why := range map[string]error{
		"resting": &subscription.LimitsRestingError{Until: retry}, "refused": refusal, "failed": failure,
	} {
		a, err := w.svc.AddAccount(ctx, "claude", label)
		require.NoError(t, err)

		ids[label] = a.ID
		fake.limits[a.ID] = subscription.Limits{
			ReadAt: read, Windows: []subscription.Window{{Name: "5 hours", UsedPercent: 40}}, Stale: why,
		}
	}

	w.srv.WithAccounts(fake)

	owner, _ := w.token("web", bearertoken.Owner)

	limitsOf := func(label string) openapi.AccountLimits {
		t.Helper()

		got, err := owner.GetAccountLimitsWithResponse(ctx, ids[label], nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, got.StatusCode(), string(got.Body))
		require.Len(t, got.JSON200.Windows, 1, "the last windows are kept")
		assert.Equal(t, read, val(got.JSON200.ReadAt))

		return *got.JSON200
	}

	resting := limitsOf("resting")
	assert.Equal(t, openapi.AccountLimitsUnavailableResting, val(resting.Unavailable))
	assert.Equal(t, retry, val(resting.RetryAt))

	refused := limitsOf("refused")
	assert.Equal(t, openapi.AccountLimitsUnavailableRefused, val(refused.Unavailable))
	assert.Contains(t, val(refused.Detail), "revoked")
	assert.Nil(t, refused.RetryAt)

	failed := limitsOf("failed")
	assert.Equal(t, openapi.AccountLimitsUnavailableFailed, val(failed.Unavailable))
	assert.Equal(t, failure.Error(), val(failed.Detail))
}

// Scenario (issue #822): Google wants an Antigravity account verified. The account's limits answer says so, with
// Google's link for the Verify button, and the accounts list gives the link, when Google asked and the next try.
func TestTheOwnerSeesAnAccountGoogleWantsVerified(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	google, err := w.svc.AddAccount(ctx, "antigravity", "trial")
	require.NoError(t, err)

	const link = "https://accounts.google.com/signin/continue?plt=1"

	marked, err := w.svc.MarkAccountVerification(
		ctx, google.ID, 0, link, "Verify your account to continue.", 10*time.Minute,
	)
	require.NoError(t, err)

	fake := &signedIn{
		svc: w.svc, states: map[string]subscription.State{google.ID: subscription.StateActive},
		removed: map[string]bool{},
		refused: map[string]error{google.ID: &subscription.VerificationError{
			Message: "Verify your account to continue.", URL: link, AskedAt: marked.AskedAt, RetryAt: marked.RetryAt,
		}},
	}
	w.srv.WithAccounts(fake)

	owner, _ := w.token("web", bearertoken.Owner)

	limits, err := owner.GetAccountLimitsWithResponse(ctx, google.ID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, limits.StatusCode(), string(limits.Body))
	assert.Empty(t, limits.JSON200.Windows)
	assert.Equal(t, openapi.AccountLimitsUnavailableVerification, val(limits.JSON200.Unavailable))
	assert.Equal(t, link, val(limits.JSON200.VerificationUrl))

	list, err := owner.ListAccountsWithResponse(ctx)
	require.NoError(t, err)
	require.Len(t, list.JSON200.Data, 1)

	v := list.JSON200.Data[0].Verification
	require.NotNil(t, v)
	assert.Equal(t, link, val(v.Url))
	assert.Equal(t, "Verify your account to continue.", val(v.Message))
	assert.True(t, marked.AskedAt.Equal(v.AskedAt))
	assert.True(t, marked.RetryAt.Equal(v.NextTryAt))
	assert.Equal(t, 10*time.Minute, v.NextTryAt.Sub(v.AskedAt))
}

// Scenario: the owner adds accounts from the Models page (issue #199, step
// 2). A Claude or Codex sign-in gives a link and is completed with what the
// browser ended on. A sign-in is completed once, a wrong address is refused and the
// sign-in is begun again, and a coordinator starts none.
func TestTheOwnerSignsAccountsInFromTheModelsPage(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	fake := &signedIn{svc: w.svc, states: map[string]subscription.State{}, removed: map[string]bool{}}
	w.srv.WithAccounts(fake).WithSecrets(noSecrets{})

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	refused, err := pi.BeginAccountSignInWithResponse(ctx,
		openapi.NewAccountSignIn{Runtime: openapi.NewAccountSignInRuntimeClaude})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	label := "work"
	claude := openapi.NewAccountSignIn{Runtime: openapi.NewAccountSignInRuntimeClaude, Label: &label}

	begun, err := owner.BeginAccountSignInWithResponse(ctx, claude)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, begun.StatusCode(), string(begun.Body))
	assert.True(t, begun.JSON200.Paste)
	assert.Nil(t, begun.JSON200.UserCode)
	assert.Contains(t, begun.JSON200.Url, "authorize")
	assert.Equal(t, 600, begun.JSON200.ExpiresInSeconds)

	wrong := "http://localhost:54545/callback?error=denied"
	bad, err := owner.CompleteAccountSignInWithResponse(ctx, begun.JSON200.Id,
		openapi.AccountSignInCallback{Callback: &wrong})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bad.StatusCode(), string(bad.Body))

	right := "http://localhost:54545/callback?code=xyz&state=abc"
	again, err := owner.CompleteAccountSignInWithResponse(ctx, begun.JSON200.Id,
		openapi.AccountSignInCallback{Callback: &right})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, again.StatusCode(), "a sign-in is completed once; one that failed is begun again")

	begun, err = owner.BeginAccountSignInWithResponse(ctx, claude)
	require.NoError(t, err)

	empty, err := owner.CompleteAccountSignInWithResponse(ctx, begun.JSON200.Id, openapi.AccountSignInCallback{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, empty.StatusCode(), "this kind needs the address")

	begun, err = owner.BeginAccountSignInWithResponse(ctx, claude)
	require.NoError(t, err)

	// A paste that cannot be read reached no vendor: the sign-in stays open and the corrected paste completes it
	// (issue #749).
	unread := "localhost:54545/callback"
	typo, err := owner.CompleteAccountSignInWithResponse(ctx, begun.JSON200.Id,
		openapi.AccountSignInCallback{Callback: &unread})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, typo.StatusCode(), string(typo.Body))
	assert.Contains(t, string(typo.Body), "send it again")

	done, err := owner.CompleteAccountSignInWithResponse(ctx, begun.JSON200.Id,
		openapi.AccountSignInCallback{Callback: &right})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, done.StatusCode(), string(done.Body))
	assert.Equal(t, "work", done.JSON200.Label)
	assert.Equal(t, "claude", done.JSON200.Runtime)
	assert.Equal(t, openapi.AccountSignInActive, val(done.JSON200.SignIn))

	codex, err := owner.BeginAccountSignInWithResponse(ctx,
		openapi.NewAccountSignIn{Runtime: openapi.NewAccountSignInRuntimeCodex})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, codex.StatusCode(), string(codex.Body))
	assert.True(t, codex.JSON200.Paste, "Codex is signed in with the browser on the page, as Claude is")
	assert.Nil(t, codex.JSON200.UserCode)

	pasted, err := owner.CompleteAccountSignInWithResponse(ctx, codex.JSON200.Id,
		openapi.AccountSignInCallback{Callback: &right})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, pasted.StatusCode(), string(pasted.Body))
	assert.Equal(t, "owner@example.com", pasted.JSON200.Label, "an account with no name given takes its e-mail")

	listed, err := owner.ListAccountsWithResponse(ctx)
	require.NoError(t, err)
	assert.Len(t, listed.JSON200.Data, 2)
}

// Scenario: the owner changes which account the gateway tries first. An
// account moves one place among the accounts of its own runtime, an account
// at the end stays, and a coordinator moves none.
func TestTheOwnerChangesTheOrderOfAccounts(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	first, err := w.svc.AddAccount(ctx, "codex", "first")
	require.NoError(t, err)
	second, err := w.svc.AddAccount(ctx, "codex", "second")
	require.NoError(t, err)
	third, err := w.svc.AddAccount(ctx, "codex", "third")
	require.NoError(t, err)
	other, err := w.svc.AddAccount(ctx, "claude", "other")
	require.NoError(t, err)

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	order := func() []string {
		listed, err := owner.ListAccountsWithResponse(ctx)
		require.NoError(t, err)

		var ids []string

		for _, a := range listed.JSON200.Data {
			if a.Runtime == "codex" {
				ids = append(ids, a.Id)
			}
		}

		return ids
	}

	up := openapi.AccountMove{Direction: openapi.Up}
	down := openapi.AccountMove{Direction: openapi.Down}

	refused, err := pi.MoveAccountWithResponse(ctx, third.ID, up)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	moved, err := owner.MoveAccountWithResponse(ctx, third.ID, up)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, moved.StatusCode(), string(moved.Body))
	assert.Equal(t, 2, moved.JSON200.Position)
	assert.Equal(t, []string{first.ID, third.ID, second.ID}, order())

	_, err = owner.MoveAccountWithResponse(ctx, third.ID, up)
	require.NoError(t, err)
	stays, err := owner.MoveAccountWithResponse(ctx, third.ID, up)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, stays.StatusCode(), "the first account has nowhere to go up to")
	assert.Equal(t, []string{third.ID, first.ID, second.ID}, order())

	_, err = owner.MoveAccountWithResponse(ctx, third.ID, down)
	require.NoError(t, err)
	assert.Equal(t, []string{first.ID, third.ID, second.ID}, order())

	alone, err := owner.MoveAccountWithResponse(ctx, other.ID, down)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, alone.StatusCode())
	assert.Equal(t, []string{first.ID, third.ID, second.ID}, order(), "another runtime's account moves among its own")

	missing, err := owner.MoveAccountWithResponse(ctx, "acc_none", up)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}

// noSecrets stands for a vault that is set up: a sign-in is begun only then,
// since its tokens are kept there.
type noSecrets struct{}

func (noSecrets) List(context.Context) ([]SecretInfo, error) { return nil, nil }

func (noSecrets) Value(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (noSecrets) Put(context.Context, string, map[string]string) (SecretInfo, error) {
	return SecretInfo{}, nil
}

func (noSecrets) Delete(context.Context, string) error { return nil }

// Scenario: an account is out of its 5 hours and has limit resets (issue
// #199, decision 17). The page shows how many are left; the owner uses one
// and gets the limits as they are after it, with one reset fewer. The same
// request sent again uses no second reset. An account with none left is
// refused with the reason, and a coordinator uses none.
func TestTheOwnerUsesAnAccountsLimitReset(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	codex, err := w.svc.AddAccount(ctx, "codex", "main")
	require.NoError(t, err)
	spent, err := w.svc.AddAccount(ctx, "claude", "spent")
	require.NoError(t, err)

	expires := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	fake := &signedIn{
		svc: w.svc, states: map[string]subscription.State{}, removed: map[string]bool{},
		limits: map[string]subscription.Limits{
			codex.ID: {
				Windows: []subscription.Window{{Name: "5 hours", UsedPercent: 100}},
				Resets:  subscription.Resets{Available: 2, ExpiresAt: expires},
			},
			spent.ID: {Windows: []subscription.Window{{Name: "5 hours", UsedPercent: 100}}},
		},
	}
	w.srv.WithAccounts(fake)

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	read, err := owner.GetAccountLimitsWithResponse(ctx, codex.ID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, read.StatusCode(), string(read.Body))
	require.NotNil(t, read.JSON200.Resets)
	assert.Equal(t, 2, read.JSON200.Resets.Available)
	assert.Equal(t, expires, val(read.JSON200.Resets.ExpiresAt))

	none, err := owner.GetAccountLimitsWithResponse(ctx, spent.ID, nil)
	require.NoError(t, err)
	assert.Nil(t, none.JSON200.Resets, "an account with no reset says nothing of resets")

	refused, err := pi.RedeemAccountLimitResetWithResponse(ctx, codex.ID, openapi.AccountLimitReset{RequestId: "req-1"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	used, err := owner.RedeemAccountLimitResetWithResponse(ctx, codex.ID, openapi.AccountLimitReset{RequestId: "req-1"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, used.StatusCode(), string(used.Body))
	assert.InDelta(t, 0, used.JSON200.Windows[0].UsedPercent, 0.001, "the limits come back as they are after the reset")
	assert.Equal(t, 1, used.JSON200.Resets.Available)

	again, err := owner.RedeemAccountLimitResetWithResponse(ctx, codex.ID, openapi.AccountLimitReset{RequestId: "req-1"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, again.StatusCode(), string(again.Body))
	assert.Equal(t, 1, again.JSON200.Resets.Available, "the same request uses no second reset")

	empty, err := owner.RedeemAccountLimitResetWithResponse(ctx, spent.ID, openapi.AccountLimitReset{RequestId: "req-2"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, empty.StatusCode())
	assert.Contains(t, string(empty.Body), "no limit reset to use")

	bad, err := owner.RedeemAccountLimitResetWithResponse(ctx, codex.ID,
		openapi.AccountLimitReset{RequestId: "not an id!"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bad.StatusCode())

	missing, err := owner.RedeemAccountLimitResetWithResponse(ctx, "acc_none",
		openapi.AccountLimitReset{RequestId: "req-3"})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}

// Scenario: an account's quota came back at its vendor before its usage limit's time (issue #1438). Only the owner
// may put it back in use; one whose limits still show a window used up stays out of use and the answer says why.
func TestTheOwnerPutsAnAccountBackInUseWhenItsQuotaCameBack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	codex, err := w.svc.AddAccount(ctx, "codex", "main")
	require.NoError(t, err)

	fake := &signedIn{
		svc: w.svc, states: map[string]subscription.State{}, removed: map[string]bool{},
		limits: map[string]subscription.Limits{
			codex.ID: {Windows: []subscription.Window{{Name: "5 hours", UsedPercent: 100}}},
		},
	}
	w.srv.WithAccounts(fake)

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	refused, err := pi.EndAccountUsageLimitWithResponse(ctx, codex.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	usedUp, err := owner.EndAccountUsageLimitWithResponse(ctx, codex.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, usedUp.StatusCode())
	assert.Contains(t, string(usedUp.Body), "5 hours window is used up")
	assert.Empty(t, fake.ended)

	fake.limits[codex.ID] = subscription.Limits{Windows: []subscription.Window{{Name: "5 hours", UsedPercent: 3}}}

	back, err := owner.EndAccountUsageLimitWithResponse(ctx, codex.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, back.StatusCode(), string(back.Body))
	assert.Equal(t, codex.ID, back.JSON200.Id)
	assert.True(t, fake.ended[codex.ID])

	missing, err := owner.EndAccountUsageLimitWithResponse(ctx, "acc_none")
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}

// Scenario: the owner imports a Claude Code session from its credentials file
// (issue #828). A coordinator may not; a file that is not Claude Code's is
// refused; the account is answered without the credentials.
func TestTheOwnerImportsAClaudeSessionFromItsCredentialsFile(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	fake := &signedIn{svc: w.svc, states: map[string]subscription.State{}, removed: map[string]bool{}}
	w.srv.WithAccounts(fake).WithSecrets(noSecrets{})

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	file := `{"claudeAiOauth":{"accessToken":"sk-ant-oat-secret","refreshToken":"sk-ant-ort-secret"}}`
	label := "laptop"
	body := openapi.NewAccountImport{Runtime: openapi.NewAccountImportRuntimeClaude, Credentials: &file, Label: &label}

	refused, err := pi.ImportAccountWithResponse(ctx, body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	other := `{"token":"x"}`
	bad, err := owner.ImportAccountWithResponse(ctx,
		openapi.NewAccountImport{Runtime: openapi.NewAccountImportRuntimeClaude, Credentials: &other})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, bad.StatusCode(), string(bad.Body))

	// A body the contract refuses is answered with what is wrong, never with the credentials it carried.
	missing, err := owner.ImportAccountWithBodyWithResponse(ctx, "application/json",
		strings.NewReader(`{"credentials":"{\"claudeAiOauth\":{\"refreshToken\":\"sk-ant-ort-secret\"}}"}`))
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, missing.StatusCode())
	assert.Contains(t, string(missing.Body), "runtime")
	assert.NotContains(t, string(missing.Body), "sk-ant-", "the refusal does not quote the credentials")

	done, err := owner.ImportAccountWithResponse(ctx, body)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, done.StatusCode(), string(done.Body))
	assert.Equal(t, "laptop", done.JSON201.Label)
	assert.Equal(t, "claude", done.JSON201.Runtime)
	assert.NotContains(t, string(done.Body), "sk-ant-", "the credentials are never answered")
}

// Scenario (issue #1763): the owner added two Claude accounts; Anthropic refused one for good two days later. The
// list says when each was added, and for the refused one why and when it went off, from which its card counts how
// long it lived; the other says nothing of being off. Enabling it clears why and when, not when it was added.
func TestAClaudeAccountSaysWhenItWasAddedAndWhenItWasRefused(t *testing.T) {
	t.Parallel()

	clock := &movedClock{}
	w := newWorldAt(t, clock)
	ctx := t.Context()

	login := func(email string) orchestration.Account {
		t.Helper()

		a, err := w.svc.SaveAccountLogin(ctx, orchestration.AccountLogin{
			Runtime: "claude", ExternalID: "org-" + email, Email: email,
		}, func(id string) string { return "vault:" + id })
		require.NoError(t, err)

		return a
	}

	before := clock.Now().Truncate(time.Millisecond)
	refused, serving := login("a@example.com"), login("b@example.com")

	clock.by.Store(int64(52 * time.Hour))

	secret, err := w.secrets.Create(ctx, vault.NewSecret{
		Name: "claude-refused", Kind: vault.KindOAuthTokenSet,
		Payload: vault.Payload{vault.KeyAccessToken: "fake", vault.KeyRefreshToken: "fake"},
	})
	require.NoError(t, err)

	_, err = w.svc.TakeAccountOff(ctx, "claude", refused.ID,
		orchestration.RefusedToken{Secret: "claude-refused", Version: secret.Version},
		"permission_error: This organization has been disabled.")
	require.NoError(t, err)

	w.srv.WithAccounts(&signedIn{svc: w.svc, removed: map[string]bool{}})
	owner, _ := w.token("web", bearertoken.Owner)

	listed, err := owner.ListAccountsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))

	byID := map[string]openapi.Account{}
	for _, a := range listed.JSON200.Data {
		byID[a.Id] = a
	}

	for _, a := range byID {
		assert.False(t, a.CreatedAt.Before(before), "when it was added")
		assert.Less(t, a.CreatedAt.Sub(before), time.Hour, "not when it went off")
	}

	off := byID[refused.ID]
	assert.Equal(t, openapi.AccountStatusDisabled, off.Status)
	assert.Equal(t, openapi.AccountOffCodeAccountRefused, val(off.OffCode))
	assert.Equal(t, "permission_error: This organization has been disabled.", val(off.OffReason))
	require.NotNil(t, off.OffAt)
	assert.InDelta(t, 52*time.Hour, off.OffAt.Sub(off.CreatedAt), float64(time.Minute), "how long it lived")

	assert.Nil(t, byID[serving.ID].OffCode)
	assert.Nil(t, byID[serving.ID].OffAt)

	on, err := owner.EnableAccountWithResponse(ctx, refused.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, on.StatusCode(), string(on.Body))
	assert.Nil(t, on.JSON200.OffCode)
	assert.Nil(t, on.JSON200.OffAt)
	assert.Equal(t, off.CreatedAt, on.JSON200.CreatedAt)
}

// Scenario (issue #1414): ChatGPT deactivated a workspace and its two accounts are off. The list says why, with when,
// the provider's short words and the workspace they share; their limits say the workspace is deactivated. "Check
// again" makes one call and shows what it read, turning nothing on; only the owner's enable turns one on, which ends
// why. A coordinator may not check.
func TestADeactivatedWorkspaceIsShownAndCheckedAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	login := func(email string) orchestration.Account {
		t.Helper()

		a, err := w.svc.SaveAccountLogin(ctx, orchestration.AccountLogin{
			Runtime: "codex", ExternalID: "ws-1", Email: email,
		}, func(id string) string { return "vault:" + id })
		require.NoError(t, err)

		return a
	}

	first, second := login("a@example.com"), login("b@example.com")

	_, err := w.svc.TakeWorkspaceOff(ctx, "codex", first.ID, "deactivated_workspace: Workspace deactivated.")
	require.NoError(t, err)

	read := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	accounts := &signedIn{
		svc: w.svc, removed: map[string]bool{},
		states: map[string]subscription.State{first.ID: subscription.StateActive, second.ID: subscription.StateActive},
		limits: map[string]subscription.Limits{first.ID: {
			Windows: []subscription.Window{{Name: "5 hours", UsedPercent: 4}}, ReadAt: read,
		}},
		refused: map[string]error{second.ID: subscription.ErrWorkspaceDeactivated},
	}
	w.srv.WithAccounts(accounts)

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	listed, err := owner.ListAccountsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))

	for _, a := range listed.JSON200.Data {
		assert.Equal(t, openapi.AccountStatusDisabled, a.Status)
		assert.Equal(t, openapi.AccountOffCodeWorkspaceDeactivated, val(a.OffCode))
		assert.Equal(t, "deactivated_workspace: Workspace deactivated.", val(a.OffReason))
		assert.NotNil(t, a.OffAt)
		assert.Equal(t, "ws-1", val(a.Workspace), "the workspace they share")
	}

	limits, err := owner.GetAccountLimitsWithResponse(ctx, second.ID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, limits.StatusCode(), string(limits.Body))
	assert.Equal(t, openapi.AccountLimitsUnavailableWorkspaceDeactivated, val(limits.JSON200.Unavailable))

	refused, err := pi.CheckAccountWorkspaceWithResponse(ctx, first.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode(), "only the owner checks")

	checked, err := owner.CheckAccountWorkspaceWithResponse(ctx, first.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, checked.StatusCode(), string(checked.Body))
	require.Len(t, checked.JSON200.Windows, 1, "what the call read")
	assert.Equal(t, 1, accounts.checks[first.ID], "one call")

	still, err := owner.CheckAccountWorkspaceWithResponse(ctx, second.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, still.StatusCode(), string(still.Body))
	assert.Equal(t, openapi.AccountLimitsUnavailableWorkspaceDeactivated, val(still.JSON200.Unavailable))

	after, err := owner.ListAccountsWithResponse(ctx)
	require.NoError(t, err)

	for _, a := range after.JSON200.Data {
		assert.Equal(t, openapi.AccountStatusDisabled, a.Status, "checking turns nothing on")
	}

	on, err := owner.EnableAccountWithResponse(ctx, first.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, on.StatusCode(), string(on.Body))
	assert.Equal(t, openapi.AccountStatusActive, on.JSON200.Status)
	assert.Nil(t, on.JSON200.OffCode, "the owner's enable ends why")
}

// Scenario (issue #1949): a limit window whose ResetsAt is zero, Unix epoch 0, or negative omits resets_at in the
// API response instead of emitting "1970-01-01T00:00:00Z".
func TestGetAccountLimitsOmitsNonPositiveResetsAt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	ag, err := w.svc.AddAccount(ctx, "antigravity", "work")
	require.NoError(t, err)

	future := time.Date(2026, 11, 12, 15, 0, 0, 0, time.UTC)
	w.srv.WithAccounts(&signedIn{
		svc: w.svc,
		limits: map[string]subscription.Limits{
			ag.ID: {
				ReadAt: future,
				Windows: []subscription.Window{
					{Name: "5 hours (Claude & GPT)", UsedPercent: 0, ResetsAt: time.Unix(0, 0).UTC()},
					{Name: "week (Claude & GPT)", UsedPercent: 0, ResetsAt: time.Unix(-1, 0).UTC()},
					{Name: "5 hours (Gemini)", UsedPercent: 0},
					{Name: "week (Gemini)", UsedPercent: 25, ResetsAt: future},
				},
			},
		},
	})

	owner, _ := w.token("web", bearertoken.Owner)

	got, err := owner.GetAccountLimitsWithResponse(ctx, ag.ID, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, got.StatusCode(), string(got.Body))
	require.Len(t, got.JSON200.Windows, 4)

	assert.Nil(t, got.JSON200.Windows[0].ResetsAt, "epoch 0 is omitted")
	assert.Nil(t, got.JSON200.Windows[1].ResetsAt, "negative unix timestamp is omitted")
	assert.Nil(t, got.JSON200.Windows[2].ResetsAt, "zero time.Time is omitted")
	require.NotNil(t, got.JSON200.Windows[3].ResetsAt)
	assert.True(t, future.Equal(*got.JSON200.Windows[3].ResetsAt))
}
