package modelgateway_test

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// inTurn serves the handlers in turn, the last one for every request after them.
func inTurn(handlers ...http.HandlerFunc) http.HandlerFunc {
	var n atomic.Int64

	return func(w http.ResponseWriter, r *http.Request) {
		i := min(int(n.Add(1))-1, len(handlers)-1)
		handlers[i](w, r)
	}
}

var emptyGeminiAnswer = event(`{"response":{"candidates":[{"content":{"role":"model","parts":[]},` +
	`"finishReason":"STOP"}]}}`)

// Scenario (issue #2223): Gemini signs its reasoning before a tool call. The gateway keeps the signature by the call's
// id and sends it back with the call when the client replays its history; a second call of the answer with no
// signature of its own takes the last one, as 9router-go does. A call the gateway never saw keeps the sentinel.
func TestAToolCallsThoughtSignatureIsSentBackWithItsHistory(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, inTurn(
		stream(event(`{"response":{"candidates":[{"content":{"role":"model","parts":[`+
			`{"text":"thinking","thought":true},`+
			`{"functionCall":{"id":"c1","name":"read","args":{}},"thoughtSignature":"sig-A"},`+
			`{"functionCall":{"id":"c2","name":"read","args":{}}}]},"finishReason":"STOP"}]}}`)),
		stream(geminiEvents...),
	))
	g := newAntigravityGateway(t, backend, &googleAccount{})

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"finish_reason":"tool_calls"`)

	replay := func(firstID string) []any {
		t.Helper()

		status, _, body := g.call(t, g.key, `{"model":"flash","messages":[{"role":"user","content":"hi"},`+
			`{"role":"assistant","content":null,"tool_calls":[`+
			`{"id":"`+firstID+`","type":"function","function":{"name":"read","arguments":"{}"}},`+
			`{"id":"c2","type":"function","function":{"name":"read","arguments":"{}"}}]},`+
			`{"role":"tool","tool_call_id":"`+firstID+`","content":"a"},{"role":"tool","tool_call_id":"c2","content":"b"}],`+
			`"tools":[{"type":"function","function":{"name":"read"}}]}`)
		require.Equal(t, http.StatusOK, status, body)

		_, sent := got.last(t)

		var envelope struct {
			Request struct {
				Contents []struct {
					Role  string           `json:"role"`
					Parts []map[string]any `json:"parts"`
				} `json:"contents"`
			} `json:"request"`
		}

		require.NoError(t, json.Unmarshal([]byte(sent), &envelope))
		require.GreaterOrEqual(t, len(envelope.Request.Contents), 2)

		model := envelope.Request.Contents[1]
		require.Equal(t, "model", model.Role)
		require.Len(t, model.Parts, 2)

		return []any{model.Parts[0]["thoughtSignature"], model.Parts[1]["thoughtSignature"]}
	}

	assert.Equal(t, []any{"sig-A", "sig-A"}, replay("c1"), "each call carries the signature Gemini gave it")
	assert.Equal(t, []any{"skip_thought_signature_validator", "sig-A"}, replay("unknown"),
		"a call never seen carries the sentinel when it opens the turn")
}

// Scenario (issue #2223): Gemini ends an answer with nothing in it. The client does not get an empty stop: the request
// is sent again on the same account, which does not cool, and the client gets the next answer. An answer that stays
// empty, as a malformed call, ends after three more tries with a 502 the client can see.
func TestAnEmptyAnswerIsSentAgainOnTheSameAccount(t *testing.T) {
	t.Parallel()

	backend, got := cloudCode(t, inTurn(stream(emptyGeminiAnswer), stream(geminiEvents...)))
	account := &googleAccount{}
	g := newAntigravityGateway(t, backend, account)
	g.server.ShortenAntigravityRetries(time.Millisecond)

	status, _, body := g.call(t, g.key, askFlash+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"content":"hel"`)
	assert.Equal(t, 2, got.calls())

	until, _ := account.parked()
	assert.True(t, until.IsZero(), "an empty answer does not cool the account")

	malformed, gotMalformed := cloudCode(t, stream(event(`{"response":{"candidates":[{"content":{"parts":[]},`+
		`"finishReason":"MALFORMED_FUNCTION_CALL"}]}}`)))
	stuckAccount := &googleAccount{}
	stuck := newAntigravityGateway(t, malformed, stuckAccount)
	stuck.server.ShortenAntigravityRetries(time.Millisecond)

	status, _, body = stuck.call(t, stuck.key, askFlash+`}`)
	assert.NotEqual(t, http.StatusOK, status, "never an empty stop: %s", body)
	assert.Equal(t, 4, gotMalformed.calls(), "the first try and three more")

	until, _ = stuckAccount.parked()
	assert.False(t, until.IsZero(), "an answer that stays empty cools the account, as any other failure")
}

// Scenario (issue #2223): Google answers a 500 naming one of its passing serving errors. The request is sent again on
// the same account before the account cools; a 500 that lasts cools the account after three more tries, as before. A
// bare 503 is not sent again.
func TestAPassingServerErrorIsSentAgainOnTheSameAccount(t *testing.T) {
	t.Parallel()

	internal := plain(http.StatusInternalServerError,
		`{"error":{"code":500,"status":"INTERNAL","message":"TPU device returned error"}}`)

	backend, got := cloudCode(t, inTurn(internal, stream(geminiEvents...)))
	account := &googleAccount{}
	g := newAntigravityGateway(t, backend, account)
	g.server.ShortenAntigravityRetries(time.Millisecond)

	status, _, body := g.call(t, g.key, askFlash+`}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"content":"hello"`)
	assert.Equal(t, 2, got.calls())

	until, _ := account.parked()
	assert.True(t, until.IsZero(), "a 500 that passed does not cool the account")

	broken, gotBroken := cloudCode(t, internal)
	down := &googleAccount{}
	failing := newAntigravityGateway(t, broken, down)
	failing.server.ShortenAntigravityRetries(time.Millisecond)

	status, _, body = failing.call(t, failing.key, askFlash+`}`)
	assert.Equal(t, http.StatusInternalServerError, status, body)
	assert.Equal(t, 4, gotBroken.calls(), "the first try and three more")

	until, _ = down.parked()
	assert.False(t, until.IsZero(), "a 500 that lasts cools the account")

	bare, gotBare := cloudCode(t, plain(http.StatusServiceUnavailable, `{"error":{"code":503,"status":"UNAVAILABLE"}}`))
	overloaded := newAntigravityGateway(t, bare, &googleAccount{})
	overloaded.server.ShortenAntigravityRetries(time.Millisecond)

	status, _, body = overloaded.call(t, overloaded.key, askFlash+`}`)
	assert.NotEqual(t, http.StatusOK, status, body)
	assert.Equal(t, 1, gotBare.calls(), "a bare overload moves on at once")
}
