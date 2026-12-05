package modelgateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// freeGateway is a gateway serving the built-in OpenCode Free provider, as its migration seeds it, through a stand-in
// for the Bun relay, with a model `backup` of an OpenAI-compatible provider that a chat's Bot falls back to.
type freeGateway struct {
	chatGateway

	relay  *goBackend
	backup *seen
	bot    string
	orch   *orchestration.Service
	logs   *lockedLog
}

// lockedLog keeps what the gateway logs; a stream's goroutine may write while the test reads.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.String()
}

func newFreeGateway(t *testing.T, relay http.HandlerFunc, tune ...func(*modelgateway.Config)) freeGateway {
	t.Helper()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	seeded, err := orch.Profiles().GetProvider(ctx, "opencode-free")
	require.NoError(t, err, "the migration seeds the provider")
	assert.Equal(t, profilestore.ProviderOpenCodeFree, seeded.Kind)

	backupServer, backup := provider(t, plain(http.StatusOK, answer))
	_, err = orch.Profiles().ApplyProvider(ctx, "", fmt.Sprintf(
		"name: p1\nkind: openai_compatible\nbase_url: %s/v1\napi_key_ref: vault:p1\nmodels: [up-1]\n", backupServer.URL))
	require.NoError(t, err)

	svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).WithAllowPrivateProviders(true)

	_, err = svc.ApplyModel(ctx, "name: backup\ntargets: [{provider: p1, model: up-1}]\n")
	require.NoError(t, err)

	_, key, err := svc.AddKey(ctx, "pi", []string{modelgateway.AllModels}, nil)
	require.NoError(t, err)

	backend := newGoBackend(t, relay)

	logs := &lockedLog{}
	mux := http.NewServeMux()
	cfg := modelgateway.Config{
		OpenCodeFreeRelayURL: backend.URL,
		ChatFallbacks: func(context.Context, string, string) ([]string, error) {
			return []string{"backup"}, nil
		},
	}
	for _, f := range tune {
		f(&cfg)
	}

	modelgateway.NewServer(svc, platform.NewLogger(io.MultiWriter(t.Output(), logs), platform.LogConfig{}, "test"),
		cfg).Register(mux)

	g := freeGateway{
		chatGateway: chatGateway{db: db, svc: svc, mux: mux, key: key}, relay: backend, backup: backup, orch: orch,
		logs: logs,
	}
	g.chat(t, "chat_free", "")

	_, g.bot, err = svc.AddChatKey(ctx, "chat_free", "", "opencode-free/hy4-flash-free")
	require.NoError(t, err)

	return g
}

// freeAnswer is a free model's stream: some text, a call to the CLI's bash, which the gateway declared on its own,
// a tool_calls finish and the usage.
var freeAnswer = stream(
	"data: "+`{"id":"c1","model":"hy4-flash-free","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}`+"\n\n",
	"data: "+`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"b","type":"function",`+
		`"function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]}}]}`+"\n\n",
	"data: "+`{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n",
	"data: "+`{"id":"c1","choices":[],"usage":{"prompt_tokens":2400,"completion_tokens":3,"total_tokens":2403}}`+"\n\n",
	"data: [DONE]\n\n")

const askFree = `{"model":"opencode-free/hy4-flash-free","messages":[{"role":"user","content":"say ok"}],` +
	`"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]%s}`

// Scenario: issue #1706, decisions 1, 3, 4, 6 and 9. A client streams from a free model. The relay is sent the
// CLI's request on OpenCode's inference path: the public credential and the CLI's headers, the CLI's prompt first,
// the client's tool and then the CLI's; the client gets the text and a stop, never the call to the CLI's bash, and
// the request is recorded at cost 0.
func TestAFreeModelIsAskedThroughTheRelayAsTheCLIAsks(t *testing.T) {
	t.Parallel()

	g := newFreeGateway(t, freeAnswer)

	status, _, body := g.call(t, g.key, fmt.Sprintf(askFree, `,"stream":true`))
	require.Equal(t, http.StatusOK, status, body)

	assert.Equal(t, "/inference/v1/chat/completions", g.relay.lastPath(t))

	header, sentBody := g.relay.got.last(t)
	assert.Equal(t, "Bearer public", header.Get("Authorization"), "no account, no key")
	assert.Equal(t, "opencode/1.18.31", header.Get("User-Agent"))
	assert.Equal(t, "desktop", header.Get("X-Opencode-Client"))
	assert.Equal(t, "global", header.Get("X-Opencode-Project"))
	assert.Regexp(t, `^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`, header.Get("X-Opencode-Session"))
	assert.Regexp(t, `^msg_[0-9a-f]{12}[0-9A-Za-z]{14}$`, header.Get("X-Opencode-Request"))
	assert.Equal(t, "text/event-stream", header.Get("Accept"))
	assert.Empty(t, header.Get("X-Client-Header"), "the client's own headers are not passed on")

	var sent struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal([]byte(sentBody), &sent))
	assert.Equal(t, "hy4-flash-free", sent.Model)
	assert.True(t, sent.Stream)
	require.Len(t, sent.Messages, 2)
	assert.True(t, strings.HasPrefix(sent.Messages[0].Content, "You are opencode, an interactive CLI tool"))
	require.NotEmpty(t, sent.Tools)
	assert.Equal(t, "lookup", sent.Tools[0].Function.Name, "the client's tool first")
	assert.Len(t, sent.Tools, 12, "and the CLI's eleven after it")

	assert.Contains(t, body, `"content":"ok"`)
	assert.NotContains(t, body, "bash", "the call to a tool the client never declared is not passed on")
	assert.Contains(t, body, `"finish_reason":"stop"`)
	assert.Contains(t, body, "data: [DONE]")

	usage := g.lastUsage(t)
	assert.Equal(t, "opencode-free", usage.Provider)
	assert.Equal(t, "hy4-flash-free", usage.UpstreamModel)
	assert.Equal(t, modelgateway.OutcomeOK, usage.Outcome)
	assert.Equal(t, int64(2400), usage.Tokens.Prompt)
	require.NotNil(t, usage.CostMicros, "a free model is priced, at nothing")
	assert.Equal(t, int64(0), *usage.CostMicros)
}

// Scenario: issue #1706, decision 7. A client that asked for JSON gets JSON, rebuilt from the stream the free tier
// answers only with.
func TestAFreeModelAnswersJSONToAClientThatAskedForIt(t *testing.T) {
	t.Parallel()

	g := newFreeGateway(t, freeAnswer)

	status, header, body := g.call(t, g.key, fmt.Sprintf(askFree, ""))
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, "application/json", header.Get("Content-Type"))

	var completion struct {
		Object  string `json:"object"`
		Choices []struct {
			Message struct {
				Content   string            `json:"content"`
				ToolCalls []json.RawMessage `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &completion), body)
	assert.Equal(t, "chat.completion", completion.Object)
	require.Len(t, completion.Choices, 1)
	assert.Equal(t, "ok", completion.Choices[0].Message.Content)
	assert.Empty(t, completion.Choices[0].Message.ToolCalls)
	assert.Equal(t, "stop", completion.Choices[0].FinishReason)
	assert.Equal(t, 2403, completion.Usage.TotalTokens)

	_, sentBody := g.relay.got.last(t)
	assert.Contains(t, sentBody, `"stream":true`, "the free tier is asked for a stream all the same")
}

// Scenario: issue #1706, decision 8. The free tier refuses a Bot's free model, a 429 FreeUsageLimitError or a 403
// FreeTierError: the Bot's fallback serves the request, the record says why it moved on, and the free model rests,
// so the next request goes to the fallback without asking the free tier again; the same shape is never sent twice.
func TestARefusedFreeModelRestsAndTheBotFallsBack(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		status int
		body   string
		code   modelgateway.CoolingCode
	}{
		"FreeUsageLimitError": {
			http.StatusTooManyRequests,
			`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Free models work in OpenCode"}}`,
			modelgateway.CoolingUsageLimit,
		},
		"FreeTierError": {
			http.StatusForbidden,
			`{"type":"error","error":{"type":"FreeTierError","message":"Free tier is for OpenCode"}}`,
			modelgateway.CoolingAuth,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := newFreeGateway(t, plain(c.status, c.body))

			g.chat(t, "chat_free_2", "")
			_, bot2, err := g.svc.AddChatKey(t.Context(), "chat_free_2", "", "opencode-free/hy4-flash-free")
			require.NoError(t, err)

			for i, key := range []string{g.bot, bot2} {
				status, _, body := g.call(t, key, `{"model":"opencode-free/hy4-flash-free","messages":[]}`)
				require.Equal(t, http.StatusOK, status, "request %d: %s", i+1, body)
				assert.JSONEq(t, answer, body, "the fallback's answer")

				usage := g.lastUsage(t)
				assert.Equal(t, "backup", usage.Model)
				assert.Equal(t, c.code, usage.CoolingCode, "request %d moved on for the refusal", i+1)
			}

			assert.Equal(t, 1, g.relay.got.calls(), "the resting model is not asked again")
			assert.Equal(t, 2, g.backup.calls())
			assert.NotZero(t, g.modelCooling(t, "opencode-free/hy4-flash-free"), "placement is told it waits")
		})
	}
}

// Scenario: issue #1706, decision 8. A refusal that is not the free tier's, such as a 500, rests nothing: the next
// request asks the free tier again.
func TestAnotherFreeModelFailureRestsNothing(t *testing.T) {
	t.Parallel()

	g := newFreeGateway(t, plain(http.StatusInternalServerError, `{"error":{"message":"boom"}}`))

	g.chat(t, "chat_free_2", "")
	_, bot2, err := g.svc.AddChatKey(t.Context(), "chat_free_2", "", "opencode-free/hy4-flash-free")
	require.NoError(t, err)

	for _, key := range []string{g.bot, bot2} {
		status, _, _ := g.call(t, key, `{"model":"opencode-free/hy4-flash-free","messages":[]}`)
		require.Equal(t, http.StatusOK, status, "the Bot falls back after a 5xx")
	}

	assert.Equal(t, 2, g.relay.got.calls())
}

// Scenario: issue #1706, decision 2. A model the provider's list does not name is not served: the free tier is never
// asked for it.
func TestAFreeModelNotInTheListIsRefused(t *testing.T) {
	t.Parallel()

	g := newFreeGateway(t, freeAnswer)

	status, _, body := g.call(t, g.key, `{"model":"opencode-free/jev-1.13-free","messages":[]}`)
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Contains(t, body, "model_not_found")
	assert.Zero(t, g.relay.got.calls())
}

// Scenario: issue #1706, decision 2 (review of PR #1711, finding 2). The owner made gateway names for a free model,
// one with only that target and one with a backup after it, and the hourly reading then took the model off the
// list. A call to either never reaches the free tier: the first is refused as a model no list serves, the second is
// served by its backup.
func TestAGatewayNameForAFreeModelOffTheListIsRefused(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	g := newFreeGateway(t, freeAnswer)

	for _, source := range []string{
		"name: fast\ntargets: [{provider: opencode-free, model: hy4-flash-free}]\n",
		"name: fast-or-backup\ntargets: [{provider: opencode-free, model: hy4-flash-free}, {provider: p1, model: up-1}]\n",
	} {
		_, err := g.svc.ApplyModel(ctx, source)
		require.NoError(t, err)
	}

	removed, err := g.orch.Profiles().RemoveProviderModel(ctx, "opencode-free", "hy4-flash-free")
	require.NoError(t, err)
	require.True(t, removed)

	status, _, body := g.call(t, g.key, `{"model":"fast","messages":[]}`)
	assert.Equal(t, http.StatusNotFound, status, body)
	assert.Contains(t, body, "model_not_served")

	status, _, body = g.call(t, g.key, `{"model":"fast-or-backup","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, answer, body, "the backup serves it")

	assert.Zero(t, g.relay.got.calls(), "the free tier is never asked for a model off the list")
}

// Scenario: issue #1706, decision 3 (review of PR #1711, finding 3). Free models are served on chat completions only:
// a Messages or Responses request for one is refused and never reaches the free tier.
func TestFreeModelsAreServedOnChatCompletionsOnly(t *testing.T) {
	t.Parallel()

	g := newFreeGateway(t, freeAnswer)

	status, _, body := g.send(t, "/v1/messages",
		`{"model":"opencode-free/hy4-flash-free","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		claudeCodeHeaders(g.key)...)
	assert.Equal(t, http.StatusBadRequest, status, body)
	assert.Contains(t, body, "/v1/chat/completions")

	status, _, body = g.send(t, "/v1/responses", `{"model":"opencode-free/hy4-flash-free","input":"hi"}`,
		"Authorization", "Bearer "+g.key)
	assert.Equal(t, http.StatusBadRequest, status, body)

	assert.Zero(t, g.relay.got.calls())

	// Refused before any target was tried, so nothing is recorded (review round 2 of PR #1711): no usage row, and
	// none that the table refuses (attempts > 0).
	rows, err := g.svc.ListUsage(t.Context(), 10)
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.NotContains(t, g.logs.String(), "modelgateway.usage_failed")
}

// Scenario: review of PR #1711 (the relay's options). The relay takes an upstream proxy and a token from its caller's
// headers; the gateway never sends either, whatever its client sent, so the relay's loopback, direct path is the
// only one it is used on.
func TestTheGatewaySendsTheRelayNoControlHeader(t *testing.T) {
	t.Parallel()

	g := newFreeGateway(t, freeAnswer)

	status, _, body := g.send(t, "/v1/chat/completions",
		`{"model":"opencode-free/hy4-flash-free","messages":[{"role":"user","content":"hi"}]}`,
		"Authorization", "Bearer "+g.key,
		"X-Opencode-Relay-Proxy", "http://proxy.example:3128", "X-Opencode-Relay-Auth", "client-token")
	require.Equal(t, http.StatusOK, status, body)

	header, _ := g.relay.got.last(t)
	assert.Empty(t, header.Get("X-Opencode-Relay-Proxy"))
	assert.Empty(t, header.Get("X-Opencode-Relay-Auth"))
	assert.Equal(t, "Bearer public", header.Get("Authorization"), "the client's gateway key is not passed on either")
}
