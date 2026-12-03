package qoder_test

import (
	"bufio"
	"bytes"
	"crypto/md5" //nolint:gosec // COSY's body hash, as the test checks it
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder/qodertest"
)

// clock is a test's time, moved by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

func client(s *qodertest.Server, c *clock) *qoder.Client {
	return qoder.New(&http.Client{Timeout: 10 * time.Second}, s.Endpoints(), c.Now)
}

// Scenario: a PAT is exchanged once for its job token and user, and the job token is used while it lasts. Five
// minutes before it ends it is exchanged again, and after Qoder refused it (Forget) too. Its life is read in seconds
// or in milliseconds, and never trusted past a day.
func TestAJobTokenIsKeptUntilItEnds(t *testing.T) {
	stand := qodertest.New(t)
	now := newClock()
	c := client(stand, now)

	creds, err := c.Credentials(t.Context(), " "+stand.PAT+"\n")
	require.NoError(t, err)
	assert.Equal(t, qoder.Creds{UserID: stand.UserID, AuthToken: stand.JobToken}, creds)

	now.add(54 * time.Minute)
	_, err = c.Credentials(t.Context(), stand.PAT)
	require.NoError(t, err)
	assert.Equal(t, 1, stand.Count(qodertest.Exchange), "an hour's job token is kept for 55 minutes")
	assert.Equal(t, 1, stand.Count(qodertest.UserInfo))

	now.add(time.Minute)
	_, err = c.Credentials(t.Context(), stand.PAT)
	require.NoError(t, err)
	assert.Equal(t, 2, stand.Count(qodertest.Exchange), "exchanged again five minutes before its end")

	c.Forget(stand.PAT)
	_, err = c.Credentials(t.Context(), stand.PAT)
	require.NoError(t, err)
	assert.Equal(t, 3, stand.Count(qodertest.Exchange), "exchanged again once forgotten")

	for _, c := range []struct {
		expiresIn any
		kept      time.Duration
	}{
		{float64(86_400_000), 24 * time.Hour},  // milliseconds
		{float64(30 * 86_400), 24 * time.Hour}, // a month in seconds: a day at most
		{nil, 23 * time.Hour},                  // none named
	} {
		stand.ExpiresIn = c.expiresIn
		fresh := client(stand, now)
		before := stand.Count(qodertest.Exchange)

		_, err := fresh.Credentials(t.Context(), stand.PAT)
		require.NoError(t, err)

		now.add(c.kept - 6*time.Minute)
		_, err = fresh.Credentials(t.Context(), stand.PAT)
		require.NoError(t, err)
		assert.Equal(t, before+1, stand.Count(qodertest.Exchange), "kept %s", c.kept)

		now.add(2 * time.Minute)
		_, err = fresh.Credentials(t.Context(), stand.PAT)
		require.NoError(t, err)
		assert.Equal(t, before+2, stand.Count(qodertest.Exchange), "exchanged near %s", c.kept)
	}
}

// Scenario: a PAT Qoder does not know is refused at the exchange: a *RefusedError of status 401, which never says
// the PAT.
func TestARefusedPATIsARefusal(t *testing.T) {
	stand := qodertest.New(t)
	c := client(stand, newClock())

	_, err := c.Credentials(t.Context(), "pt-not-this-one")

	var refused *qoder.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, http.StatusUnauthorized, refused.Status)
	assert.NotContains(t, err.Error(), "pt-not-this-one")
	assert.Equal(t, 0, stand.Count(qodertest.UserInfo))
}

// Scenario: an account's list is read signed with its job token: every key, then Sonus and Cantus, which the list
// leaves out. A model's config comes from the list by its key, its display name or a marketing alias, and is read
// again after an hour; Sonus is served from its static config; a model nobody knows is ErrUnknownModel.
func TestTheModelListAndItsConfigs(t *testing.T) {
	stand := qodertest.New(t)
	now := newClock()
	c := client(stand, now)

	creds, err := c.Credentials(t.Context(), stand.PAT)
	require.NoError(t, err)

	models, err := c.Models(t.Context(), creds)
	require.NoError(t, err)

	keys := make([]string, 0, len(models))
	for _, m := range models {
		keys = append(keys, m.Key)
	}

	assert.Equal(t, []string{"dfmodel", "qmodel_latest", "smodel", "cmodel"}, keys)
	assert.Equal(t, qoder.Model{Key: "qmodel_latest", DisplayName: "Qwen3.7-Max", Window: 180000, Output: 65536},
		models[1])
	assert.Equal(t, "Sonus", models[2].DisplayName)

	for _, name := range []string{"qmodel_latest", "qwen3.7-max", "Qwen3.7-Max", "qoder/qmodel_latest"} {
		key, config, err := c.ModelConfig(t.Context(), creds, name)
		require.NoError(t, err, name)
		assert.Equal(t, "qmodel_latest", key, name)
		assert.Equal(t, "qmodel_latest", config["key"])
		assert.InDelta(t, 180000, config["max_input_tokens"], 0)
	}

	assert.Equal(t, 1, stand.Count(qodertest.ModelList), "the list read is used")

	now.add(time.Hour)
	_, _, err = c.ModelConfig(t.Context(), creds, "dfmodel")
	require.NoError(t, err)
	assert.Equal(t, 2, stand.Count(qodertest.ModelList), "read again after an hour")

	key, config, err := c.ModelConfig(t.Context(), creds, "smodel")
	require.NoError(t, err)
	assert.Equal(t, "smodel", key)
	assert.Equal(t, "Sonus", config["display_name"])

	_, _, err = c.ModelConfig(t.Context(), creds, "no-such-model")
	require.ErrorIs(t, err, qoder.ErrUnknownModel)
}

// Scenario: the quota's answer gives the user's credits, 500 of 2,000 used, ending at its expiresAt; an add-on pool
// with a total is a window of its own; a quota said exceeded is used up; an answer with no pool is an error.
func TestTheQuotaReadsTheCredits(t *testing.T) {
	stand := qodertest.New(t)
	c := client(stand, newClock())

	creds, err := c.Credentials(t.Context(), stand.PAT)
	require.NoError(t, err)

	windows, err := c.Quota(t.Context(), creds)
	require.NoError(t, err)
	assert.Equal(t, []qoder.QuotaWindow{{
		Name: qoder.QuotaCredits, UsedPercent: 25, ResetsAt: time.UnixMilli(1767225600000).UTC(),
	}}, windows)

	windows, err = qoder.ReadQuota([]byte(`{"isQuotaExceeded":true,"userQuota":{"total":2000,"remaining":300},` +
		`"addOnQuota":{"total":100,"used":10}}`))
	require.NoError(t, err)
	assert.Equal(t, []qoder.QuotaWindow{
		{Name: qoder.QuotaCredits, UsedPercent: 100}, {Name: qoder.QuotaAddOn, UsedPercent: 10},
	}, windows)

	_, err = qoder.ReadQuota([]byte(`{"userQuota":{"total":0}}`))
	require.Error(t, err)
}

// Scenario: a chat with a tool and an inlined image is built, signed and sent to the stand-in, which checks the
// signature over the encoded body and decodes it. The image went up to Qoder's file API and its URL is in the
// message; the payload carries the tools, the hoisted system prompt, the model's config without its source; the
// answer, a tool call, reads back as OpenAI's chunks.
func TestAChatGoesOutSignedAndComesBackAsChunks(t *testing.T) {
	stand := qodertest.New(t)
	stand.Answer = qodertest.ToolCall("call_1", "get_weather", `{"city":"Hanoi"}`)

	c := client(stand, newClock())

	creds, err := c.Credentials(t.Context(), stand.PAT)
	require.NoError(t, err)

	key, config, err := c.ModelConfig(t.Context(), creds, "qmodel_latest")
	require.NoError(t, err)

	request := []byte(`{"model":"qoder/qmodel_latest","stream":true,"messages":[` +
		`{"role":"system","content":"Be brief."},` +
		`{"role":"user","content":[{"type":"text","text":"Weather?"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}],` +
		`"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]}`)

	chat, err := c.BuildChat(t.Context(), request, key, config, creds)
	require.NoError(t, err)

	req, err := c.ChatRequest(t.Context(), creds, chat)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer func() { _ = resp.Body.Close() }()

	stream := qoder.NewStream("qoder/qmodel_latest")

	var calls []string

	events := bufio.NewScanner(resp.Body)
	for events.Scan() {
		data, ok := bytes.CutPrefix(events.Bytes(), []byte("data:"))
		if !ok {
			continue
		}

		for _, raw := range stream.Event(data) {
			if bytes.Contains(raw, []byte("tool_calls")) {
				calls = append(calls, string(raw))
			}
		}
	}

	assert.True(t, stream.Finished())
	assert.Len(t, calls, 3, "two deltas of the call and the finish")
	assert.Equal(t, 1, stand.Count(qodertest.Upload))

	chats := stand.Chats()
	require.Len(t, chats, 1)

	sent := chats[0]
	assert.Equal(t, "Be brief.", sent["system"])
	assert.Len(t, sent["tools"], 1)
	sentConfig, ok := sent["model_config"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "system", sentConfig["source"], "an image keeps source")
	assert.Equal(t, "qmodel_latest", req.Header.Get("X-Model-Key"))
	assert.Equal(t, "system", req.Header.Get("X-Model-Source"))

	raw, err := json.Marshal(sent["messages"])
	require.NoError(t, err)
	assert.Contains(t, string(raw), qodertest.UploadedURL)
	assert.NotContains(t, string(raw), "base64")
}

// Scenario: a model list Qoder cannot answer is not asked again for 30 seconds while none was ever read, then is.
func TestAFailedModelListWaitsBeforeItIsReadAgain(t *testing.T) {
	stand := qodertest.New(t)
	now := newClock()
	c := client(stand, now)

	creds, err := c.Credentials(t.Context(), stand.PAT)
	require.NoError(t, err)

	stand.Models = nil

	_, _, err = c.ModelConfig(t.Context(), creds, "qmodel_latest")
	require.Error(t, err)
	require.NotErrorIs(t, err, qoder.ErrUnknownModel)

	_, _, err = c.ModelConfig(t.Context(), creds, "qmodel_latest")
	require.Error(t, err)
	assert.Equal(t, 1, stand.Count(qodertest.ModelList))

	now.add(31 * time.Second)

	_, _, err = c.ModelConfig(t.Context(), creds, "qmodel_latest")
	require.Error(t, err)
	assert.Equal(t, 2, stand.Count(qodertest.ModelList))
}

// Scenario: a model whose config offers 200K and 1M windows, the IDE's 180K selected. A short chat leaves the window
// as it is; a chat of about 225K tokens asks for the 1M window where the IDE writes it, since 200K no longer fits
// with its headroom (qoder_context_tier.go, auto).
func TestALongChatAsksForALargerWindow(t *testing.T) {
	stand := qodertest.New(t)
	c := client(stand, newClock())
	creds := qoder.Creds{UserID: stand.UserID, AuthToken: stand.JobToken}
	config := map[string]any{
		"key": "qmodel_38max", "max_input_tokens": float64(180000), "max_output_tokens": float64(65536),
		"context_config": []any{
			map[string]any{"name": "200K", "tokenCount": "200K", "isDefault": true},
			map[string]any{"name": "1M", "tokenCount": float64(1_000_000)},
		},
	}

	for _, c2 := range []struct {
		text   string
		window any
	}{
		{"hello", nil},
		{strings.Repeat("word ", 180_000), float64(1_000_000)},
	} {
		body, err := json.Marshal(map[string]any{
			"model": "qmodel_38max", "messages": []any{map[string]any{"role": "user", "content": c2.text}},
		})
		require.NoError(t, err)

		chat, err := c.BuildChat(t.Context(), body, "qmodel_38max", config, creds)
		require.NoError(t, err)

		raw, err := json.Marshal(chat.Payload)
		require.NoError(t, err)

		var sent struct {
			Parameters  map[string]any `json:"parameters"`
			ModelConfig map[string]any `json:"model_config"`
			ChatContext struct {
				Extra map[string]any `json:"extra"`
			} `json:"chat_context"`
		}

		require.NoError(t, json.Unmarshal(raw, &sent))
		assert.Equal(t, c2.window, sent.Parameters["context_length"])

		if c2.window == nil {
			assert.InDelta(t, 180000, sent.ModelConfig["max_input_tokens"], 0)
			assert.NotContains(t, sent.ChatContext.Extra, "ideModelConfigOverride")

			continue
		}

		assert.Equal(t, c2.window, sent.ModelConfig["max_input_tokens"])
		assert.Equal(t, map[string]any{"max_input_tokens": c2.window}, sent.ChatContext.Extra["ideModelConfigOverride"])
	}
}

// onePixelPNG is the image of 9Router's qoder-image-upload-shape.test.js.
const onePixelPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFAAH/q842iQAAAABJRU5ErkJggg=="

// Scenario: issue #1752, decolua/9router#5567. An inlined image is uploaded as qodercli 1.1.86 uploads it, which
// Qoder answers with an OSS URL: a PUT to center.qoder.sh, not to the model service's host (which answers 403
// "Signature invalid"), at /algo/api/v2/image/upload?request_id=<32 hex>, a multipart body whose one field is
// "file" with qodercli's boundary, COSY-signed over the body's length written out, with Cosy-Bodylength the body's
// real length and X-Request-Id the query's id. Ported from 9Router PR #5476 at 19a7d87,
// tests/unit/qoder-image-upload-shape.test.js.
func TestAnImageIsUploadedAsQodercliUploadsIt(t *testing.T) {
	assert.Equal(t, "https://center.qoder.sh", qoder.International.Center)

	for _, host := range []string{"api2.qoder.sh", "api3.qoder.sh", "openapi.qoder.sh"} {
		assert.NotContains(t, qoder.International.Center, host, "never the inference or openapi hosts")
	}

	stand := qodertest.New(t)
	c := client(stand, newClock())
	creds := qoder.Creds{UserID: stand.UserID, AuthToken: stand.JobToken}

	request := []byte(`{"model":"qoder/qmodel_latest","messages":[{"role":"user","content":[` +
		`{"type":"text","text":"what is this?"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,` + onePixelPNG + `"}}]}]}`)

	chat, err := c.BuildChat(t.Context(), request, "qmodel_latest", map[string]any{"key": "qmodel_latest"}, creds)
	require.NoError(t, err)
	require.Empty(t, chat.UploadFailures)

	uploads := stand.Uploads()
	require.Len(t, uploads, 1)

	up := uploads[0]
	assert.True(t, up.Center, "uploaded to the center host")
	assert.Equal(t, http.MethodPut, up.Method)
	assert.Equal(t, "/algo/api/v2/image/upload", up.URL.Path)
	assert.Regexp(t, `^request_id=[0-9a-f]{32}$`, up.URL.RawQuery)

	requestID := up.URL.Query().Get("request_id")
	assert.Equal(t, requestID, up.Header.Get("X-Request-ID"))

	contentType := up.Header.Get("Content-Type")
	assert.Regexp(t, `^multipart/form-data; boundary=----qodercli-[0-9a-f]+$`, contentType)
	assert.Equal(t, strconv.Itoa(len(up.Body)), up.Header.Get("Content-Length"))

	length := strconv.Itoa(len(up.Body))
	lengthSum := md5.Sum([]byte(length)) //nolint:gosec // COSY's body hash

	assert.Equal(t, length, up.Header.Get("Cosy-Bodylength"), "the body's real length")
	assert.Equal(t, hex.EncodeToString(lengthSum[:]), up.Header.Get("Cosy-Bodyhash"), "the hash of the length")
	assert.Equal(t, "/api/v2/image/upload", up.Header.Get("Cosy-Sigpath"))
	assert.Regexp(t, `^Bearer COSY\.[A-Za-z0-9+/=]+\.[0-9a-f]{32}$`, up.Header.Get("Authorization"))

	head := string(up.Body[:min(200, len(up.Body))])
	assert.Contains(t, head, `name="file"`)
	assert.Contains(t, head, `filename="image.png"`)
	assert.Contains(t, head, "Content-Type: image/png")

	_, params, err := mime.ParseMediaType(contentType)
	require.NoError(t, err)

	form := multipart.NewReader(bytes.NewReader(up.Body), params["boundary"])
	part, err := form.NextPart()
	require.NoError(t, err)
	assert.Equal(t, "file", part.FormName())

	sent, err := io.ReadAll(part)
	require.NoError(t, err)

	want, err := base64.StdEncoding.DecodeString(onePixelPNG)
	require.NoError(t, err)
	assert.Equal(t, want, sent, "the image's bytes")

	_, err = form.NextPart()
	require.ErrorIs(t, err, io.EOF, "one field")

	raw, err := json.Marshal(chat.Payload["messages"])
	require.NoError(t, err)
	assert.JSONEq(t, `[{"role":"user","content":[{"type":"text","text":"what is this?"},`+
		`{"type":"image_url","image_url":{"url":"`+qodertest.UploadedURL+`"}}]}]`, string(raw))
}

// Scenario: issue #1752, decolua/9router#5567. Qoder reads a chat's image parts only when its model_config carries
// source, so a chat with an image keeps the list's source or is given "system", whether its image came as an OpenAI
// image_url or as a Claude image block; a chat of text drops it still, since source sends it to the lane that answers
// 10605 when busy. The list's own row is never changed. Ported from 9Router PR #5476 at 19a7d87,
// tests/unit/qoder-vision-source-gate.test.js and qoder-model-config-source.test.js.
func TestModelConfigKeepsSourceOnlyForAnImage(t *testing.T) {
	stand := qodertest.New(t)
	c := client(stand, newClock())
	creds := qoder.Creds{UserID: stand.UserID, AuthToken: stand.JobToken}

	const kmodel = "kmodel_latest"

	listed := map[string]any{"key": kmodel, "is_vl": true, "is_reasoning": false,
		"max_input_tokens": float64(200000)}
	withSource := map[string]any{"key": "dfmodel", "display_name": "DeepSeek-V4-Flash", "source": "system",
		"is_vl": false, "max_input_tokens": float64(180000)}
	otherSource := map[string]any{"key": kmodel, "source": "user"}

	for _, tc := range []struct {
		name    string
		content string
		config  map[string]any
		source  any
	}{
		{"an image_url and a row without source", `[{"type":"text","text":"what color?"},` +
			`{"type":"image_url","image_url":{"url":"https://oss.example/a.png"}}]`, listed, "system"},
		{"a Claude image block", `[{"type":"text","text":"what color?"},{"type":"image","source":` +
			`{"type":"base64","media_type":"image/png","data":"` + onePixelPNG + `"}}]`, listed, "system"},
		{"an image and the row's own source", `[{"type":"image_url","image_url":{"url":"https://oss.example/a.png"}}]`,
			otherSource, "user"},
		{"text only, the row with source", `[{"type":"text","text":"hello"}]`, withSource, nil},
		{"text only, the row without", `"hello"`, listed, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(tc.config)
			body := []byte(`{"model":"qoder/x","messages":[{"role":"user","content":` + tc.content + `}]}`)

			key, _ := tc.config["key"].(string)

			chat, err := c.BuildChat(t.Context(), body, key, tc.config, creds)
			require.NoError(t, err)
			assert.Equal(t, before, tc.config, "the list's row is not changed")

			sent, ok := chat.Payload["model_config"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, tc.config["key"], sent["key"])

			if tc.source == nil {
				assert.NotContains(t, sent, "source")

				want := maps.Clone(tc.config)
				delete(want, "source")
				assert.Equal(t, want, sent, "every other field kept")

				return
			}

			assert.Equal(t, tc.source, sent["source"])
			assert.Equal(t, tc.config["is_vl"], sent["is_vl"])
		})
	}
}
