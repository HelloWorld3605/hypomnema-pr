package modelgateway_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// betaIndex returns the wire position of a beta, or -1.
func betaIndex(betas, want string) int {
	for i, beta := range strings.Split(betas, ",") {
		if strings.TrimSpace(beta) == want {
			return i
		}
	}

	return -1
}

func requireBetaOrder(t *testing.T, betas string, want []string) {
	t.Helper()

	previous := -1
	for _, beta := range want {
		index := betaIndex(betas, beta)
		require.NotEqual(t, -1, index, "Anthropic-Beta = %q misses %q", betas, beta)
		require.Greater(t, index, previous, "Anthropic-Beta = %q places %q out of order", betas, beta)

		previous = index
	}
}

func billingTag(t *testing.T, body []byte, key string) string {
	t.Helper()

	var decoded struct {
		System []struct {
			Text string `json:"text"`
		} `json:"system"`
	}

	require.NoError(t, json.Unmarshal(body, &decoded))
	require.NotEmpty(t, decoded.System)

	for _, field := range strings.Split(decoded.System[0].Text, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(field), "=")
		if ok && strings.TrimSpace(name) == key {
			return strings.TrimSpace(value)
		}
	}

	return ""
}

// Scenario: the chat route sends what the ported builder says Claude Code
// sends: a signed billing block with the turn fields, the conditional beta
// list, the first-party completion headers, and continuity across turns.
func TestChatRouteSendsThePortedClaudeCodeRequest(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Request-Id", "req_port_1")
		stream(claudeHello...)(w, r)
	})
	g := newClaudeGateway(t, backend, &accounts{})

	ask := askClaude + `,"stream":true}`

	status, _, body := g.call(t, g.key, ask)
	require.Equal(t, http.StatusOK, status, body)

	headers, sent := got.last(t)
	sentBytes := []byte(sent)

	cch := billingTag(t, sentBytes, "cch")
	assert.Regexp(t, `^[0-9a-f]{5}$`, cch, "the billing block is signed")

	promptID := billingTag(t, sentBytes, "cc_prompt_id")
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, promptID)
	assert.Equal(t, "cli", billingTag(t, sentBytes, "cc_entrypoint"))
	assert.Equal(t, "human", billingTag(t, sentBytes, "cc_turn_origin"))
	assert.Equal(t, "0", billingTag(t, sentBytes, "cc_prompt_index"))
	assert.Equal(t, "1", billingTag(t, sentBytes, "cc_turn_index"))
	assert.Empty(t, billingTag(t, sentBytes, "cc_prev_req"))

	assert.Equal(t, "main", headers.Get("X-Claude-Code-Request-Class"))
	assert.Equal(t, promptID, headers.Get("X-Claude-Code-Prompt-Id"))
	assert.Equal(t, "[]", headers.Get("X-Claude-Code-Sandy-Plover"))
	assert.NotEmpty(t, headers.Get("X-Claude-Code-Session-Id"))
	assert.Equal(t, "gzip, deflate, br, zstd", headers.Get("Accept-Encoding"))
	assert.Equal(t, "application/json", headers.Get("Accept"))

	requireBetaOrder(t, headers.Get("Anthropic-Beta"), []string{
		"claude-code-20250219", "oauth-2025-04-20", "interleaved-thinking-2025-05-14",
		"context-management-2025-06-27", "prompt-caching-scope-2026-01-05",
		"per-turn-control-2026-07-01", "mid-conversation-tool-changes-2026-07-01",
		"thinking-token-count-2026-05-13", "tool-provenance-2026-10-26",
		"mid-conversation-system-clear-at-2026-08-21", "effort-2025-11-24",
		"thinking-binding-controls-2026-08-01", "extended-cache-ttl-2025-04-11",
	})

	// The next turn chains from this answer's request id.
	status, _, body = g.call(t, g.key, ask)
	require.Equal(t, http.StatusOK, status, body)

	_, second := got.last(t)
	assert.NotEqual(t, promptID, billingTag(t, []byte(second), "cc_prompt_id"), "a new prompt starts a new id")
	assert.Equal(t, "1", billingTag(t, []byte(second), "cc_prompt_index"))
	assert.Equal(t, "1", billingTag(t, []byte(second), "cc_turn_index"))
	assert.Equal(t, "req_port_1", billingTag(t, []byte(second), "cc_prev_req"))
}

// Scenario: a confirmed Claude Code client keeps its body and gets the
// first-party fields a gateway-pointed client omits.
func TestMessagesPassthroughCompletesFirstPartyFields(t *testing.T) {
	t.Parallel()

	backend, got, _ := anthropicBackend(t, stream(claudeHello...))
	g := newClaudeGateway(t, backend, &accounts{})

	sessionID := uuid.NewString()
	userID := `{"device_id":"0000000000000000000000000000000000000000000000000000000000000000",` +
		`"account_uuid":"11111111-2222-4333-8444-555555555555","session_id":"` + sessionID + `"}`
	payload := `{"model":"sol","max_tokens":32000,"stream":true,` +
		`"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."}],` +
		`"messages":[{"role":"user","content":"hi"}],` +
		`"metadata":{"user_id":` + jsonString(userID) + `}}`

	headers := []string{
		"X-Api-Key", g.key,
		"User-Agent", "claude-cli/2.1.321 (external, cli)",
		"X-App", "cli",
		"Anthropic-Version", "2023-06-01",
		"Anthropic-Beta", "claude-code-20250219,interleaved-thinking-2025-05-14",
		"X-Claude-Code-Session-Id", sessionID,
	}

	status, _, body := g.send(t, "/v1/messages", payload, headers...)
	require.Equal(t, http.StatusOK, status, body)

	sentHeaders, sent := got.last(t)
	sentBytes := []byte(sent)

	assert.Regexp(t, `^[0-9a-f]{5}$`, billingTag(t, sentBytes, "cch"))
	assert.Equal(t, "cli", billingTag(t, sentBytes, "cc_entrypoint"))
	assert.Regexp(t, `^[0-9a-f-]{36}$`, billingTag(t, sentBytes, "cc_prompt_id"))
	assert.Equal(t, "human", billingTag(t, sentBytes, "cc_turn_origin"))
	assert.Equal(t, "main", sentHeaders.Get("X-Claude-Code-Request-Class"))
	assert.Equal(t, billingTag(t, sentBytes, "cc_prompt_id"), sentHeaders.Get("X-Claude-Code-Prompt-Id"))
	assert.Contains(t, sent, `"diagnostics"`)

	var request map[string]any
	require.NoError(t, json.Unmarshal(sentBytes, &request))
	assert.Contains(t, request, "diagnostics")

	requireBetaOrder(t, sentHeaders.Get("Anthropic-Beta"), []string{
		"claude-code-20250219", "oauth-2025-04-20", "interleaved-thinking-2025-05-14",
		"prompt-caching-scope-2026-01-05", "tool-provenance-2026-10-26",
		"mid-conversation-system-clear-at-2026-08-21", "thinking-binding-controls-2026-08-01",
		"extended-cache-ttl-2025-04-11", "cache-diagnosis-2026-04-07",
	})
}

// Scenario: another client is dressed as Claude Code, signed, with the
// conditional beta list and the caller's unknown beta kept.
func TestMessagesDisguiseSendsThePortedRequest(t *testing.T) {
	t.Parallel()

	backend, got, _ := anthropicBackend(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","content":[{"type":"text","text":"ok"}],` +
			`"usage":{"input_tokens":1,"output_tokens":1}}`))
	})
	g := newClaudeGateway(t, backend, &accounts{})

	status, _, body := g.send(t, "/v1/messages",
		`{"model":"sol","max_tokens":64,"system":"Be brief.","messages":[{"role":"user","content":"hi"}]}`,
		"Authorization", "Bearer "+g.key,
		"Anthropic-Beta", "files-api-2025-04-14",
		"User-Agent", "my-tool/1")
	require.Equal(t, http.StatusOK, status, body)

	headers, sent := got.last(t)
	sentBytes := []byte(sent)

	assert.Regexp(t, `^[0-9a-f]{5}$`, billingTag(t, sentBytes, "cch"))
	assert.Equal(t, "human", billingTag(t, sentBytes, "cc_turn_origin"))
	assert.Equal(t, "main", headers.Get("X-Claude-Code-Request-Class"))
	assert.Contains(t, headers.Get("Anthropic-Beta"), "files-api-2025-04-14", "an unknown caller beta is kept")
	requireBetaOrder(t, headers.Get("Anthropic-Beta"), []string{
		"claude-code-20250219", "oauth-2025-04-20", "interleaved-thinking-2025-05-14",
		"redact-thinking-2026-02-12", "context-management-2025-06-27",
		"prompt-caching-scope-2026-01-05", "effort-2025-11-24",
		"extended-cache-ttl-2025-04-11",
	})

	var request map[string]any
	require.NoError(t, json.Unmarshal(sentBytes, &request))
	assert.NotContains(t, request["system"], "Be brief.")
	assert.Contains(t, sent, "Be brief.", "the caller system moved to the first user turn")
}

func jsonString(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}

	return string(encoded)
}
