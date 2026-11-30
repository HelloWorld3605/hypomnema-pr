package workertools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
)

// reply is the result of call id, skipping the progress notifications of a
// waiting ask; it fails when none came within d, as a worker's ask that
// waits for ever would.
func (c *client) reply(id int, d time.Duration) (string, bool) {
	c.t.Helper()

	got := make(chan map[string]any, 1)

	go func() {
		for c.out.Scan() {
			var msg map[string]any
			if err := json.Unmarshal(c.out.Bytes(), &msg); err != nil {
				continue
			}

			if msg["method"] == "notifications/progress" {
				continue
			}

			got <- msg

			return
		}
	}()

	select {
	case msg := <-got:
		require.InDelta(c.t, id, msg["id"], 0)

		result, ok := msg["result"].(map[string]any)
		require.True(c.t, ok, "a result: %v", msg)

		isError, _ := result["isError"].(bool)

		return text(c.t, msg), isError
	case <-time.After(d):
		require.FailNow(c.t, "the ask did not return", "no result within %s", d)

		return "", false
	}
}

// vietnamese is n characters of Vietnamese text, each of them several bytes
// in UTF-8, so a limit counted in bytes and one counted in characters differ.
func vietnamese(n int) string {
	const sentence = "Chạy lại kiểm thử trên máy chủ rồi báo kết quả. "

	s := strings.Repeat(sentence, n/utf8.RuneCountInString(sentence)+1)

	return string([]rune(s)[:n])
}

// Scenario: issue #1518. A worker asks a question longer than the control
// plane keeps (two workers sent about 5,000 and 6,000 characters on
// 2026-11-30). The ask returns an error at once, naming the limit so the
// worker can shorten or split the question, and nothing is asked. The limit
// counts characters as the control plane does (utf8.RuneCountInString in
// orchestration's validPart): Vietnamese text of exactly the limit, which
// is more bytes than that, is asked and waits for its answer.
func TestAQuestionOverTheLimitFailsTheAskAtOnce(t *testing.T) {
	t.Parallel()

	long := vietnamese(4001)
	require.Greater(t, len(long), 5000, "the text is longer in bytes than in characters")

	// A decision after the first is asked only of a control plane that keeps several (issue #1219).
	parts := t.TempDir()
	require.NoError(t, bridge.EnableQuestionParts(parts))

	cases := map[string]map[string]any{
		"a question": {"question": long},
		"a decision": {"questions": []any{
			map[string]any{"header": "Plan", "question": "Which plan?", "options": []string{"A", "B"}},
			map[string]any{"header": "Script", "question": long},
		}},
		"an option's description": {"question": "Which?", "options": []any{
			map[string]any{"label": "A", "description": long}, "B",
		}},
	}

	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newClientIn(t, t.TempDir())
			if _, ok := args["questions"]; ok {
				c = newClientIn(t, parts)
			}

			c.send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
				"name": "ask", "arguments": args,
			}})

			reply, isError := c.reply(1, 5*time.Second)
			assert.True(t, isError, reply)
			assert.Contains(t, reply, "4001 characters")
			assert.Contains(t, reply, "at most 4000 characters")

			qs, err := bridge.Questions(c.dir)
			require.NoError(t, err)
			assert.Empty(t, qs, "a refused question is not asked")
		})
	}

	c := newClient(t)
	c.send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{
		"name": "ask", "arguments": map[string]any{"question": vietnamese(4000)},
	}})

	var qs []bridge.Question

	require.Eventually(t, func() bool {
		qs, _ = bridge.Questions(c.dir)

		return len(qs) == 1
	}, 5*time.Second, 10*time.Millisecond, "a question of exactly the limit is asked")
	assert.Equal(t, 4000, utf8.RuneCountInString(qs[0].Ask.Text))

	require.NoError(t, bridge.Answer(c.dir, qs[0].Seq, "đồng ý"))

	reply, isError := c.reply(2, 5*time.Second)
	assert.False(t, isError)
	assert.Equal(t, "The answer: đồng ý", reply)
}

// Scenario: issue #1518. The control plane refuses a question for good, for
// whatever reason; its refusal may be recorded before the relay marks the
// question as sent (issue #1506). The waiting ask ends with the reason, as an
// error, and a later question is asked and answered as before.
func TestARefusedQuestionEndsTheAskWithItsReason(t *testing.T) {
	t.Parallel()

	c := newClient(t)
	c.send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": "ask", "arguments": map[string]any{"question": "deploy now?"},
	}})

	var qs []bridge.Question

	require.Eventually(t, func() bool {
		qs, _ = bridge.Questions(c.dir)

		return len(qs) == 1
	}, 5*time.Second, 10*time.Millisecond)

	reason := "conflict: dispatch dsp_1 already waits for an answer"
	require.NoError(t, bridge.Reject(c.dir, "rep_1", reason))
	require.NoError(t, bridge.Mark(c.dir, qs[0].Seq, "report", "rep_1"))

	reply, isError := c.reply(1, 5*time.Second)
	assert.True(t, isError)
	assert.Contains(t, reply, reason)
	assert.Contains(t, reply, "ask again")

	c.send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{
		"name": "ask", "arguments": map[string]any{"question": "deploy after the review?"},
	}})
	require.Eventually(t, func() bool {
		qs, _ = bridge.Questions(c.dir)

		return len(qs) == 2
	}, 5*time.Second, 10*time.Millisecond)

	later := qs[0]
	if later.Ask.Text != "deploy after the review?" {
		later = qs[1]
	}

	require.NoError(t, bridge.Mark(c.dir, later.Seq, "report", "rep_2"))
	require.NoError(t, bridge.Answer(c.dir, later.Seq, "yes"))

	reply, isError = c.reply(2, 5*time.Second)
	assert.False(t, isError)
	assert.Equal(t, "The answer: yes", reply)
}
