package modelgateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder/qodertest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// qoderAccounts are the test's accounts, each a Qoder PAT.
type qoderAccounts struct {
	*accounts

	pat     string
	refused []string
}

func (a *qoderAccounts) Token(ctx context.Context, runtime, session string, skip ...string) (
	modelgateway.AccountToken, error,
) {
	a.mu.Lock()
	refused := slices.Clone(a.refused)
	a.mu.Unlock()

	token, err := a.accounts.Token(ctx, runtime, session, append(slices.Clone(skip), refused...)...)
	token.AccessToken = a.pat

	return token, err
}

func (a *qoderAccounts) FirstFree(
	ctx context.Context, _ string, modelReset func(string) modelgateway.Rest,
) (modelgateway.Rest, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	ids := a.ids
	if len(ids) == 0 {
		ids = []string{"acc_1"}
	}
	var first modelgateway.Rest
	for _, id := range ids {
		if slices.Contains(a.refused, id) {
			continue
		}
		rest := modelgateway.Rest{Until: a.cooled[id], Code: a.codes[id], Reason: a.reasons[id]}
		if modelReset != nil && modelReset(id).Until.After(rest.Until) {
			rest = modelReset(id)
		}
		if !rest.Until.After(time.Now()) || a.keepCooling || a.none {
			return modelgateway.Rest{}, nil
		}
		if first.Until.IsZero() || rest.Until.Before(first.Until) {
			first = rest
		}
	}
	return first, nil
}

func (a *qoderAccounts) MarkTokenRefused(_ context.Context, token modelgateway.AccountToken) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.refused = append(a.refused, token.AccountID)

	return nil
}

// qoderGateway is a gateway serving the built-in Qoder provider, seeded by its migration, under subs, against the
// stand-in; logs holds what it logged, from debug up.
type qoderGateway struct {
	chatGateway

	orch *orchestration.Service
	logs *bytes.Buffer
}

func newQoderGateway(t *testing.T, stand *qodertest.Server, subs modelgateway.Subscriptions) qoderGateway {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	seeded, err := orch.Profiles().GetProvider(t.Context(), "qoder")
	require.NoError(t, err, "the migration seeds the provider")
	assert.Equal(t, profilestore.ProviderQoder, seeded.Kind)

	info := func(p profilestore.Provider) modelgateway.ProviderInfo {
		return modelgateway.ProviderInfo{Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, Models: p.Models}
	}

	svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return info(p), nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).
		WithProviderList(func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
			providers, err := orch.Profiles().ListProviders(ctx)
			if err != nil {
				return nil, err
			}

			out := make([]modelgateway.ProviderInfo, 0, len(providers))
			for _, p := range providers {
				out = append(out, info(p))
			}

			return out, nil
		})

	_, key, err := svc.AddKey(t.Context(), "pi", []string{modelgateway.AllModels}, nil)
	require.NoError(t, err)

	logs := &bytes.Buffer{}
	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(logs, platform.LogConfig{Level: slog.LevelDebug}, "test"),
		modelgateway.Config{Subscriptions: subs, Qoder: stand.Endpoints()})
	server.Register(mux)

	return qoderGateway{
		chatGateway: chatGateway{db: db, svc: svc, server: server, mux: mux, key: key}, orch: orch, logs: logs,
	}
}

func (g qoderGateway) models(t *testing.T) []string {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+g.key)

	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}

	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))

	var names []string

	for _, m := range list.Data {
		if strings.HasPrefix(m.ID, "qoder/") {
			names = append(names, m.ID)
		}
	}

	return names
}

const askQoder = `{"model":"qoder/qmodel_latest","stream":%t,` +
	`"messages":[{"role":"system","content":"Use the tools."},{"role":"user","content":"Weather in Hanoi?"}],` +
	`"tools":[{"type":"function","function":{"name":"get_weather","description":"Weather of a city",` +
	`"parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]}`

// Scenario: issue #1736, end to end against a stand-in for Qoder. The provider lists 9router-go's rows until the
// account's own list is read; then, as the hourly refresh makes it, the gateway lists the account's models with
// Sonus and Cantus. A chat with a tool, streamed, is answered with the tool call in OpenAI's chunks; the stand-in got
// it signed and encoded, the PAT exchanged once, the tool and the hoisted system prompt in Qoder's payload. The tool's
// result is sent back the next turn, the call and the result as the client wrote them. The same chat not streamed is
// one completion with the call. Neither the PAT nor the job token is ever logged or answered.
func TestQoderListsModelsAndAnswersAChatWithAToolCall(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.Answer = qodertest.ToolCall("call_w1", "get_weather", `{"city":"Hanoi"}`)
	subs := &qoderAccounts{accounts: &accounts{}, pat: stand.PAT}
	g := newQoderGateway(t, stand, subs)

	assert.Contains(t, g.models(t), "qoder/ultimate", "9router-go's rows before the account's own list is read")

	vendor := subscription.NewQoder(stand.Endpoints(), platform.SystemClock{})

	served, err := vendor.Models(t.Context(), subscription.Token{AccessToken: stand.PAT})
	require.NoError(t, err)

	names := make([]string, 0, len(served))
	for _, m := range served {
		names = append(names, m.Name)
	}

	_, _, err = g.orch.Profiles().SetProviderModels(t.Context(), "qoder", names)
	require.NoError(t, err)
	assert.Equal(t, []string{"qoder/cmodel", "qoder/dfmodel", "qoder/qmodel_latest", "qoder/smodel"}, g.models(t))

	status, _, body := g.call(t, g.key, fmt.Sprintf(askQoder, true))
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"tool_calls"`)
	assert.Contains(t, body, `"finish_reason":"tool_calls"`)
	assert.Contains(t, body, `"name":"get_weather"`)
	assert.Contains(t, body, `"model":"qoder/qmodel_latest"`)
	assert.True(t, strings.HasSuffix(strings.TrimSpace(body), "data: [DONE]"))

	chats := stand.Chats()
	require.Len(t, chats, 1)
	assert.Equal(t, "Use the tools.", chats[0]["system"])
	assert.Contains(t, fmt.Sprint(chats[0]["tools"]), "get_weather")

	usage := g.lastUsage(t)
	assert.Equal(t, int64(21), usage.Tokens.Prompt)
	assert.Equal(t, int64(5), usage.Tokens.Completion)

	stand.Answer = qodertest.Text("31C and humid.")
	back := `{"model":"qoder/qmodel_latest","messages":[{"role":"user","content":"Weather in Hanoi?"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_w1","type":"function",` +
		`"function":{"name":"get_weather","arguments":"{\"city\":\"Hanoi\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_w1","content":"31C, humid"}]}`

	status, _, body = g.call(t, g.key, back)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "31C and humid.")

	chats = stand.Chats()
	require.Len(t, chats, 2)

	messages, err := json.Marshal(chats[1]["messages"])
	require.NoError(t, err)
	assert.JSONEq(t, `[{"role":"user","content":"Weather in Hanoi?"},`+
		`{"role":"assistant","content":"","tool_calls":[{"id":"call_w1","type":"function",`+
		`"function":{"name":"get_weather","arguments":"{\"city\":\"Hanoi\"}"}}]},`+
		`{"role":"tool","tool_call_id":"call_w1","content":"31C, humid"}]`, string(messages))

	stand.Answer = qodertest.ToolCall("call_w2", "get_weather", `{"city":"Hue"}`)
	status, _, body = g.call(t, g.key, fmt.Sprintf(askQoder, false))
	require.Equal(t, http.StatusOK, status, body)

	var completion struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}

	require.NoError(t, json.Unmarshal([]byte(body), &completion))
	require.Len(t, completion.Choices, 1)
	assert.Equal(t, "tool_calls", completion.Choices[0].FinishReason)
	require.Len(t, completion.Choices[0].Message.ToolCalls, 1)
	assert.Equal(t, "call_w2", completion.Choices[0].Message.ToolCalls[0].ID)
	assert.JSONEq(t, `{"city":"Hue"}`, completion.Choices[0].Message.ToolCalls[0].Function.Arguments)

	assert.Equal(t, 2, stand.Count(qodertest.Exchange), "one exchange for the list, one kept for the three chats")
	assert.NotContains(t, g.logs.String(), stand.PAT)
	assert.NotContains(t, g.logs.String(), stand.JobToken)
	assert.NotContains(t, body, stand.PAT)
}

// Scenario: Qoder queues qmodel_latest on the first account (10605, in a 200 envelope). That is not an auth failure:
// no account rests; the model rests on that account for Qoder's wait, and the second account answers. The next
// request skips the first account for that model, without asking Qoder.
func TestAQueuedModelRestsOnItsAccountAndTheNextServes(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.Answers = []string{qodertest.Queued(30), qodertest.Text("pong"), qodertest.Text("pong again")}
	subs := &qoderAccounts{accounts: &accounts{ids: []string{"acc_1", "acc_2"}}, pat: stand.PAT}
	g := newQoderGateway(t, stand, subs)

	status, _, body := g.call(t, g.key, fmt.Sprintf(askQoder, true))
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "pong")
	assert.True(t, subs.cooledUntil().IsZero(), "no account rests: the queue is the model's")
	assert.Empty(t, subs.refused)

	status, _, body = g.call(t, g.key, fmt.Sprintf(askQoder, true))
	require.Equal(t, http.StatusOK, status, body)
	assert.Len(t, stand.Chats(), 3, "the first account was not asked again for the model")
}

// Scenario: every account is queued: the client gets a 503 upstream_busy with Qoder's wait (20 s, within the 15-60 s
// 9router-go keeps a queue's wait in), never a 401 or 403, and no account rests.
func TestAQueuedModelOnEveryAccountIsBusy(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.Answer = qodertest.Queued(20)
	subs := &qoderAccounts{accounts: &accounts{}, pat: stand.PAT}
	g := newQoderGateway(t, stand, subs)

	status, header, body := g.call(t, g.key, fmt.Sprintf(askQoder, false))
	// The queued model rests on the only account for Qoder's wait, so the client gets the gateway's own 429 with it
	// (issue #1794), and the account itself does not rest.
	assert.Equal(t, http.StatusTooManyRequests, status, body)
	assert.Contains(t, body, `"cooling_code":"overloaded"`)
	assert.InDelta(t, 20, atoi(t, header.Get("Retry-After")), 1)
	assert.True(t, subs.cooledUntil().IsZero())

	// A chat of text still goes without model_config's source, which sends it to the lane that queues it, while
	// X-Model-Source says the list's (issue #1752; 9Router PR #5476, qoder-model-config-source.test.js).
	chats := stand.Chats()
	require.Len(t, chats, 1)
	assert.NotContains(t, chats[0]["model_config"], "source")
	config, ok := chats[0]["model_config"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "qmodel_latest", config["key"])

	headers := stand.Headers()
	assert.Equal(t, "system", headers[len(headers)-1].Get("X-Model-Source"))
}

// Scenario: Qoder's billing block (code 110 in its envelope) is a 429 qoder_billing_block that rests the account as a
// used-up allowance; a login it refuses is first taken for a job token that ended, exchanged once more, and the chat
// asked again, which answers; a PAT the exchange refuses marks the account refused and rests it as auth.
func TestQoderRefusalsRestTheAccountAsTheyCallFor(t *testing.T) {
	t.Parallel()

	t.Run("billing", func(t *testing.T) {
		t.Parallel()

		stand := qodertest.New(t)
		stand.Answer = qodertest.Envelope(http.StatusForbidden,
			`{"code":"110","message":"billing daily count exceeded","pricingUrl":"https://qoder.example/pricing"}`)
		subs := &qoderAccounts{accounts: &accounts{}, pat: stand.PAT}
		g := newQoderGateway(t, stand, subs)

		status, _, body := g.call(t, g.key, fmt.Sprintf(askQoder, false))
		assert.Equal(t, http.StatusTooManyRequests, status, body)
		assert.Equal(t, modelgateway.CoolingUsageLimit, subs.lastCode())
	})

	t.Run("an ended job token", func(t *testing.T) {
		t.Parallel()

		stand := qodertest.New(t)
		stand.Answers = []string{
			qodertest.Envelope(http.StatusForbidden, `{"code":"105","message":"Login expired"}`), qodertest.Text("ok"),
		}
		subs := &qoderAccounts{accounts: &accounts{}, pat: stand.PAT}
		g := newQoderGateway(t, stand, subs)

		status, _, body := g.call(t, g.key, fmt.Sprintf(askQoder, false))
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, `"content":"ok"`)
		assert.Equal(t, 2, stand.Count(qodertest.Exchange), "exchanged once more")
		assert.True(t, subs.cooledUntil().IsZero())
	})

	t.Run("a refused PAT", func(t *testing.T) {
		t.Parallel()

		stand := qodertest.New(t)
		subs := &qoderAccounts{accounts: &accounts{}, pat: "pt-revoked"}
		g := newQoderGateway(t, stand, subs)

		status, _, body := g.call(t, g.key, fmt.Sprintf(askQoder, false))
		assert.Equal(t, http.StatusUnauthorized, status, body)
		assert.Equal(t, []string{"acc_1"}, subs.refused)
		assert.Equal(t, modelgateway.CoolingAuth, subs.lastCode())
		assert.NotContains(t, body, "pt-revoked", "Qoder said the PAT back; it goes no further")
		assert.NotContains(t, subs.lastReason(), "pt-revoked")
		assert.NotContains(t, g.logs.String(), "pt-revoked")
		assert.Empty(t, stand.Chats())
	})
}

// windows are the context windows GET /v1/models gives the qoder/ models, by id; a model with none is absent.
func (g qoderGateway) windows(t *testing.T) map[string]int64 {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+g.key)

	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var list struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength *int64 `json:"context_length"`
		} `json:"data"`
	}

	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))

	windows := map[string]int64{}

	for _, m := range list.Data {
		if strings.HasPrefix(m.ID, "qoder/") && m.ContextLength != nil {
			windows[m.ID] = *m.ContextLength
		}
	}

	return windows
}

// Scenario: issue #1752. Every Qoder model GET /v1/models lists has a context window: before an account's list is
// read, 9router-go's table's (qoder.StaticModels); once it is, the list's own, as an OpenCode Go model's (#854). A
// window the model sets still wins.
func TestEveryQoderModelHasItsWindow(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	g := newQoderGateway(t, stand, &qoderAccounts{accounts: &accounts{}, pat: stand.PAT})

	seeded := g.models(t)
	require.NotEmpty(t, seeded)

	windows := g.windows(t)
	for _, name := range seeded {
		assert.Contains(t, windows, name, "the seed's %s has a window", name)
	}

	assert.Equal(t, int64(200000), windows["qoder/ultimate"])
	assert.Equal(t, int64(180000), windows["qoder/smodel"], "Sonus's own")

	vendor := subscription.NewQoder(stand.Endpoints(), platform.SystemClock{})

	served, err := vendor.Models(t.Context(), subscription.Token{AccessToken: stand.PAT})
	require.NoError(t, err)

	names := make([]string, 0, len(served))
	limits := map[string][2]int64{}

	for _, m := range served {
		names = append(names, m.Name)
		limits[m.Name] = [2]int64{m.Window, m.Output}
	}

	_, _, err = g.orch.Profiles().SetProviderModels(t.Context(), "qoder", names)
	require.NoError(t, err)

	var asked []string

	g.svc.WithServedLimits(func(_ context.Context, kind, upstream string) (int64, int64, bool) {
		asked = append(asked, kind)
		l, ok := limits[upstream]

		return l[0], l[1], ok
	})

	assert.Equal(t, map[string]int64{
		"qoder/cmodel": 180000, "qoder/dfmodel": 128000, "qoder/qmodel_latest": 180000, "qoder/smodel": 180000,
	}, g.windows(t), "the account's list's own windows")
	assert.Contains(t, asked, profilestore.ProviderQoder)

	resolved, err := g.svc.Resolve(t.Context(), modelgateway.Model{Name: "qoder/dfmodel",
		Targets: []modelgateway.Target{{Provider: "qoder", UpstreamModel: "dfmodel"}}})
	require.NoError(t, err)
	require.NotNil(t, resolved.MaxOutput.Value)
	assert.Equal(t, int64(32768), *resolved.MaxOutput.Value)
	assert.Equal(t, modelgateway.SourceQoder, resolved.ContextWindow.Source)

	own := int64(64000)
	resolved, err = g.svc.Resolve(t.Context(), modelgateway.Model{Name: "qoder/dfmodel",
		Attributes: modelgateway.Attributes{ContextWindow: &own},
		Targets:    []modelgateway.Target{{Provider: "qoder", UpstreamModel: "dfmodel"}}})
	require.NoError(t, err)
	assert.Equal(t, own, *resolved.ContextWindow.Value, "a window the model sets wins")
}

// redPNG is a 32x32 solid red PNG, the picture of issue #1752's live check.
const redPNG = "iVBORw0KGgoAAAANSUhEUgAAACAAAAAgCAIAAAD8GO2jAAAAJ0lEQVR42u3NsQkAAAjAsP7/tF7hIASyp6lTCQQC" +
	"gUAgEAgEgi/BAjLD/C5w/SM9AAAAAElFTkSuQmCC"

// askQoderImage is a user turn with a question and an OpenAI image_url part.
func askQoderImage(url string) string {
	return `{"model":"qoder/qmodel_latest","messages":[{"role":"user","content":[` +
		`{"type":"text","text":"What color is this square?"},` +
		`{"type":"image_url","image_url":{"url":"` + url + `"}}]}]}`
}

// Scenario: issue #1752, an image sent to a Qoder model through the gateway. A PNG inlined as a data URL is
// uploaded to Qoder's file API first, signed, and the chat's user turn carries the uploaded URL as an image_url part
// after its text, which is how 9router-go sends it (qoder_attachments.go qoderRewriteBlock, qoder_request.go
// qoderNormalizeBlocks); no byte of the image is in the chat. An https image is passed on as it is, uploaded nowhere.
func TestAnImageReachesQoderAsAnUploadedURL(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.Answer = qodertest.Text("Red.")
	subs := &qoderAccounts{accounts: &accounts{}, pat: stand.PAT}
	g := newQoderGateway(t, stand, subs)

	status, _, body := g.call(t, g.key, askQoderImage("data:image/png;base64,"+redPNG))
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "Red.")
	assert.Equal(t, 1, stand.Count(qodertest.Upload))

	sentMessages := func(i int) string {
		chats := stand.Chats()
		require.Len(t, chats, i+1)

		raw, err := json.Marshal(chats[i]["messages"])
		require.NoError(t, err)

		return string(raw)
	}

	assert.JSONEq(t, `[{"role":"user","content":[{"type":"text","text":"What color is this square?"},`+
		`{"type":"image_url","image_url":{"url":"`+qodertest.UploadedURL+`"}}]}]`, sentMessages(0))

	// Uploaded to the center host, and the chat keeps model_config's source, without which Qoder reads no image
	// (decolua/9router#5567).
	uploads := stand.Uploads()
	require.Len(t, uploads, 1)
	assert.True(t, uploads[0].Center)
	config, ok := stand.Chats()[0]["model_config"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "system", config["source"])

	status, _, body = g.call(t, g.key, askQoderImage("https://images.example/red.png"))
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, stand.Count(qodertest.Upload), "an https image is not uploaded")
	assert.JSONEq(t, `[{"role":"user","content":[{"type":"text","text":"What color is this square?"},`+
		`{"type":"image_url","image_url":{"url":"https://images.example/red.png"}}]}]`, sentMessages(1))
	logs := g.logs.String()
	assert.NotContains(t, logs, "qoder_image_upload_failed")

	// The debug line of each says what went: the upload and where its URL points, the user turn's blocks, and the
	// payload's image URL fields left null as qodercli leaves them (9router-go qoder_request.go:178).
	sent := imageRequestLogs(logs)
	require.Len(t, sent, 2, logs)
	assert.Contains(t, sent[0], "ok https://oss.example")
	assert.Contains(t, sent[0], "text, image_url(https://oss.example)")
	assert.Contains(t, sent[1], "text, image_url(https://images.example)")
	assert.NotContains(t, sent[1], "ok ", "an https image is not uploaded")

	for _, line := range sent {
		assert.Contains(t, line, `"model_config_source":"system"`)
		assert.Contains(t, line, `"image_urls":"null"`)
		assert.Contains(t, line, `"chat_context_image_urls":"null"`)
		assert.NotContains(t, line, redPNG[:16], "no byte of the image")
		assert.NotContains(t, line, "/image.png", "no URL's path")
	}
}

// imageRequestLogs are the log lines of modelgateway.qoder_image_request.
func imageRequestLogs(logs string) []string {
	var lines []string

	for line := range strings.Lines(logs) {
		if strings.Contains(line, "modelgateway.qoder_image_request") {
			lines = append(lines, line)
		}
	}

	return lines
}

// Scenario: Qoder refuses the image's upload. The chat still goes out, the small image kept inline as 9Router keeps
// it (attachments.js uploadImageData), and the gateway logs that the upload failed, with Qoder's status, as 9Router
// warns "image upload failed": without it a request whose image never reached Qoder looked like one that worked.
func TestARefusedImageUploadIsLogged(t *testing.T) {
	t.Parallel()

	stand := qodertest.New(t)
	stand.UploadStatus = http.StatusInternalServerError
	subs := &qoderAccounts{accounts: &accounts{}, pat: stand.PAT}
	g := newQoderGateway(t, stand, subs)

	status, _, body := g.call(t, g.key, askQoderImage("data:image/png;base64,"+redPNG))
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 1, stand.Count(qodertest.Upload))

	chats := stand.Chats()
	require.Len(t, chats, 1)

	raw, err := json.Marshal(chats[0]["messages"])
	require.NoError(t, err)
	assert.Contains(t, string(raw), "data:image/png;base64,"+redPNG, "kept inline")

	logs := g.logs.String()
	assert.Contains(t, logs, "modelgateway.qoder_image_upload_failed")
	assert.Contains(t, logs, "500")
	assert.NotContains(t, logs, stand.JobToken)
	assert.NotContains(t, logs, stand.PAT)

	sent := imageRequestLogs(logs)
	require.Len(t, sent, 1, logs)
	assert.Contains(t, sent[0], "failed: ")
	assert.Contains(t, sent[0], "image_url(data:image/png)", "kept inline, its bytes not logged")
	assert.NotContains(t, sent[0], redPNG[:16])
}
