package subscription_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #1826, owner's boundary): a Claude account's week is used
// up, its reset four days out. The gateway makes no call to Anthropic before
// that reset, whatever the request; at the reset the account is eligible and
// the call is made. A window that is absent blocks nothing.
func TestAWeeklyExhaustedClaudeAccountGetsNoModelCallBeforeItsReset(t *testing.T) {
	t.Parallel()

	w := newClaudeWorld(t)
	account, err := w.login()
	require.NoError(t, err)
	now := w.clock.Now()

	weekReset := now.Add(4 * 24 * time.Hour)
	w.subs.NoteAnswer("claude", account.ID, claudeWindows(now, 0.2, 2*time.Hour, 1, 4*24*time.Hour))

	var calls atomic.Int32

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)

	server, key := ownerGateway(t, w.clock, gatewaySubs{w.subs}, "claude-subscription", "claude-sonnet-5-5",
		modelgateway.Config{ClaudeBaseURL: backend.URL})

	status, _, body := askClaudeThrough(t, server, key)
	require.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Zero(t, calls.Load(), "no request is spent on an account whose week is used up")

	var answer struct {
		Error struct {
			ResetsAt int64 `json:"resets_at"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &answer))
	assert.Equal(t, weekReset.Unix(), answer.Error.ResetsAt, "the refusal names the weekly reset")

	w.clock.advance(4*24*time.Hour + time.Second)

	askClaudeThrough(t, server, key)
	assert.Equal(t, int32(1), calls.Load(), "at the weekly reset the account serves again")
}

// Scenario (issue #1826, owner's boundary): the same for a Codex account,
// whose weekly window resets in nineteen days. The search goes to the account
// the way chat does before the model list narrows it (Token), so its backend
// is the one no call may reach before the reset.
func TestAWeeklyExhaustedCodexAccountGetsNoModelCallBeforeItsReset(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	account := w.login()
	now := w.clock.Now()

	h := http.Header{}
	h.Set("X-Codex-Primary-Used-Percent", "42")
	h.Set("X-Codex-Primary-Window-Minutes", "300")
	h.Set("X-Codex-Primary-Reset-At", fmt.Sprint(now.Add(2*time.Hour).Unix()))
	h.Set("X-Codex-Secondary-Used-Percent", "100")
	h.Set("X-Codex-Secondary-Window-Minutes", "10080")
	h.Set("X-Codex-Secondary-Reset-At", fmt.Sprint(now.Add(19*24*time.Hour).Unix()))
	w.subs.NoteAnswer("codex", account.ID, h)

	var calls atomic.Int32

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(backend.Close)

	server, _ := ownerGateway(t, w.clock, gatewaySubs{w.subs}, "codex-subscription", "gpt-6.1-sol",
		modelgateway.Config{CodexBaseURL: backend.URL})

	_, _ = server.SubscriptionSearch().Search(t.Context(), websearch.ProviderCodex, "query", 1)
	assert.Zero(t, calls.Load(), "no request is spent on an account whose week is used up")

	w.clock.advance(19*24*time.Hour + time.Second)

	_, _ = server.SubscriptionSearch().Search(t.Context(), websearch.ProviderCodex, "query", 1)
	assert.Equal(t, int32(1), calls.Load(), "at the weekly reset the account serves again")
}

// ownerGateway is a gateway over the world's database that serves `sol` from a
// built-in subscription provider, with a key the tests call it by.
func ownerGateway(
	t *testing.T, clock platform.Clock, subs modelgateway.Subscriptions, provider, upstream string,
	cfg modelgateway.Config,
) (*modelgateway.Server, string) {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, clock, platform.NewID)

	entry, err := vault.GenerateKey("gateway")
	require.NoError(t, err)
	keyring, err := vault.ParseKeyring(entry, "gateway")
	require.NoError(t, err)

	keys := vault.New(db, clock, platform.NewID, keyring, nil)

	svc := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil },
	).WithKeyVault(keys)

	_, err = svc.ApplyModel(t.Context(), "name: sol\ntargets:\n  - {provider: "+provider+", model: "+upstream+"}\n")
	require.NoError(t, err)

	_, key, err := svc.AddKey(t.Context(), "pi", []string{"sol"}, nil)
	require.NoError(t, err)

	cfg.Subscriptions = subs

	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"), cfg)
	require.NotNil(t, server)

	return server, key
}

// askClaudeThrough sends a chat request for `sol` through the gateway.
func askClaudeThrough(t *testing.T, server *modelgateway.Server, key string) (int, http.Header, string) {
	t.Helper()

	mux := http.NewServeMux()
	server.Register(mux)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"sol","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+key)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	return rec.Code, rec.Header(), rec.Body.String()
}

// gatewaySubs gives a gateway the world's subscription service with the
// gateway's errors (the control plane's gatewayAccounts, unexported there).
type gatewaySubs struct{ subs *subscription.Service }

func (g gatewaySubs) Token(
	ctx context.Context, runtime, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	return gatewayToken(g.subs.Token(ctx, runtime, session, skip...))
}

func (g gatewaySubs) TokenFor(
	ctx context.Context, runtime, model, session string, skip ...string,
) (modelgateway.AccountToken, error) {
	return gatewayToken(g.subs.TokenFor(ctx, runtime, model, session, skip...))
}

func (g gatewaySubs) TokenAfterRefusal(
	ctx context.Context, refused modelgateway.AccountToken,
) (modelgateway.AccountToken, error) {
	return gatewayToken(g.subs.TokenAfterRefusal(ctx, subscription.Token{
		AccountID: refused.AccountID, ExternalID: refused.ExternalID, AccessToken: refused.AccessToken,
		Project: refused.Project, Plan: refused.Plan, Version: refused.Version,
	}))
}

func (g gatewaySubs) MarkTokenRefused(context.Context, modelgateway.AccountToken) error { return nil }

func (g gatewaySubs) CoolDown(
	ctx context.Context, runtime, accountID string, until time.Time, code modelgateway.CoolingCode, reason string,
) error {
	return g.subs.CoolDown(ctx, runtime, accountID, until, string(code), reason)
}

func (g gatewaySubs) FirstFree(
	ctx context.Context, runtime string, modelReset func(string) modelgateway.Rest,
) (modelgateway.Rest, error) {
	var perModel func(string) subscription.Rest
	if modelReset != nil {
		perModel = func(account string) subscription.Rest {
			rest := modelReset(account)

			return subscription.Rest{Until: rest.Until, Code: string(rest.Code), Reason: rest.Reason}
		}
	}

	rest, err := g.subs.FirstFree(ctx, runtime, perModel)

	return modelgateway.Rest{Until: rest.Until, Code: modelgateway.CoolingCode(rest.Code), Reason: rest.Reason}, err
}

func (g gatewaySubs) Quota(ctx context.Context, accountID string) (map[string]float64, error) {
	return g.subs.Quota(ctx, accountID)
}

func (g gatewaySubs) NoteQuota(accountID string, left float64) { g.subs.NoteQuota(accountID, left) }

func (g gatewaySubs) NoteAnswer(runtime, accountID string, h http.Header) {
	g.subs.NoteAnswer(runtime, accountID, h)
}

func gatewayToken(token subscription.Token, err error) (modelgateway.AccountToken, error) {
	var cooling *subscription.CoolingError
	if errors.As(err, &cooling) {
		return modelgateway.AccountToken{}, &modelgateway.CoolingError{
			Until: cooling.Until, Code: modelgateway.CoolingCode(cooling.Code), Reason: cooling.Reason,
			ListUnknown: cooling.ListUnknown,
		}
	}

	if err != nil {
		return modelgateway.AccountToken{}, err
	}

	return modelgateway.AccountToken{
		AccountID: token.AccountID, ExternalID: token.ExternalID, AccessToken: token.AccessToken,
		Project: token.Project, Plan: token.Plan, Version: token.Version,
	}, nil
}
