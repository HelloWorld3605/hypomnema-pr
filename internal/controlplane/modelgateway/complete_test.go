package modelgateway_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Scenario: the control plane asks a chat model itself, for a meeting's notes (issue #721). The model's next target
// answers when the first is overloaded, as for a client; the call is recorded on the meetings' key, which is made
// once and found again; a provider's refusal comes back as its status and message, and a model the gateway does not
// serve is not found.
func TestTheControlPlaneAsksAChatModelInProcess(t *testing.T) {
	t.Parallel()

	overloaded, _ := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`))
	healthy, got := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, overloaded, healthy)
	ctx := t.Context()

	keyID, err := g.svc.MeetingsKey(ctx)
	require.NoError(t, err)

	again, err := g.svc.MeetingsKey(ctx)
	require.NoError(t, err)
	assert.Equal(t, keyID, again, "one key for the meetings")

	body, err := g.server.Complete(ctx, keyID, []byte(`{"model":"gpt","messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	assert.Equal(t, answer, string(body)) //nolint:testifylint // byte for byte: the answer is passed on, not re-encoded

	_, sent := got.last(t)
	assert.JSONEq(t, `{"model":"up-2","messages":[{"role":"user","content":"hi"}]}`, sent)

	u := g.lastUsage(t)
	assert.Equal(t, keyID, u.KeyID)
	assert.Equal(t, 2, u.Attempts)
	assert.Equal(t, int64(12), u.Tokens.Prompt)
	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)

	refusing, _ := provider(t, plain(http.StatusUnauthorized, `{"error":{"message":"bad key"}}`))
	r := newChatGateway(t, modelgateway.Config{}, refusing)

	_, err = r.server.Complete(ctx, "", []byte(`{"model":"gpt","messages":[]}`))

	var answered *modelgateway.CompletionError
	require.ErrorAs(t, err, &answered)
	assert.Equal(t, http.StatusUnauthorized, answered.Status)
	assert.Equal(t, "bad key", answered.Message)

	_, err = g.server.Complete(ctx, keyID, []byte(`{"model":"nope","messages":[]}`))
	require.ErrorIs(t, err, modelgateway.ErrNotFound)

	_, err = g.server.Complete(ctx, keyID, []byte(`{"model":"gpt","stream":true,"messages":[]}`))
	require.ErrorIs(t, err, modelgateway.ErrInvalid)
}

func TestChatWaitsForHeadersAccordingToTheUpstreamStream(t *testing.T) {
	t.Parallel()

	const streamLimit = 20 * time.Millisecond
	const wholeLimit = 50 * time.Millisecond
	for _, tc := range []struct {
		name, model                  string
		gateway                      func(*testing.T, *httptest.Server) chatGateway
		clientStream, upstreamStream bool
	}{
		{"compatible whole", "gpt", nil, false, false},
		{"compatible stream", "gpt", nil, true, true},
		{"Claude translated", "sol", func(t *testing.T, up *httptest.Server) chatGateway {
			return newClaudeGateway(t, up, &accounts{})
		}, false, true},
		{"Codex translated", "sol", func(t *testing.T, up *httptest.Server) chatGateway {
			return newCodexGateway(t, up, &accounts{})
		}, false, true},
		{"OpenCode chat", "opencode-go/glm-5.3", openCodeFakeChat, false, false},
		{"OpenCode messages", "opencode-go/minimax-m3", openCodeFakeChat, false, true},
		{"OpenCode responses", "opencode-go/gpt-6-luna", openCodeFakeChat, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				upstream, network := pipeProvider(t, func(w http.ResponseWriter, r *http.Request) {
					var body struct{ Stream bool }
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					assert.Equal(t, tc.upstreamStream, body.Stream)
					time.Sleep(30 * time.Millisecond)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, answer)
				})
				var g chatGateway
				if tc.gateway == nil {
					g = newChatGateway(t, modelgateway.Config{}, upstream)
				} else {
					g = tc.gateway(t, upstream)
				}
				g.server.DialProviders(t, network.dial)
				g.server.ShortenProviderHeaderTimeouts(streamLimit, wholeLimit)

				body := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"hello"}]}`,
					tc.model, tc.clientStream)
				started := time.Now()
				if tc.clientStream {
					status, _, _ := g.call(t, g.key, body)
					assert.Equal(t, http.StatusBadGateway, status)
					assert.Equal(t, streamLimit, time.Since(started))

					return
				}

				got, err := g.server.Complete(t.Context(), "", []byte(body))
				if tc.upstreamStream {
					require.ErrorContains(t, err, "no provider")
					assert.Equal(t, streamLimit, time.Since(started))

					return
				}

				require.NoError(t, err, "whole answers should have until the longer response header deadline")
				assert.JSONEq(t, answer, string(got))
			})
		})
	}
}

func openCodeFakeChat(t *testing.T, upstream *httptest.Server) chatGateway {
	t.Helper()

	return newGoGateway(t, &goBackend{Server: upstream}, &accounts{})
}

func TestNotesSchemaIsOmittedForAnUnconfirmedProvider(t *testing.T) {
	t.Parallel()

	upstream, got := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, upstream)
	const prompt = `"messages":[{"role":"user","content":"write notes as JSON"}]`
	_, err := g.server.Complete(t.Context(), "", []byte(`{"model":"gpt",`+prompt+`}`))
	require.NoError(t, err)
	_, before := got.last(t)
	_, err = g.server.CompleteWithOptionalSchema(t.Context(), "", []byte(`{"model":"gpt",`+prompt+`,
  "response_format":{"type":"json_schema","json_schema":{"name":"meeting_notes","schema":{"type":"object"}}}}`))
	require.NoError(t, err)
	_, after := got.last(t)
	assert.Equal(t, before, after, "the upstream must receive the same bytes as the prompt-only request")
}

func TestNotesSchemaReachesTheConfirmedClaudeTargetThroughAnAlias(t *testing.T) {
	t.Parallel()

	upstream, got := claudeBackend(t, stream(claudeHello...))
	g := newClaudeGateway(t, upstream, &accounts{})

	body := []byte(`{"model":"sol","messages":[{"role":"user","content":"write notes as JSON"}],
  "response_format":{"type":"json_schema","json_schema":{"name":"meeting_notes","schema":{"type":"object"}}}}`)
	_, err := g.server.CompleteWithOptionalSchema(t.Context(), "", body)
	require.NoError(t, err)

	_, sent := got.last(t)
	var native struct {
		Model        string
		OutputConfig json.RawMessage `json:"output_config"`
	}
	require.NoError(t, json.Unmarshal([]byte(sent), &native))
	assert.Equal(t, "claude-sonnet-5-5", native.Model)
	assert.JSONEq(t, `{"format":{"type":"json_schema","schema":{"type":"object"}}}`, string(native.OutputConfig))
}
