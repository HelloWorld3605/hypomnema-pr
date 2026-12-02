package qoder_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
)

// The streams in testdata are in the shape of Qoder's frames (an envelope whose body is the OpenAI chunk as a JSON
// string, 9router-go qoder_sse_test.go envelope); each *.openai beside one is what 9router-go's own qoderSSERewrite
// at 1ff84c8b writes for it.

// events are the data of a recorded stream's events.
func events(t *testing.T, name string) [][]byte {
	t.Helper()

	raw, err := os.ReadFile("testdata/" + name) //nolint:gosec // the test's own recorded stream
	require.NoError(t, err)

	var out [][]byte

	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(make([]byte, 0, 64<<10), 1<<20)

	for lines.Scan() {
		if data, ok := bytes.CutPrefix(lines.Bytes(), []byte("data:")); ok {
			out = append(out, bytes.Clone(bytes.TrimSpace(data)))
		}
	}

	return out
}

// translate runs a recorded stream through a Stream and returns its chunks.
func translate(t *testing.T, name string) (*qoder.Stream, []map[string]any) {
	t.Helper()

	stream := qoder.NewStream("qoder/qmodel_latest")

	var chunks []map[string]any

	for _, data := range events(t, name) {
		for _, raw := range stream.Event(data) {
			var chunk map[string]any
			require.NoError(t, json.Unmarshal(raw, &chunk))

			chunks = append(chunks, chunk)
		}
	}

	return stream, chunks
}

// seen is what a client reads of a chunk: its first choice's delta and finish reason, and its usage's counts.
func seen(t *testing.T, chunk map[string]any) map[string]any {
	t.Helper()

	out := map[string]any{}

	if choices, ok := chunk["choices"].([]any); ok && len(choices) > 0 {
		choice, ok := choices[0].(map[string]any)
		require.True(t, ok)

		out["delta"] = choice["delta"]
		out["finish_reason"] = choice["finish_reason"]
	}

	if usage, ok := chunk["usage"].(map[string]any); ok {
		out["usage"] = []any{usage["prompt_tokens"], usage["completion_tokens"], usage["total_tokens"]}

		if details, ok := usage["prompt_tokens_details"].(map[string]any); ok {
			out["cached"] = details["cached_tokens"]
		}
	}

	return out
}

// Scenario: Qoder answers with text, then a tool call whose arguments come in three deltas, a finish of
// tool_calls, a usage frame and its end mark. The client reads what 9router-go's rewrite gives, frame for frame: the
// text, the call's deltas as Qoder sent them, and one terminal chunk with the finish and the usage together. Every
// chunk names the model the client asked for. The completion built from it holds the call whole.
func TestAToolCallStreamReadsAs9RouterGoRewritesIt(t *testing.T) {
	for _, name := range []string{"stream_tool_call", "stream_text"} {
		t.Run(name, func(t *testing.T) {
			stream, got := translate(t, name+".sse")

			var want []map[string]any

			for _, data := range events(t, name+".openai") {
				if string(data) == "[DONE]" {
					continue
				}

				var chunk map[string]any
				require.NoError(t, json.Unmarshal(data, &chunk))

				want = append(want, chunk)
			}

			require.Len(t, got, len(want))

			for i := range want {
				assert.Equal(t, seen(t, want[i]), seen(t, got[i]), "chunk %d", i)
				assert.Equal(t, "qoder/qmodel_latest", got[i]["model"])
				assert.Equal(t, "chatcmpl-q1", got[i]["id"])
			}

			assert.True(t, stream.Finished())
			assert.False(t, stream.Failed())
		})
	}

	stream, _ := translate(t, "stream_tool_call.sse")

	var completion struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content   *string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name, Arguments string
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			PromptTokensDetails struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}

	require.NoError(t, json.Unmarshal(stream.Completion(), &completion))
	require.Len(t, completion.Choices, 1)

	choice := completion.Choices[0]
	assert.Equal(t, "tool_calls", choice.FinishReason)
	require.NotNil(t, choice.Message.Content)
	assert.Equal(t, "Let me check the weather.", *choice.Message.Content)
	require.Len(t, choice.Message.ToolCalls, 1)
	assert.Equal(t, "call_w1", choice.Message.ToolCalls[0].ID)
	assert.Equal(t, "get_weather", choice.Message.ToolCalls[0].Function.Name)
	assert.JSONEq(t, `{"city":"Hanoi"}`, choice.Message.ToolCalls[0].Function.Arguments)
	assert.Equal(t, 120, completion.Usage.PromptTokens)
	assert.Equal(t, 64, completion.Usage.PromptTokensDetails.CachedTokens)
	assert.Equal(t, "qoder/qmodel_latest", completion.Model)
}

// Scenario: Qoder fails after some text, with a 500 envelope. The text reached the client; the stream says it failed,
// with Qoder's status, where 9router-go marks a qoder_error chunk of status 500.
func TestAFailureInsideTheStreamKeepsItsStatus(t *testing.T) {
	stream, got := translate(t, "stream_fails_midway.sse")

	require.Len(t, got, 2)
	assert.True(t, stream.Failed())
	assert.False(t, stream.Finished())
	require.NotNil(t, stream.Refusal())
	assert.Equal(t, http.StatusInternalServerError, stream.Refusal().Status)
	assert.Contains(t, stream.Refusal().Message, "model backend error")

	var marked map[string]any

	last := events(t, "stream_fails_midway.openai")
	require.NoError(t, json.Unmarshal(last[len(last)-2], &marked))
	assert.Equal(t, map[string]any{"status": float64(500),
		"message": `{"code":"500","message":"model backend error"}`}, marked["qoder_error"])
}

// Scenario: each refusal Qoder puts on its first frame, on an HTTP 200, gets the status the gateway answers with:
// the 10605 queue a 503 upstream_busy with Qoder's wait (not an auth failure, so the account is not parked), a billing
// block a 429 qoder_billing_block, an expired login a 403 authentication_error.
func TestARefusalEnvelopeGetsARealStatus(t *testing.T) {
	for _, c := range []struct {
		file   string
		status int
		kind   string
		code   string
		busy   bool
		wait   time.Duration
	}{
		{"refusal_queued.sse", http.StatusServiceUnavailable, "server_error", qoder.CodeBusy, true, 30 * time.Second},
		{"refusal_billing.sse", http.StatusTooManyRequests, "quota_error", qoder.CodeBilling, false, 0},
		{"refusal_login.sse", http.StatusForbidden, "authentication_error", "upstream_error", false, 0},
	} {
		t.Run(c.file, func(t *testing.T) {
			stream, got := translate(t, c.file)

			assert.Empty(t, got)
			require.True(t, stream.Failed())

			refusal := stream.Refusal()
			assert.Equal(t, c.status, refusal.Status)
			assert.Equal(t, c.kind, refusal.Type)
			assert.Equal(t, c.code, refusal.Code)
			assert.Equal(t, c.busy, refusal.Busy)
			assert.Equal(t, c.wait, refusal.RetryAfter)

			var body struct {
				Error struct{ Message, Type, Code string } `json:"error"`
			}

			require.NoError(t, json.Unmarshal(refusal.Body(), &body))
			assert.Equal(t, c.code, body.Error.Code)
			assert.True(t, strings.HasPrefix(body.Error.Message, "[qoder error 403"))
		})
	}
}

// Scenario: a queue refusal names its wait in several ways: OmniRoute's captured one names none in its fields (30 s),
// one waits 2 s (held to 15 s, as Qoder still refuses that fast) and one 300 s (held to a minute); a status outside
// 4xx and 5xx is a 502.
func TestAQueueWaitIsHeldBetweenItsBounds(t *testing.T) {
	for inner, want := range map[string]time.Duration{
		`{"code":"10605","message":"Model is queued, retryAfterSeconds: 30"}`:      30 * time.Second,
		`{"code":"10605","message":"{\"isQueued\":true,\"retryAfterSeconds\":2}"}`: 15 * time.Second,
		`{"subCode":"RESOURCE_LIMIT","data":{"waitTime":"300"}}`:                   time.Minute,
	} {
		refusal := qoder.ReadRefusal(http.StatusForbidden, inner)
		assert.True(t, refusal.Busy, inner)
		assert.Equal(t, want, refusal.RetryAfter, inner)
	}

	assert.Equal(t, http.StatusBadGateway, qoder.ReadRefusal(302, `{"code":"9"}`).Status)
	assert.False(t, qoder.ReadRefusal(http.StatusForbidden, `{"code":"112"}`).Busy)
	assert.Equal(t, qoder.CodeBilling, qoder.ReadRefusal(http.StatusForbidden, `{"code":112}`).Code)
}
