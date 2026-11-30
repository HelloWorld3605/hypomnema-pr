package modelgateway_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

const askPrimary = `{"model":"primary","messages":[]}`

func botTransportGateway(
	t *testing.T, primary string, backups []string, providers ...*httptest.Server,
) (chatGateway, string) {
	t.Helper()

	var names []string
	g := newChatGateway(t, modelgateway.Config{
		Subscriptions: &accounts{none: true},
		ChatFallbacks: func(context.Context, string, string) ([]string, error) {
			return names, nil
		},
	}, providers...)
	_, err := g.svc.ApplyModel(t.Context(), primary)
	require.NoError(t, err)
	for _, source := range backups {
		model, err := g.svc.ApplyModel(t.Context(), source)
		require.NoError(t, err)
		names = append(names, model.Name)
	}

	g.chat(t, "chat_bot", "")
	_, key, err := g.svc.AddChatKey(t.Context(), "chat_bot", "", "primary")
	require.NoError(t, err)
	return g, key
}

const (
	primaryTarget = "name: primary\ntargets: [{provider: p1, model: up-1}]\n"
	backupTarget  = "name: backup\ntargets: [{provider: p2, model: up-2}]\n"
	lastTarget    = "name: last\ntargets: [{provider: p3, model: up-3}]\n"
)

func TestBotFallsBackAfterConnectionRefused(t *testing.T) {
	gone, _ := provider(t, plain(http.StatusOK, answer))
	backup, reached := provider(t, plain(http.StatusOK, answer))
	g, key := botTransportGateway(t, primaryTarget, []string{backupTarget}, gone, backup)
	gone.Close()

	status, _, body := g.call(t, key, askPrimary)
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, answer, body)
	assert.Equal(t, 1, reached.calls())

	usage := g.lastUsage(t)
	assert.Equal(t, "backup", usage.Model)
	assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
	assert.Equal(t, 2, usage.Attempts)
	assert.Empty(t, usage.Error)

	_, workerKey, err := g.svc.AddKey(t.Context(), "worker", []string{"primary"}, nil)
	require.NoError(t, err)
	status, _, body = g.call(t, workerKey, askPrimary)
	assert.Equal(t, http.StatusBadGateway, status, body)
	assert.Equal(t, 1, reached.calls(), "a worker key has no Bot fallback")
	assert.Equal(t, 1, g.lastUsage(t).Attempts)
}

func TestBotFallsBackAfterResponseHeaderTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Both models share the fake server. Only primary withholds its headers.
		release := make(chan struct{})
		defer close(release)
		upstream, network := pipeProvider(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.Header.Get("Authorization"), "vault:p1") {
				<-release
				return
			}
			plain(http.StatusOK, answer)(w, r)
		})
		g, key := botTransportGateway(t, primaryTarget, []string{backupTarget}, upstream, upstream)
		g.server.DialProviders(t, network.dial)

		status, _, body := g.call(t, key, askPrimary)
		require.Equal(t, http.StatusOK, status, body)
		assert.JSONEq(t, answer, body)
		usage := g.lastUsage(t)
		assert.Equal(t, "backup", usage.Model)
		assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
		assert.Equal(t, 2, usage.Attempts)
	})
}

func TestBotTriesRemainingTargetsBeforeChangingModel(t *testing.T) {
	gone, _ := provider(t, plain(http.StatusOK, answer))
	healthy, reached := provider(t, plain(http.StatusOK, answer))
	backup, unused := provider(t, plain(http.StatusOK, answer))
	g, key := botTransportGateway(t,
		"name: primary\ntargets: [{provider: p1, model: up-1}, {provider: p2, model: up-2}]\n",
		[]string{"name: backup\ntargets: [{provider: p3, model: up-3}]\n"}, gone, healthy, backup)
	gone.Close()

	status, _, body := g.call(t, key, askPrimary)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, reached.calls())
	assert.Zero(t, unused.calls())
	usage := g.lastUsage(t)
	assert.Equal(t, "primary", usage.Model)
	assert.Equal(t, "p2", usage.Provider)
	assert.Equal(t, 2, usage.Attempts)
}

func TestBotDoesNotChangeModelAfterClientCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	release := make(chan struct{})
	defer close(release)
	primary, reached := provider(t, func(http.ResponseWriter, *http.Request) {
		cancel()
		<-release
	})
	backup, unused := provider(t, plain(http.StatusOK, answer))
	g, key := botTransportGateway(t, primaryTarget, []string{backupTarget}, primary, backup)

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(askPrimary))
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)

	assert.Equal(t, 1, reached.calls())
	assert.Zero(t, unused.calls())
	assert.Empty(t, rec.Body.String())
	usage := g.lastUsage(t)
	assert.Equal(t, modelgateway.OutcomeClientGone, usage.Outcome)
	assert.Equal(t, 1, usage.Attempts)
}

func TestBotDoesNotChangeModelForTerminalFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		outcome modelgateway.Outcome
	}{
		{"bad provider configuration", http.StatusBadGateway, "upstream_unavailable", modelgateway.OutcomeTransportError},
		{"client error", http.StatusBadRequest, "invalid messages", modelgateway.OutcomeUpstreamError},
		{"content refusal", http.StatusServiceUnavailable, "cyber_policy", modelgateway.OutcomeUpstreamError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// "http:///v1" passes the provider's URL-prefix validation but has no host.
			primary := &httptest.Server{URL: "http://"}
			if tc.status != http.StatusBadGateway {
				primary, _ = provider(t, plain(tc.status, `{"error":{"code":"`+tc.body+`"}}`))
			}
			backup, unused := provider(t, plain(http.StatusOK, answer))
			g, key := botTransportGateway(t, primaryTarget, []string{backupTarget}, primary, backup)

			status, _, body := g.call(t, key, askPrimary)
			assert.Equal(t, tc.status, status, body)
			assert.Contains(t, body, tc.body)
			assert.Zero(t, unused.calls())
			usage := g.lastUsage(t)
			assert.Equal(t, tc.outcome, usage.Outcome)
			assert.Equal(t, 1, usage.Attempts)
		})
	}
}

func TestBotKeepsLastErrorWhenFallbacksFail(t *testing.T) {
	gone, _ := provider(t, plain(http.StatusOK, answer))
	backup, first := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"first overload"}}`))
	const lastError = `{"error":{"message":"last overload"}}`
	last, second := provider(t, plain(http.StatusServiceUnavailable, lastError))
	g, key := botTransportGateway(t, primaryTarget, []string{backupTarget, lastTarget}, gone, backup, last)
	gone.Close()

	status, _, body := g.call(t, key, askPrimary)
	assert.Equal(t, http.StatusServiceUnavailable, status, body)
	assert.JSONEq(t, lastError, body)
	assert.Equal(t, 1, first.calls())
	assert.Equal(t, 1, second.calls())
	usage := g.lastUsage(t)
	assert.Equal(t, 3, usage.Attempts)
	assert.Equal(t, "last", usage.Model)
	assert.Equal(t, modelgateway.OutcomeUpstreamError, usage.Outcome)
	assert.Equal(t, "last overload", usage.Error)
}

func TestBotKeepsLastTransportErrorWhenTheRemainingModelHasNoAccount(t *testing.T) {
	primary, first := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"first overload"}}`))
	gone, _ := provider(t, plain(http.StatusOK, answer))
	g, key := botTransportGateway(t, primaryTarget, []string{backupTarget,
		"name: last\ntargets: [{provider: codex-subscription, model: gpt-6.1-sol}]\n"}, primary, gone)
	gone.Close()

	status, _, body := g.call(t, key, askPrimary)
	assert.Equal(t, http.StatusBadGateway, status, body)
	assert.Contains(t, body, "connection refused")
	assert.Equal(t, 1, first.calls())
	usage := g.lastUsage(t)
	assert.Equal(t, 3, usage.Attempts)
	assert.Equal(t, "backup", usage.Model)
	assert.Equal(t, "p2", usage.Provider)
	assert.Equal(t, modelgateway.OutcomeTransportError, usage.Outcome)
	assert.Contains(t, usage.Error, "connection refused")
}

func TestBotDoesNotChangeModelAfterFirstStreamText(t *testing.T) {
	primary, reached := provider(t, stream(frame(chunkText)))
	backup, unused := provider(t, plain(http.StatusOK, answer))
	g, key := botTransportGateway(t, primaryTarget, []string{backupTarget}, primary, backup)

	status, _, body := g.call(t, key, `{"model":"primary","stream":true,"messages":[]}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, frame(chunkText))
	assert.NotContains(t, body, "[DONE]")
	assert.Equal(t, 1, reached.calls())
	assert.Zero(t, unused.calls())
	usage := g.lastUsage(t)
	assert.Equal(t, 1, usage.Attempts)
	assert.Equal(t, modelgateway.OutcomeTruncated, usage.Outcome)
}
