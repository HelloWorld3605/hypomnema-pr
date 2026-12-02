package opencodefree_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/opencodefree"
)

// read feeds a stream's data lines, one event each, and gives what the caller gets.
func read(s *opencodefree.Stream, events ...string) []string {
	var out []string

	for _, event := range events {
		for _, chunk := range s.Event([]byte(event)) {
			out = append(out, string(chunk))
		}
	}

	return out
}

// callsOf is the tool calls of the chunks the caller got, as index:name:arguments, in order.
func callsOf(t *testing.T, chunks []string) []string {
	t.Helper()

	var out []string

	for _, chunk := range chunks {
		var c struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Index    int `json:"index"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		require.NoError(t, json.Unmarshal([]byte(chunk), &c), chunk)

		for _, choice := range c.Choices {
			for _, call := range choice.Delta.ToolCalls {
				out = append(out, strings.Join([]string{
					strconv.Itoa(call.Index), call.Function.Name, call.Function.Arguments,
				}, ":"))
			}
		}
	}

	return out
}

func finishOf(t *testing.T, chunk string) string {
	t.Helper()

	var c struct {
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal([]byte(chunk), &c))
	require.NotEmpty(t, c.Choices)
	require.NotNil(t, c.Choices[0].FinishReason)

	return *c.Choices[0].FinishReason
}

// Scenario: issue #1706, decision 6. The model calls the CLI's bash, which the gateway declared, then the caller's
// lookup, whose name comes after its first arguments: bash's call is dropped, lookup's deltas, the held one first,
// reach the caller as call 0, and the finish keeps tool_calls; it comes once the usage after it is read, with it.
func TestTheStreamDropsTheInjectedCallsAndRenumbersTheCallersOwn(t *testing.T) {
	t.Parallel()

	s := opencodefree.NewStream([]string{"bash", "read"})

	got := read(s,
		`{"id":"c1","model":"hy4-flash-free","choices":[{"index":0,"delta":{"role":"assistant","content":"Let me"}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_b","type":"function",`+
			`"function":{"name":"bash","arguments":"{\"command\":"}}]}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_l","type":"function",`+
			`"function":{"arguments":"{\"q\":"}}]}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"name":"lookup",`+
			`"arguments":"\"x\"}"}}]}}]}`,
		`{"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
	)

	assert.Equal(t, []string{`0::{"q":`, `0:lookup:"x"}`}, callsOf(t, got), "bash's call is gone")
	assert.False(t, s.Finished(), "the finish waits for the usage")

	end := read(s, `{"id":"c1","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":4,"total_tokens":13}}`)
	require.Len(t, end, 2)
	assert.Equal(t, "tool_calls", finishOf(t, end[0]))
	assert.Contains(t, end[1], `"prompt_tokens":9`)
	assert.True(t, s.Finished())
}

// Scenario: issue #1706, decision 6. The model calls only the CLI's tools: the caller sees none of it, and the
// tool_calls finish is a stop; the stream's end mark gives the held finish when no usage came.
func TestTheStreamTurnsAFinishOnInjectedCallsIntoAStop(t *testing.T) {
	t.Parallel()

	s := opencodefree.NewStream([]string{"read"})

	got := read(s,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"r","function":{"name":"read","arguments":"{}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`[DONE]`,
	)

	require.Len(t, got, 1, "only the finish reaches the caller")
	assert.Equal(t, "stop", finishOf(t, got[0]))
	assert.Empty(t, callsOf(t, got))
	assert.True(t, s.Finished())
}

// Scenario: issue #1706, decision 7. A caller that asked for JSON gets the forced stream as one completion: the
// text, the reasoning, the caller's own call put together, the finish and the usage; the injected call is not in it.
func TestTheStreamIsRebuiltAsOneCompletion(t *testing.T) {
	t.Parallel()

	s := opencodefree.NewStream([]string{"bash"})
	read(s,
		`{"id":"c2","created":1796181891,"model":"iceman-free","choices":[{"index":0,"delta":{"reasoning_content":"think"}}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"content":"Hello "}}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"content":"there"}}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"bash","arguments":"{}"}}]}}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","function":{"name":"lookup","arguments":"{\"q\""}}]}}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":":1}"}}]}}]}`,
		`{"id":"c2","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
	)
	require.True(t, s.Finished(), "finish and usage came together")

	var completion struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Role             string `json:"role"`
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	require.NoError(t, json.Unmarshal(s.Completion(), &completion))

	assert.Equal(t, "c2", completion.ID)
	assert.Equal(t, "chat.completion", completion.Object)
	assert.Equal(t, int64(1796181891), completion.Created)
	assert.Equal(t, "iceman-free", completion.Model)
	require.Len(t, completion.Choices, 1)

	message := completion.Choices[0].Message
	assert.Equal(t, "assistant", message.Role)
	assert.Equal(t, "Hello there", message.Content)
	assert.Equal(t, "think", message.ReasoningContent)
	require.Len(t, message.ToolCalls, 1, "bash's call is not the caller's")
	assert.Equal(t, "call_1", message.ToolCalls[0].ID)
	assert.Equal(t, "lookup", message.ToolCalls[0].Function.Name)
	assert.JSONEq(t, `{"q":1}`, message.ToolCalls[0].Function.Arguments)
	assert.Equal(t, "tool_calls", completion.Choices[0].FinishReason)
	assert.Equal(t, 5, completion.Usage.TotalTokens)
}

// Scenario: an error inside the stream is the stream's failure, with its message.
func TestTheStreamFailsOnAnError(t *testing.T) {
	t.Parallel()

	s := opencodefree.NewStream(nil)
	assert.Empty(t, read(s, `{"error":{"message":"upstream overloaded","type":"server_error"}}`))
	assert.True(t, s.Failed())
	assert.Equal(t, "upstream overloaded", s.Failure())
	assert.False(t, s.Finished())
}
