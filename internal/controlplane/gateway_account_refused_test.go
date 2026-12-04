package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// A Claude account Anthropic refused for good (issue #1763), through the real refresh, vault and store: Anthropic's
// answers are fakes over HTTP, sanitized from what the references read.
//
// Claude Code 2.1.322 reads a refresh refused with a dead grant (its sY, at byte 286687903 of the bundled claude.exe)
// only as a 400 or 401 whose OAuth error is invalid_grant and that is not an account on hold (its jqn: error
// invalid_grant or access_denied with error_description account_on_hold); that is its "known_dead_refresh_token". An
// invalid_scope (a0s) is retried with other scopes, an account on hold (hCo) is told apart, and anything else is
// "refresh_failed" (the refresh outcome at byte 286952983).
const (
	revokedAnswer = `{"type":"error","error":{"type":"authentication_error",` +
		`"message":"OAuth access token has been revoked."},"request_id":"req_fake"}`
	invalidBearerAnswer = `{"type":"error","error":{"type":"authentication_error",` +
		`"message":"Invalid bearer token"},"request_id":"req_fake"}`
	deadGrant = `{"error":"invalid_grant","error_description":"Refresh token not found or invalid"}`
	onHold    = `{"error":"invalid_grant","error_description":"account_on_hold",` +
		`"error_uri":"https://claude.ai/restricted"}`
	badScope  = `{"error":"invalid_scope","error_description":"The requested scope is invalid"}`
	renewed   = `{"access_token":"renewed","refresh_token":"renewal-2","expires_in":3600}`
	countedOK = `{"input_tokens":42}`
)

// refusedWorld is one Claude account behind the gateway, with Anthropic's messages and token endpoints faked.
type refusedWorld struct {
	subs    *subscription.Service
	secrets *vault.Service
	account orchestration.Account
	mux     *http.ServeMux
	key     string
	logs    *lockedBuffer
	// refreshes counts the calls to the token endpoint.
	refreshes atomic.Int32
}

// newRefusedWorld adds one Claude account, a token set (or a setup token, when setup is set), and answers each call
// to /v1/messages with message(bearer, n) and each refresh with refresh's status and body.
func newRefusedWorld(
	t *testing.T, setup bool, message func(w *refusedWorld, bearer string, n int) (int, string),
	refreshStatus int, refreshBody string,
) *refusedWorld {
	t.Helper()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	logs := &lockedBuffer{}
	clock := platform.SystemClock{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var nextID atomic.Int64

	newID := func(prefix string) string { return fmt.Sprintf("%s_%03d", prefix, nextID.Add(1)) }
	orch := orchestration.New(db, clock, newID)
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)

	w := &refusedWorld{secrets: vault.New(db, clock, newID, keyring, nil), logs: logs}

	w.account, err = orch.SaveAccountLogin(ctx,
		orchestration.AccountLogin{Runtime: "claude", ExternalID: "org-fake", Label: "a@example.com"},
		func(string) string { return vault.Ref("claude-a") })
	require.NoError(t, err)

	secret := vault.NewSecret{
		Name: "claude-a", Kind: vault.KindOAuthTokenSet,
		Payload: vault.Payload{vault.KeyAccessToken: "first", vault.KeyRefreshToken: "renewal"},
	}
	if setup {
		secret.Kind, secret.Payload = vault.KindGeneric, vault.Payload{vault.KeyValue: "first"}
	}

	_, err = w.secrets.Create(ctx, secret)
	require.NoError(t, err)

	var calls atomic.Int32

	backend := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")

		if r.URL.Path == "/v1/oauth/token" {
			w.refreshes.Add(1)
			rw.WriteHeader(refreshStatus)
			_, _ = io.WriteString(rw, refreshBody)

			return
		}

		status, body := message(w, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), int(calls.Add(1)))
		rw.WriteHeader(status)
		_, _ = io.WriteString(rw, body)
	}))
	t.Cleanup(backend.Close)

	w.subs = subscription.New(orch, w.secrets, clock, logger,
		subscription.NewClaude(subscription.ClaudeOptions{TokenBase: backend.URL, ProfileBase: backend.URL}, clock))
	gateway := modelgateway.New(db, clock, newID, gatewayProviders(orch),
		func(context.Context, string) (string, error) { return "", nil })
	_, w.key, err = gateway.AddKey(ctx, "test", []string{"*"}, nil)
	require.NoError(t, err)

	w.mux = http.NewServeMux()
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: w.subs}, ClaudeBaseURL: backend.URL,
	}).Register(w.mux)

	return w
}

// count asks the gateway to count a message's tokens under the account, as Claude Code does.
func (w *refusedWorld) count(t *testing.T) int {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages/count_tokens",
		strings.NewReader(`{"model":"claude-subscription/claude-opus-5-5","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+w.key)
	req.Header.Set("X-Claude-Code-Session-Id", "a")

	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)

	return rec.Code
}

// off is the account as the store keeps it now.
func (w *refusedWorld) off(t *testing.T) subscription.Account {
	t.Helper()

	a, err := w.subs.Get(t.Context(), w.account.ID)
	require.NoError(t, err)

	return a
}

// logEvents returns every structured log record with the given event name.
func (w *refusedWorld) logEvents(t *testing.T, event string) []map[string]any {
	t.Helper()

	var matched []map[string]any

	for line := range strings.SplitSeq(strings.TrimSpace(w.logs.String()), "\n") {
		if line == "" {
			continue
		}

		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec), line)

		if rec["event"] == event {
			matched = append(matched, rec)
		}
	}

	return matched
}

// Scenario: Anthropic refuses a Claude account's token as revoked, and the gateway refreshes it through the real
// refresh. Only a refresh refused with a dead grant, or the fresh token refused as revoked too, takes the account off
// for good; a refresh refused for its scope, or for an account on hold, says nothing of a ban and the account stays in
// use, resting as before.
func TestARevokedClaudeTokenIsOffOnlyWhenItsGrantIsDead(t *testing.T) {
	t.Parallel()

	revokedFirst := func(_ *refusedWorld, bearer string, _ int) (int, string) {
		if bearer == "first" {
			return http.StatusUnauthorized, revokedAnswer
		}

		return http.StatusOK, countedOK
	}
	revokedAlways := func(*refusedWorld, string, int) (int, string) {
		return http.StatusUnauthorized, revokedAnswer
	}

	for _, tc := range []struct {
		name          string
		message       func(*refusedWorld, string, int) (int, string)
		status        int
		body          string
		off           bool
		wantRefreshes int32
	}{
		{"a dead grant", revokedFirst, http.StatusBadRequest, deadGrant, true, 1},
		{"a dead grant answered 401", revokedFirst, http.StatusUnauthorized, deadGrant, true, 1},
		{"the fresh token revoked too", revokedAlways, http.StatusOK, renewed, true, 1},
		{"an invalid scope", revokedFirst, http.StatusBadRequest, badScope, false, 1},
		{"an account on hold", revokedFirst, http.StatusBadRequest, onHold, false, 1},
		{"an account on hold answered 403", revokedFirst, http.StatusForbidden, onHold, false, 1},
		{"a refresh that works", revokedFirst, http.StatusOK, renewed, false, 1},
		{"the token endpoint fails", revokedFirst, http.StatusServiceUnavailable, `{"error":"server_error"}`, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newRefusedWorld(t, false, tc.message, tc.status, tc.body)
			w.count(t)

			assert.Equal(t, tc.wantRefreshes, w.refreshes.Load())

			a := w.off(t)
			events := w.logEvents(t, "modelgateway.account_off")

			if tc.off {
				assert.Equal(t, orchestration.AccountDisabled, a.Status)
				assert.Equal(t, orchestration.OffAccountRefused, a.OffCode)
				assert.Contains(t, a.OffReason, "OAuth access token has been revoked")
				assert.NotNil(t, a.OffAt)
				require.Len(t, events, 1)
				assert.Equal(t, "WARN", events[0]["level"])
				assert.Equal(t, w.account.ID, events[0]["account_id"])

				return
			}

			assert.Equal(t, orchestration.AccountActive, a.Status, "the account stays in use")
			assert.Empty(t, a.OffCode)
			assert.Nil(t, a.OffAt)
			assert.Empty(t, events)
		})
	}
}

// Scenario: the gateway refreshed a refused token and sends the request again under the fresh one; meanwhile the
// owner signs the account in again. Anthropic's late 401 is for the token set that is no longer the account's: the
// account stays in use, its new sign-in untouched.
func TestALate401DoesNotTakeOffAnAccountSignedInAgain(t *testing.T) {
	t.Parallel()

	w := newRefusedWorld(t, false, func(w *refusedWorld, bearer string, _ int) (int, string) {
		if bearer == "renewed" {
			// The owner signs in again while Anthropic answers the fresh token.
			_, err := w.secrets.RotateTokenSet(context.Background(), "claude-a", vault.Refreshed{
				Payload: vault.Payload{vault.KeyAccessToken: "signed-in-again", vault.KeyRefreshToken: "renewal-3"},
			})
			if err != nil {
				panic(err)
			}
		}

		return http.StatusUnauthorized, revokedAnswer
	}, http.StatusOK, renewed)

	w.count(t)

	opened, err := w.secrets.Open(t.Context(), "claude-a")
	require.NoError(t, err)
	assert.Equal(t, "signed-in-again", opened.Payload[vault.KeyAccessToken])
	assert.False(t, opened.LoginRequired)

	a := w.off(t)
	assert.Equal(t, orchestration.AccountActive, a.Status, "the new sign-in stays in use")
	assert.Empty(t, a.OffCode)
	assert.Nil(t, a.OffAt)
	assert.Empty(t, w.logEvents(t, "modelgateway.account_off"), "a late 401 that updates no rows logs no account_off")
}

// Scenario: a Claude account added with a setup token (`accounts add claude --token`), which cannot be refreshed.
// Anthropic refusing it as revoked takes it off for good, as sub2api errors a setup-token account on its 401
// (backend/internal/service/gateway_rotated_token_test.go:82); another 401 keeps it resting.
func TestARevokedSetupTokenIsOffForGood(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		answer string
		off    bool
	}{
		{"revoked", revokedAnswer, true},
		{"another 401", invalidBearerAnswer, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newRefusedWorld(t, true, func(*refusedWorld, string, int) (int, string) {
				return http.StatusUnauthorized, tc.answer
			}, http.StatusOK, renewed)

			// A revoked token taken off for good has no rest end, so Anthropic's 401 reaches the client; another 401
			// rests the only account, and the client gets the gateway's own 429 (issue #1794).
			want := http.StatusTooManyRequests
			if tc.off {
				want = http.StatusUnauthorized
			}

			assert.Equal(t, want, w.count(t))
			assert.Zero(t, w.refreshes.Load(), "a setup token is never refreshed")

			a := w.off(t)
			events := w.logEvents(t, "modelgateway.account_off")

			if tc.off {
				assert.Equal(t, orchestration.AccountDisabled, a.Status)
				assert.Equal(t, orchestration.OffAccountRefused, a.OffCode)
				assert.NotNil(t, a.OffAt)
				require.Len(t, events, 1)
				assert.Equal(t, "WARN", events[0]["level"])
				assert.Equal(t, w.account.ID, events[0]["account_id"])

				return
			}

			assert.Equal(t, orchestration.AccountActive, a.Status)
			assert.Empty(t, a.OffCode)
			assert.NotNil(t, a.CoolingUntil, "it rests as before")
			assert.Empty(t, events)
		})
	}
}
