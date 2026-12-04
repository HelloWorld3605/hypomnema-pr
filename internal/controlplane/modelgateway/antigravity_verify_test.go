package modelgateway_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// verifyingAccounts are Antigravity accounts whose store keeps the mark of one Google wants verified (issue #822),
// as the control plane's does: a marked account is passed over until its next try, ten minutes here.
type verifyingAccounts struct {
	googleAccount

	vmu sync.Mutex
	// marks are the links each marked account was given, in order; verifyRetry is verify_retry_at (separate from
	// account_cooldowns, queries/nodes.sql:169); verifying are the accounts whose next try has come; cleared are the
	// accounts Verified was called for.
	marks       map[string][]string
	verifyRetry map[string]time.Time
	verifying   []string
	cleared     []string
}

func (a *verifyingAccounts) Token(
	ctx context.Context, runtime, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	now := time.Now()
	a.vmu.Lock()
	var resting []string
	for id, until := range a.verifyRetry {
		if until.After(now) {
			resting = append(resting, id)
		}
	}
	a.vmu.Unlock()

	token, err := a.googleAccount.Token(ctx, runtime, session, append(slices.Clone(skip), resting...)...)

	a.vmu.Lock()
	defer a.vmu.Unlock()

	token.Verifying = slices.Contains(a.verifying, token.AccountID)

	return token, err
}

func (a *verifyingAccounts) NeedsVerification(
	_ context.Context, token modelgateway.AccountToken, url, _ string,
) (time.Time, error) {
	id := token.AccountID
	retry := time.Now().Add(10 * time.Minute)

	a.vmu.Lock()
	defer a.vmu.Unlock()

	if a.marks == nil {
		a.marks = map[string][]string{}
	}
	if a.verifyRetry == nil {
		a.verifyRetry = map[string]time.Time{}
	}

	a.marks[id] = append(a.marks[id], url)
	a.verifyRetry[id] = retry

	return retry, nil
}

// TokenAfterRefusal gives no token of an account that rests until its next try, as the control plane's accounts do.
func (a *verifyingAccounts) TokenAfterRefusal(
	ctx context.Context, refused modelgateway.AccountToken,
) (modelgateway.AccountToken, error) {
	a.vmu.Lock()
	resting := a.verifyRetry[refused.AccountID].After(time.Now())
	a.vmu.Unlock()

	if resting {
		return modelgateway.AccountToken{}, fmt.Errorf("%w: account %s", modelgateway.ErrAccountResting, refused.AccountID)
	}

	return a.googleAccount.TokenAfterRefusal(ctx, refused)
}

func (a *verifyingAccounts) Verified(_ context.Context, token modelgateway.AccountToken) error {
	a.vmu.Lock()
	defer a.vmu.Unlock()

	a.cleared = append(a.cleared, token.AccountID)

	return nil
}

func (a *verifyingAccounts) marked() (map[string][]string, []string) {
	a.vmu.Lock()
	defer a.vmu.Unlock()

	return a.marks, slices.Clone(a.cleared)
}

// verifyError is Google's error for an account it wants verified (CLIProxyAPI#6182), with a help link before the
// ErrorInfo, as google.rpc errors may carry one.
const verifyError = `{"code":403,"message":"Verify your account to continue.","status":"PERMISSION_DENIED",
  "details":[{"@type":"type.googleapis.com/google.rpc.Help","links":[{"description":"Help",
  "url":"https://support.google.com/accounts/answer/help"}]},
  {"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"VALIDATION_REQUIRED",
  "metadata":{"validation_url":"https://accounts.google.com/signin/continue?plt=1"}}]}`

const verifyAnswer = `{"error":` + verifyError + `}`

// Scenario (issue #822): Google answers a chat under the first Antigravity account with 403 VALIDATION_REQUIRED.
// The account is marked with Google's link and the request is served by the next account; the next request goes to
// that account at once, without trying the marked one, and nothing is cooled as a plain 403 would be.
func TestAChatGoogleWantsVerifiedMarksTheAccountAndTheNextServes(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer access-0" { // acc_1's token
			plain(http.StatusForbidden, verifyAnswer)(w, r)

			return
		}

		stream(geminiEvents...)(w, r)
	})
	account := &verifyingAccounts{googleAccount: googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}}}
	g := newAntigravityGateway(t, backend, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "hello")
	assert.Equal(t, 2, got.calls(), "acc_1, then acc_2")

	marks, cleared := account.marked()
	assert.Equal(t, map[string][]string{"acc_1": {"https://accounts.google.com/signin/continue?plt=1"}}, marks)
	assert.Empty(t, cleared)
	assert.Empty(t, account.waited("acc_1"), "marked, not cooled as a plain 403")

	status, _, _ = g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, 3, got.calls(), "the marked account is not tried")

	header, _ := got.last(t)
	assert.Equal(t, "Bearer acc_2-access-0", header.Get("Authorization"))
}

// Scenario (issue #822): the only account is marked and its next try has come. A chat that works under it clears
// the mark; a chat under an account that is not marked clears nothing.
func TestAChatThatWorksClearsTheMark(t *testing.T) {
	t.Parallel()

	backend, _ := cloudCode(t, stream(geminiEvents...))
	account := &verifyingAccounts{verifying: []string{"acc_1"}}
	g := newAntigravityGateway(t, backend, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)

	_, cleared := account.marked()
	assert.Equal(t, []string{"acc_1"}, cleared)

	plainAccount := &verifyingAccounts{}
	g = newAntigravityGateway(t, backend, plainAccount)

	status, _, _ = g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status)

	_, cleared = plainAccount.marked()
	assert.Empty(t, cleared)
}

// Scenario (issue #822, review of #826): the marked account's next try has come and Google answers 200, but the
// answer does not end well: the stream is empty, carries an error, or asks again for the account to be verified.
// None of these is a success: the mark stays, and the last one marks the account again.
func TestAFailedStreamDoesNotClearTheMark(t *testing.T) {
	t.Parallel()

	for name, events := range map[string][]string{
		"empty": {},
		"an error inside": {
			event(`{"error":{"code":503,"status":"UNAVAILABLE","message":"The service is currently unavailable."}}`),
		},
		"verification asked inside": {event(`{"error":` + strings.ReplaceAll(verifyError, "\n", "") + `}`)},
		"cut before its end": {
			event(`{"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"hel"}]}}]}}`),
		},
	} {
		for _, streamed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, streamed %t", name, streamed), func(t *testing.T) {
				t.Parallel()

				backend, _ := cloudCode(t, stream(events...))
				account := &verifyingAccounts{verifying: []string{"acc_1"}}
				g := newAntigravityGateway(t, backend, account)

				_, _, body := g.call(t, g.key, askFlash+fmt.Sprintf(`,"stream":%t}`, streamed))

				marks, cleared := account.marked()
				assert.Empty(t, cleared, "not a success: %s", body)

				if name == "verification asked inside" {
					assert.Equal(t, []string{"https://accounts.google.com/signin/continue?plt=1"}, marks["acc_1"])
				}
			})
		}
	}
}

// Scenario (issue #822, review of #826): acc_1's token is refused with a 401 while another request marks acc_1. The
// retry is not sent under acc_1 before its next try: the next account serves the request.
func TestTheRetryAfterARefusalGoesToTheNextAccountWhenMarked(t *testing.T) {
	t.Parallel()

	account := &verifyingAccounts{googleAccount: googleAccount{accounts: accounts{ids: []string{"acc_1", "acc_2"}}}}
	backend, got := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer access-0" { // acc_1's token, refused; meanwhile acc_1 is marked
			token := modelgateway.AccountToken{AccountID: "acc_1"}
			_, _ = account.NeedsVerification(r.Context(), token, "https://accounts.google.com/x", "")

			plain(http.StatusUnauthorized, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`)(w, r)

			return
		}

		stream(geminiEvents...)(w, r)
	})
	g := newAntigravityGateway(t, backend, account)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	assert.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 2, got.calls(), "acc_1 once, then acc_2: no resend under acc_1")

	header, _ := got.last(t)
	assert.Equal(t, "Bearer acc_2-access-0", header.Get("Authorization"))
}

func TestReview826RestingRetryMustReleaseOriginalAccount(t *testing.T) {
	t.Parallel()

	account := &verifyingAccounts{}
	var attempts atomic.Int32
	backend, got := cloudCode(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) <= 3 {
			token := modelgateway.AccountToken{AccountID: "acc_1"}
			_, _ = account.NeedsVerification(r.Context(), token, "https://accounts.google.com/x", "")
			plain(http.StatusUnauthorized, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`)(w, r)

			return
		}

		stream(geminiEvents...)(w, r)
	})
	gateway := newAntigravityGateway(t, backend, account)

	for attempt := range 3 {
		status, _, body := gateway.call(t, gateway.key, askFlash+`}`)
		require.Equal(t, http.StatusServiceUnavailable, status, body)
		assert.Contains(t, body, "account_verification_required")
		require.Equal(t, attempt+1, got.calls())

		account.vmu.Lock()
		delete(account.verifyRetry, "acc_1")
		account.vmu.Unlock()
	}

	status, _, body := gateway.call(t, gateway.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 4, got.calls())
}

type markedAfterPick struct{ *verifyingAccounts }

func (a markedAfterPick) Token(
	ctx context.Context, runtime, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	token, err := a.verifyingAccounts.Token(ctx, runtime, session, skip...)
	if err == nil && token.AccountID == "acc_1" {
		_, err = a.NeedsVerification(ctx, token, "https://accounts.google.com/x", "")
	}

	return token, err
}

func (a markedAfterPick) CheckVerification(_ context.Context, token modelgateway.AccountToken) error {
	a.vmu.Lock()
	defer a.vmu.Unlock()

	if a.verifyRetry[token.AccountID].After(time.Now()) {
		return modelgateway.ErrAccountResting
	}

	return nil
}

func TestReview826MarkedAccountDoesNotSendAfterPicking(t *testing.T) {
	t.Parallel()

	for _, route := range []string{"chat", "images"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			account := markedAfterPick{&verifyingAccounts{googleAccount: googleAccount{accounts: accounts{
				ids: []string{"acc_1", "acc_2"},
			}}}}
			var got *seen
			var status int
			var body string

			if route == "chat" {
				backend, requests := cloudCode(t, stream(geminiEvents...))
				got = requests
				gateway := newAntigravityGateway(t, backend, account)
				status, _, body = gateway.call(t, gateway.key, askFlash+`}`)
			} else {
				backend, requests := imageBackend(t, "/v1internal:generateContent",
					answerWith(http.StatusOK, antigravityImageAnswer))
				got = requests
				gateway := newImageGateway(t, account, "", backend.URL)
				status, _, body = gateway.post(t, "/v1/images/generations", gateway.key,
					`{"prompt":"a fox","provider":"antigravity"}`)
			}

			require.Equal(t, http.StatusOK, status, body)
			require.Equal(t, 1, got.calls())
			header, _ := got.last(t)
			assert.Equal(t, "Bearer acc_2-access-0", header.Get("Authorization"))
		})
	}
}
