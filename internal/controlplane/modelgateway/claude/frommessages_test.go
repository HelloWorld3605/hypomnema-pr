package claude_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
)

func parseSSEEvents(t *testing.T, raw string) []map[string]any {
	t.Helper()

	var events []map[string]any

	for frame := range strings.SplitSeq(raw, "\n\n") {
		var data string

		for line := range strings.SplitSeq(frame, "\n") {
			if v, ok := strings.CutPrefix(line, "data: "); ok {
				data = v
			}
		}

		if data == "" {
			continue
		}

		var ev map[string]any
		require.NoError(t, json.Unmarshal([]byte(data), &ev), data)
		events = append(events, ev)
	}

	return events
}

func TestFromChatStreamPostFinishUsage(t *testing.T) {
	t.Parallel()

	t.Run("interim zero usage before finish and real usage after finish", func(t *testing.T) {
		t.Parallel()

		s := claude.NewFromChatStream("msg_1", "gpt")

		var out strings.Builder
		out.Write(s.Chunk([]byte(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"hi"}}],` +
			`"usage":{"prompt_tokens":0,"completion_tokens":0}}`)))
		out.Write(s.Chunk([]byte(`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)))

		assert.True(t, s.Finished())
		assert.False(t, s.Ended(), "must stay open for post-finish usage frame")

		out.Write(s.Chunk([]byte(`{"id":"chatcmpl-1","choices":[],"usage":{"prompt_tokens":18,"completion_tokens":5,` +
			`"prompt_tokens_details":{"cached_tokens":6},` +
			`"completion_tokens_details":{"reasoning_tokens":2}}}`)))
		assert.False(t, s.Ended(), "must stay open until DONE or Close")

		out.Write(s.Chunk([]byte(`[DONE]`)))
		assert.True(t, s.Ended())

		require.NotNil(t, s.Usage())
		assert.Equal(t, int64(18), s.Usage().PromptTokens)
		assert.Equal(t, int64(5), s.Usage().CompletionTokens)
		assert.Equal(t, int64(6), s.Usage().Cached())
		assert.Equal(t, int64(2), s.Usage().Reasoning())

		events := parseSSEEvents(t, out.String())
		require.GreaterOrEqual(t, len(events), 2)
		assert.Equal(t, "message_delta", events[len(events)-2]["type"])
		assert.Equal(t, map[string]any{
			"input_tokens":            12.0,
			"output_tokens":           5.0,
			"cache_read_input_tokens": 6.0,
		}, events[len(events)-2]["usage"])
		assert.Equal(t, "message_stop", events[len(events)-1]["type"])
	})

	t.Run("trailing zero usage does not clobber real usage", func(t *testing.T) {
		t.Parallel()

		s := claude.NewFromChatStream("msg_2", "gpt")
		_ = s.Chunk([]byte(`{"id":"chatcmpl-2","choices":[{"index":0,"delta":{"content":"hi"},` +
			`"finish_reason":"stop"}],"usage":{"prompt_tokens":18,"completion_tokens":5}}`))
		_ = s.Chunk([]byte(`{"id":"chatcmpl-2","choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0}}`))
		tail := s.Chunk([]byte(`[DONE]`))

		require.NotNil(t, s.Usage())
		assert.Equal(t, int64(18), s.Usage().PromptTokens)
		assert.Equal(t, int64(5), s.Usage().CompletionTokens)

		events := parseSSEEvents(t, string(tail))
		require.Len(t, events, 2)
		assert.Equal(t, map[string]any{"input_tokens": 18.0, "output_tokens": 5.0}, events[0]["usage"])
	})

	t.Run("no usage at all leaves Usage nil", func(t *testing.T) {
		t.Parallel()

		s := claude.NewFromChatStream("msg_3", "gpt")
		_ = s.Chunk([]byte(`{"id":"chatcmpl-3","choices":[{"index":0,"delta":{"content":"hi"}}]`))
		_ = s.Chunk([]byte(`{"id":"chatcmpl-3","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`))
		_ = s.Chunk([]byte(`[DONE]`))

		assert.True(t, s.Finished())
		assert.True(t, s.Ended())
		assert.Nil(t, s.Usage())
	})
}
