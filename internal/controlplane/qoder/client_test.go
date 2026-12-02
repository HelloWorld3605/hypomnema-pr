package qoder_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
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
	assert.NotContains(t, sent["model_config"], "source")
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
