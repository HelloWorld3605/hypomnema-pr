package controlplane

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// antigravityWorld is the control plane's gateway over Antigravity accounts kept in its own store, picked by the
// subscription service as in production (issue #1841, review of PR #1862): the model `flash` is served from them,
// and a stand-in for Google's Cloud Code answers their model lists, their quota and their requests.
type antigravityWorld struct {
	clock    *restartClock
	orch     *orchestration.Service
	subs     *subscription.Service
	mux      *http.ServeMux
	key      string
	accounts []string

	mu sync.Mutex
	// quota is the quota summary Google answers; generate answers each request for a model.
	quota    string
	generate http.HandlerFunc
	sent     []string
}

const antigravityFlash = "gemini-3.8-flash-high"

func newAntigravityWorld(t *testing.T, names ...string) *antigravityWorld {
	t.Helper()

	return newAntigravityWorldWithAgy(t, nil, names...)
}

func newAntigravityWorldWithAgy(t *testing.T, agy modelgateway.AgyNodes, names ...string) *antigravityWorld {
	t.Helper()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock := &restartClock{now: time.Now().UTC().Truncate(time.Second)}

	var nextID atomic.Int64

	newID := func(prefix string) string { return fmt.Sprintf("%s_%03d", prefix, nextID.Add(1)) }
	orch := orchestration.New(db, clock, newID)
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)

	secrets := vault.New(db, clock, newID, keyring, nil)
	w := &antigravityWorld{clock: clock, orch: orch, quota: `{"quotaSummary":{"groups":[]}}`}

	for _, name := range names {
		account, err := orch.SaveAccountLogin(ctx, orchestration.AccountLogin{
			Runtime: "antigravity", ExternalID: name, Label: name, Project: "bright-wave-1234",
		}, func(string) string { return vault.Ref(name) })
		require.NoError(t, err)

		_, err = secrets.Create(ctx, vault.NewSecret{
			Name: name, Kind: vault.KindOAuthTokenSet,
			Payload: vault.Payload{vault.KeyAccessToken: name, vault.KeyRefreshToken: "renewal"},
		})
		require.NoError(t, err)

		w.accounts = append(w.accounts, account.ID)
	}

	google := http.NewServeMux()
	google.HandleFunc("GET /manifest", func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(rw, "version: 2.31.4\n")
	})
	google.HandleFunc("POST /v1internal:fetchAvailableModels", func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(rw, `{"models":{"`+antigravityFlash+`":{"maxTokens":1048576,"maxOutputTokens":65536}}}`)
	})
	google.HandleFunc("POST /v1internal:retrieveUserQuotaSummary", func(rw http.ResponseWriter, _ *http.Request) {
		w.mu.Lock()
		quota := w.quota
		w.mu.Unlock()

		_, _ = io.WriteString(rw, quota)
	})
	google.HandleFunc("POST /v1internal:streamGenerateContent", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.sent = append(w.sent, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		generate := w.generate
		w.mu.Unlock()

		generate(rw, r)
	})

	backend := httptest.NewServer(google)
	t.Cleanup(backend.Close)

	logger := slog.New(slog.DiscardHandler)
	vendor := subscription.NewAntigravity(subscription.AntigravityOptions{
		ClientSecret: "secret", TokenURL: backend.URL + "/token", UserInfoURL: backend.URL + "/userinfo",
		CodeAssistHosts: []string{backend.URL}, ManifestURL: backend.URL + "/manifest",
	}, clock)
	w.subs = subscription.New(orch, secrets, clock, logger, vendor)

	gateway := modelgateway.New(db, clock, newID, gatewayProviders(orch),
		func(context.Context, string) (string, error) { return "", nil })
	_, err = gateway.ApplyModel(ctx,
		"name: flash\ntargets:\n  - {provider: antigravity-subscription, model: "+antigravityFlash+"}\n")
	require.NoError(t, err)

	_, w.key, err = gateway.AddKey(ctx, "test", []string{"flash"}, nil)
	require.NoError(t, err)

	w.mux = http.NewServeMux()
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: w.subs}, AntigravityBaseURL: backend.URL,
		AntigravityManifestURL: backend.URL + "/manifest", Agy: agy,
	}).Register(w.mux)

	return w
}

// answer sets how Google answers a request for a model.
func (w *antigravityWorld) answer(handle http.HandlerFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.generate = handle
}

func (w *antigravityWorld) setQuota(summary string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.quota = summary
}

// calls is how many requests for a model reached Google.
func (w *antigravityWorld) calls() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	return len(w.sent)
}

// ask sends one chat request through the gateway as a client does.
func (w *antigravityWorld) ask(t *testing.T, content string) (int, http.Header, string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"flash","messages":[{"role":"user","content":`+strconv.Quote(content)+`}]}`))
	req.Header.Set("Authorization", "Bearer "+w.key)

	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)

	return rec.Code, rec.Header(), rec.Body.String()
}

func (w *antigravityWorld) account(t *testing.T, id string) subscription.Account {
	t.Helper()

	all, err := w.subs.List(t.Context())
	require.NoError(t, err)

	for _, a := range all {
		if a.ID == id {
			return a
		}
	}

	require.FailNow(t, "the account is listed", id)

	return subscription.Account{}
}

func googleAnswers(status int, body string, header ...string) http.HandlerFunc {
	return func(rw http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(header); i += 2 {
			rw.Header().Set(header[i], header[i+1])
		}

		rw.Header().Set("Content-Type", "application/json")
		rw.WriteHeader(status)
		_, _ = io.WriteString(rw, body)
	}
}

// googleRefusesContent is the bare 429 Cloud Code answers some request content with, whatever the quota
// (OmniRoute's antigravity429Guard.ts).
const googleRefusesContent = `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED",` +
	`"message":"Resource has been exhausted (e.g. check quota)."}}`

// Scenario (issue #1841, review of PR #1862, TestReviewGatewayDoesNotRestTheNearQuotaWindow): an account's Gemini
// window has one percent left and resets in two hours. Google refuses a request with a bare 429. The model of that
// account rests until the window resets, as OmniRoute's quota cutoff passes over an account at or below two percent
// remaining (open-sse/services/quotaPreflight.ts:136-140, DEFAULT_MIN_REMAINING_PERCENT = 2), not for the 30 s of a
// rate limit. On the reviewed head the control plane's accounts did not pass the cutoff to the gateway, and the client
// was told to come back in 30 s.
func TestReviewGatewayDoesNotRestTheNearQuotaWindow(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, "first")
	reset := w.clock.Now().Add(2 * time.Hour)
	w.setQuota(`{"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[` +
		`{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.01,"resetTime":"` +
		reset.Format(time.RFC3339) + `"}]}]}}`)
	w.answer(googleAnswers(http.StatusTooManyRequests, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED",`+
		`"message":"You have exhausted your capacity on this model."}}`))

	status, header, body := w.ask(t, "hi")
	require.Equal(t, http.StatusTooManyRequests, status, body)

	wait, err := strconv.Atoi(header.Get("Retry-After"))
	require.NoError(t, err, body)
	assert.InDelta(t, 2*time.Hour.Seconds(), float64(wait), 60, "the model rests until its window resets")

	status, _, body = w.ask(t, "hi again")
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, 1, w.calls(), "a model resting until its window resets is not sent to Google again")
}

// Scenario (issue #1841, review of PR #1862, TestReviewReplayWithTheRealRoundRobin): three accounts, picked in turn.
// Google refuses a request's content with 429 under the first two; the request's budget of two upstream 429s is
// spent and the refusal goes back to the client. The client sends the same body again: it is answered locally and
// reaches Google zero times, whichever account is next in turn (OmniRoute's antigravity429Guard.ts:17-26). On the
// reviewed head the block was kept for the second account only, and the re-send went to the third.
func TestReviewReplayWithTheRealRoundRobin(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, "first", "second", "third")
	w.answer(googleAnswers(http.StatusTooManyRequests, googleRefusesContent))

	status, _, body := w.ask(t, "the same prompt")
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, "antigravity_request_refused")
	require.Equal(t, 2, w.calls(), "the request spends its budget of two upstream 429s")

	for range 3 {
		status, _, body = w.ask(t, "the same prompt")
		require.Equal(t, http.StatusTooManyRequests, status, body)
		assert.Contains(t, body, "antigravity_request_refused")
	}

	assert.Equal(t, 2, w.calls(), "an identical re-send reaches Google zero times while it is blocked")

	// The block is the request's, not an account's: a different request is still served by the third account.
	w.answer(googleAnswers(http.StatusOK, ""))
	w.ask(t, "another prompt")
	assert.Equal(t, 3, w.calls(), "another request still goes to Google")
}

// Scenario (issue #1841, review of PR #1862, TestReviewExhaustedBudgetRespectsRetryAfter): Google refuses a request
// with 429 under two accounts and says in its Retry-After header to come back in ten minutes. The request is blocked
// for those ten minutes, not the two minutes of a refusal that names no wait: OmniRoute reads the headers first
// (executors/antigravity.ts:1816-1835, parseRetryHeaders) and blocks for Google's hint, capped at thirty minutes.
func TestReviewExhaustedBudgetRespectsRetryAfter(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, "first", "second")
	w.answer(googleAnswers(http.StatusTooManyRequests, googleRefusesContent, "Retry-After", "600"))

	status, header, body := w.ask(t, "the same prompt")
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, "antigravity_request_refused")
	assert.Equal(t, "600", header.Get("Retry-After"), "the block follows Google's Retry-After")

	w.clock.advance(5 * time.Minute)

	status, header, body = w.ask(t, "the same prompt")
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, "300", header.Get("Retry-After"), "five minutes of Google's ten are left")
	assert.Equal(t, 2, w.calls())
}

// Scenario (issue #1841, review of PR #1862, TestReviewWrappedTermsRefusalKeepsTheCredentialQuarantined): Google
// refuses an account with a typed TOS_VIOLATION wrapped in response.error, its inner code missing. The account is
// taken out of use until the owner turns it on again, with its appeal link kept, as CLIProxyAPI keeps the
// credential disabled across restarts until the operator re-enables it
// (sdk/cliproxy/auth/antigravity_tos_filestore_test.go:118). A day later no request reaches Google under it. On the
// reviewed head the account stayed active and rested a day only.
func TestReviewWrappedTermsRefusalKeepsTheCredentialQuarantined(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, "first")
	w.answer(googleAnswers(http.StatusForbidden, `{"response":{"error":{"status":"PERMISSION_DENIED",`+
		`"message":"This service has been disabled in this account for violation of Terms of Service.",`+
		`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TOS_VIOLATION",`+
		`"metadata":{"appeal_url":"https://forms.gle/appeal"}}]}}}`))

	status, _, body := w.ask(t, "hi")
	require.NotEqual(t, http.StatusOK, status, body)

	a := w.account(t, w.accounts[0])
	assert.Equal(t, orchestration.AccountDisabled, a.Status, "the account is out of use until the owner turns it on")
	assert.Equal(t, orchestration.OffAccountRefused, a.OffCode)
	assert.Equal(t, "https://forms.gle/appeal", a.AppealURL, "its appeal link is kept with it")
	assert.NotContains(t, a.OffReason, "forms.gle", "the link is never in the words kept")

	w.clock.advance(25 * time.Hour)
	w.answer(googleAnswers(http.StatusOK, ""))

	status, _, body = w.ask(t, "hi again")
	assert.NotEqual(t, http.StatusOK, status, body)
	assert.Equal(t, 1, w.calls(), "a day later the suspended account is still not used")
}

// Scenario (issue #1841, review of PR #1862, TestReviewGoogleHelpLinkReachesTheVerificationRecord): Google asks for
// an account to be verified with a VALIDATION_REQUIRED reason and the link in a google.rpc.Help detail, OmniRoute's
// fixture (tests/unit/antigravity-verification-url.test.ts:38). The account's verification mark keeps that link for
// the owner's Verify button. On the reviewed head the gateway read the link but marked the account without it.
func TestReviewGoogleHelpLinkReachesTheVerificationRecord(t *testing.T) {
	t.Parallel()

	const link = "https://accounts.google.com/signin/continue?sarp=1&continue=https://x.example"

	w := newAntigravityWorld(t, "first")
	w.answer(googleAnswers(http.StatusForbidden, `{"error":{"code":403,"message":"Forbidden","details":[`+
		`{"reason":"VALIDATION_REQUIRED"},`+
		`{"@type":"type.googleapis.com/google.rpc.Help","links":[{"url":"`+link+`"}]}]}}`))

	status, _, body := w.ask(t, "hi")
	require.NotEqual(t, http.StatusOK, status, body)

	a := w.account(t, w.accounts[0])
	require.NotNil(t, a.Verification, "the account is marked to verify")
	assert.Equal(t, link, a.Verification.URL)
}

type fakeAgyNodes struct {
	mu     sync.Mutex
	nodes  []string
	script func(req nodeproto.AgyRequest) []nodeproto.AgyEvent
	calls  int
}

func (n *fakeAgyNodes) Mode(context.Context, string) (string, error) {
	return modelgateway.AntigravityAgy, nil
}

func (n *fakeAgyNodes) Nodes(context.Context) ([]string, error) { return n.nodes, nil }

func (n *fakeAgyNodes) Open(context.Context, string) (modelgateway.AgyStream, error) {
	return &fakeAgyStream{nodes: n}, nil
}

func (n *fakeAgyNodes) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.calls
}

func (n *fakeAgyNodes) setScript(fn func(req nodeproto.AgyRequest) []nodeproto.AgyEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.script = fn
}

type fakeAgyStream struct {
	nodes  *fakeAgyNodes
	events []nodeproto.AgyEvent
	read   int
}

func (s *fakeAgyStream) Send(_ context.Context, req nodeproto.AgyRequest) error {
	s.nodes.mu.Lock()
	s.nodes.calls++
	fn := s.nodes.script
	s.nodes.mu.Unlock()

	s.events = fn(req)

	return nil
}

func (s *fakeAgyStream) Next(context.Context) (nodeproto.AgyEvent, error) {
	if s.read >= len(s.events) {
		return nodeproto.AgyEvent{}, io.EOF
	}

	s.read++

	return s.events[s.read-1], nil
}

func (s *fakeAgyStream) Close() {}

// Scenario (issue #2009, review of PR #2010): in agy mode, an account that fails a due verification retry must claim
// the retry slot through CheckVerification (#822), advancing failures to 2 and next_try_at by 1 hour so immediate
// requests skip it instead of calling the node again. A later successful retry clears the mark.
func TestReviewAgyVerificationAdvancesRetryWindow(t *testing.T) {
	t.Parallel()

	verifyNotice := []nodeproto.AgyEvent{{
		Kind:  nodeproto.AgyFailed,
		Error: &nodeproto.AgyError{Kind: nodeproto.AgyErrVerification, Message: "agy: ⚠ Verification Required"},
	}}
	nodes := &fakeAgyNodes{
		nodes:  []string{"nod_a"},
		script: func(nodeproto.AgyRequest) []nodeproto.AgyEvent { return verifyNotice },
	}
	w := newAntigravityWorldWithAgy(t, nodes, "first")
	t0 := w.clock.Now()

	// 1. Initial verification refusal marks the account with failures=1 and next_try_at = t0 + 10m.
	status, _, body := w.ask(t, "first try")
	require.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.Equal(t, 1, nodes.count())

	a := w.account(t, w.accounts[0])
	require.NotNil(t, a.Verification)
	assert.Equal(t, 1, a.Verification.Failures)
	assert.Equal(t, t0.Add(10*time.Minute), a.Verification.RetryAt)

	// 2. Before 10m elapses, the account is skipped and the node is not called.
	w.clock.advance(5 * time.Minute)
	status, _, body = w.ask(t, "while resting")
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, 1, nodes.count(), "resting account must not contact the node")

	// 3. At t0 + 10m, the due retry claims the slot (failures=2, next_try_at = t0 + 1h10m) before calling the node.
	w.clock.advance(5 * time.Minute)
	status, _, body = w.ask(t, "due retry")
	require.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.Equal(t, 2, nodes.count())

	a = w.account(t, w.accounts[0])
	require.NotNil(t, a.Verification)
	assert.Equal(t, 2, a.Verification.Failures, "failed due retry must advance failures")
	assert.Equal(t, t0.Add(70*time.Minute), a.Verification.RetryAt, "failed due retry must advance next_try_at by 1h")

	// 4. Immediately after the failed retry, another request must skip the account instead of calling the node a third time.
	status, _, body = w.ask(t, "right after failed retry")
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Equal(t, 2, nodes.count(), "account resting for 1h must not call the node again immediately")

	// 5. After the 1h wait, a successful turn clears the verification mark.
	w.clock.advance(time.Hour)
	nodes.setScript(func(nodeproto.AgyRequest) []nodeproto.AgyEvent {
		return []nodeproto.AgyEvent{{Kind: nodeproto.AgyText, Text: "ok"}, {Kind: nodeproto.AgyDone}}
	})

	status, _, body = w.ask(t, "after verification")
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 3, nodes.count())

	a = w.account(t, w.accounts[0])
	assert.Nil(t, a.Verification, "successful turn clears the verification mark")
}
