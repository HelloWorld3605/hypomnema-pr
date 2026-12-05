package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The tests drive a scripted agy (testdata/fakeagy), as 9router-go's do theirs; the cases are 9router-go's
// (client_test.go, pool_test.go, turn_banner_test.go, turn_model_test.go, mcp_bridge_test.go,
// credentials_atomic_test.go), with Orca's notices and usage reading.

// fakePath is the scripted agy, built once by TestMain.
var fakePath string

// fakeAgy is the scripted agy.
func fakeAgy(t *testing.T) string {
	t.Helper()
	require.NotEmpty(t, fakePath)

	return fakePath
}

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "fakeagy-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	fakePath = filepath.Join(dir, "agy")
	if runtime.GOOS == "windows" {
		fakePath += ".exe"
	}

	//nolint:gosec // The test's own scripted agy.
	build := exec.CommandContext(context.Background(), "go", "build", "-o", fakePath, "./testdata/fakeagy")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building the fake agy: %v: %s\n", err, out)
		os.Exit(1)
	}

	code := m.Run()

	_ = os.RemoveAll(dir)

	os.Exit(code)
}

var creds = Credentials{AccessToken: "a", RefreshToken: "r", Expiry: time.Now().Add(time.Hour)}

// newTestService is a Service over the fake agy in a mode, with a log of what the fake was asked.
func newTestService(t *testing.T, mode string) (*Service, string) {
	t.Helper()

	bin := fakeAgy(t)
	log := filepath.Join(t.TempDir(), "fake.log")

	t.Setenv("FAKE_AGY_MODE", mode)
	t.Setenv("FAKE_AGY_LOG", log)

	s := NewService(t.TempDir(), func() (string, error) { return bin, nil }, nil)
	t.Cleanup(s.Close)

	return s, log
}

func chatBody(t *testing.T, messages ...map[string]any) json.RawMessage {
	t.Helper()

	if len(messages) == 0 {
		messages = []map[string]any{{"role": "user", "content": "hi"}}
	}

	body, err := json.Marshal(map[string]any{"model": "gemini-3.8-flash-high", "messages": messages})
	require.NoError(t, err)

	return body
}

func turnRequest(body json.RawMessage) nodeproto.AgyRequest {
	return nodeproto.AgyRequest{
		Kind: nodeproto.AgyTurn, AccountID: "acc_1", Credentials: creds, Model: "gemini-3.8-flash-high", Body: body,
	}
}

func serve(t *testing.T, s *Service, ctx context.Context, req nodeproto.AgyRequest) []nodeproto.AgyEvent {
	t.Helper()

	var events []nodeproto.AgyEvent

	require.NoError(t, s.Serve(ctx, req, func(ev nodeproto.AgyEvent) error {
		events = append(events, ev)

		return nil
	}))

	return events
}

func texts(events []nodeproto.AgyEvent) string {
	var b strings.Builder

	for _, ev := range events {
		if ev.Kind == nodeproto.AgyText {
			b.WriteString(ev.Text)
		}
	}

	return b.String()
}

func readLog(t *testing.T, path string) string {
	t.Helper()

	b, _ := os.ReadFile(path) //nolint:gosec // the test's own log

	return string(b)
}

func TestServeStreamsATurnAndEndsWithDone(t *testing.T) {
	s, log := newTestService(t, "hello")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	assert.Equal(t, "Hello world", texts(events))
	assert.Equal(t, nodeproto.AgyDone, events[len(events)-1].Kind)
	assert.Contains(t, readLog(t, log), "set_model gemini-3.8-flash-high", "the model is switched, not only named")
	assert.Contains(t, readLog(t, log), "UPDATE=true")
}

// Issue #1996: agy's session/prompt result carries what the turn consumed; the node sends it on the done event.
func TestServeSendsTheTurnsTokensOnDone(t *testing.T) {
	t.Setenv("FAKE_AGY_TURN_USAGE",
		`{"inputTokens":100,"outputTokens":20,"cachedReadTokens":30,"cachedWriteTokens":5,"thoughtTokens":8}`)

	s, _ := newTestService(t, "hello")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	done := events[len(events)-1]
	require.Equal(t, nodeproto.AgyDone, done.Kind)
	assert.Equal(t, &nodeproto.Usage{Input: 100, Output: 20, CacheRead: 30, CacheWrite: 5, Reasoning: 8}, done.Tokens)
}

// An agy that reports no usage keeps the turn untokened.
func TestServeLeavesAnUntokenedTurnWithoutTokens(t *testing.T) {
	s, _ := newTestService(t, "hello")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	assert.Nil(t, events[len(events)-1].Tokens)
}

func TestServeSendsThinkingThenText(t *testing.T) {
	s, _ := newTestService(t, "thinking")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	require.GreaterOrEqual(t, len(events), 3)
	assert.Equal(t, nodeproto.AgyEvent{Kind: nodeproto.AgyThinking, Text: "let me think"}, events[0])
	assert.Equal(t, "PONG", texts(events))
}

// agy reports fatal faults as "⚠" text and end_turn: each becomes a classified failure, and no word of it reaches
// the client as an answer (9router-go TestRunTurnBannerIsError; Orca's notices).
func TestServeTurnsABannerIntoAFailure(t *testing.T) {
	tests := []struct {
		name, banner, kind string
	}{
		{"executor fault", "\n⚠ failed to construct executor: plan model not specified; you must specify a valid model\n",
			nodeproto.AgyErrFailed},
		{"sign-in", "⚠ needs sign-in: run agy to log in", nodeproto.AgyErrAuth},
		{"quota", "⚠ quota exhausted for this account", nodeproto.AgyErrQuota},
		{"individual quota with its reset",
			"⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 2h30m0s.",
			nodeproto.AgyErrQuota},
		{"google ban", "\n⚠ This service has been disabled in this account for violation of Terms of Service. " +
			"Please submit an appeal to continue using this product.\n", nodeproto.AgyErrPolicy},
		{"no license", "⚠ You do not have a valid license of this product.", nodeproto.AgyErrPolicy},
		{"google rpc status", "⚠ UNAUTHENTICATED (code 401): Request had invalid authentication credentials.",
			nodeproto.AgyErrAuth},
		{"resource exhausted", "⚠ RESOURCE_EXHAUSTED (code 429)", nodeproto.AgyErrQuota},
		// A new account Google wants verified (zm, 2026-12-04, issue #2009).
		{"verification", "\n⚠ Verification Required\n", nodeproto.AgyErrVerification},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := newTestService(t, "banner")
			t.Setenv("FAKE_AGY_BANNER", tt.banner)

			events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

			require.Len(t, events, 1, "only the failure: %+v", events)
			require.Equal(t, nodeproto.AgyFailed, events[0].Kind)
			assert.Equal(t, tt.kind, events[0].Error.Kind)
			assert.Contains(t, events[0].Error.Message, strings.TrimSpace(strings.TrimPrefix(
				strings.TrimSpace(tt.banner), "⚠"))[:10])
		})
	}
}

// Real output that mentions a warning or starts with the verification heading still streams.
func TestServeStreamsAnAnswerThatMentionsAWarning(t *testing.T) {
	tests := []struct {
		name, reply string
	}{
		{"warning symbol in prose", "The ⚠ symbol means warning"},
		// Review of PR #2010: a single-line answer that only begins with the notice words must stay text.
		{"verification heading in a sentence", "⚠ Verification Required is the heading in the example."},
		{"multi-line verification prose", "⚠ Verification required to continue\n\nmore prose"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := newTestService(t, "banner")
			t.Setenv("FAKE_AGY_BANNER", tt.reply)

			events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

			assert.Equal(t, tt.reply, texts(events))
			assert.Equal(t, nodeproto.AgyDone, events[len(events)-1].Kind)
		})
	}
}

func TestIsAgentDiagnostic(t *testing.T) {
	tests := []struct {
		text string
		want bool
	}{
		{"⚠ failed to construct executor: plan model not specified", true},
		{"\n⚠ quota exhausted\n", true},
		{"⚠ needs sign-in", true},
		{"⚠ INTERNAL (code 500): backend error", true},
		{"⚠ agent executor error: generating: Error 400, Message: bad, Status: INVALID_ARGUMENT", true},
		{"\n⚠ Verification Required\n", true},
		{"⚠ Verification Required is the heading in the example.", false},
		{"⚠ Verification required to continue\n\nmore prose", false},
		{"Note: ⚠ Verification Required is what agy prints", false},
		{"PONG", false},
		{"The ⚠ symbol means warning", false},
		{"⚠ INTERNAL (code 500): one\n\nsecond paragraph of prose", false},
		{"⚠ HTTP 403 Forbidden", true},
		{"⚠ Note: token count 1403000 exceeded", false},
		{"", false},
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, isAgentDiagnostic(tt.text), tt.text)
	}
}

func TestChunkFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, chunk, wantKind string
	}{
		{"api key not valid", "API key not valid. Please pass a valid API key.", nodeproto.AgyErrFailed},
		{"api key not valid with extra prose", "API key not valid. Please pass a valid API key.\nMore context.", ""},
		{
			"hermes usage limit crlf",
			"Usage Limit Reached\r\n\r\nYou have reached your current quota for this period.",
			nodeproto.AgyErrQuota,
		},
		{
			"hermes usage limit followed by prose paragraph",
			"Usage Limit Reached\n\nYou have reached your current quota for this period.\n\nHere is what that means.",
			"",
		},
		{
			"oversized agent execution error rejected",
			"Agent execution error: Agent execution terminated due to error. " + strings.Repeat("quota ", 400),
			"",
		},
		{
			"mid-sentence agent connection lost rejected",
			"The log showed Agent connection was lost and could not be re-established: EOF",
			"",
		},
		{
			"warning note prose naming quota rejected",
			"⚠ Note: check your quota setting before rerunning.",
			"",
		},
		{
			"warning prose naming resource exhausted rejected",
			"⚠ Your app got RESOURCE_EXHAUSTED; retry in 1m.",
			"",
		},
		{
			"prose starting with agent execution error rejected",
			"Agent execution error: the quota retry is covered by tests.",
			"",
		},
		{"anchored quota exhausted banner", "⚠ quota exhausted for this account", nodeproto.AgyErrQuota},
		{"anchored sign-in banner", "⚠ needs sign-in: run agy to log in", nodeproto.AgyErrAuth},
		{"anchored no-license banner", "⚠ You do not have a valid license of this product.", nodeproto.AgyErrPolicy},
		{"verification notice", "\n⚠ Verification Required\n", nodeproto.AgyErrVerification},
		{"prose starting with verification heading rejected", "⚠ Verification Required is the heading in the example.", ""},
		{
			"context overflow with 429 in token count stays failed",
			"⚠ agent executor error: generating and executing: Error 400, " +
				"Message: The input token count (4291234) exceeds the maximum number of tokens allowed (1048576)., " +
				"Status: INVALID_ARGUMENT",
			nodeproto.AgyErrFailed,
		},
		{
			"context overflow with 401 in token count stays failed",
			"⚠ agent executor error: generating and executing: Error 400, " +
				"Message: The input token count (1040100) exceeds the maximum number of tokens allowed (1048576)., " +
				"Status: INVALID_ARGUMENT",
			nodeproto.AgyErrFailed,
		},
		{
			"context overflow with 403 in token count stays failed",
			"⚠ agent executor error: generating and executing: Error 400, " +
				"Message: The input token count (1403000) exceeds the maximum number of tokens allowed (1048576)., " +
				"Status: INVALID_ARGUMENT",
			nodeproto.AgyErrFailed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := ChunkFailure(tt.chunk)
			if tt.wantKind == "" {
				assert.Nil(t, got)

				return
			}

			require.NotNil(t, got)
			assert.Equal(t, tt.wantKind, got.Kind)
			assert.Contains(t, got.Message, strings.TrimSpace(tt.chunk))
		})
	}
}

func TestIsNoticePrefix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "empty", text: "", want: true},
		{name: "leading spaces", text: "   \t", want: true},
		{name: "first byte of warning sign", text: "\xe2", want: true},
		{name: "two bytes of warning sign", text: "\xe2\x9a", want: true},
		{name: "warning sign alone", text: "⚠", want: true},
		{name: "warning sign with space", text: "⚠ ", want: true},
		{name: "warning sign with executor body", text: "⚠ agent executor error: Error 400", want: true},
		{name: "warning emoji with variation selector rejected", text: "⚠️ Troubleshooting tip", want: false},
		{name: "partial rebuild lead", text: "Agent connection was lost ", want: true},
		{name: "full rebuild notice", text: rebuildFailureNoticePrefix + "stream closed", want: true},
		{name: "partial missing plan model lead", text: "failed to construct executor: ", want: true},
		{name: "ordinary prose", text: "The test failed because a tool returned exit status 1.", want: false},
		{name: "diverged A prose", text: "All tests passed.", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, IsNoticePrefix(tt.text))
		})
	}
}

func TestIsDeferredStatus(t *testing.T) {
	assert.True(t, isDeferredStatus("Checking model and configuration in the background..."))
	assert.True(t, isDeferredStatus("Memeriksa konfigurasi di latar belakang"))
	assert.False(t, isDeferredStatus("The model runs in the background\nand more"))
	assert.False(t, isDeferredStatus("PONG"))
}

// A turn that only says it checks in the background is nudged on the same session.
func TestServeNudgesAStatusOnlyTurn(t *testing.T) {
	s, _ := newTestService(t, "status")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	assert.Equal(t, "the real answer", texts(events))
}

func TestServeFailsATurnThatOnlyEverDefers(t *testing.T) {
	s, _ := newTestService(t, "status-always")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	require.Len(t, events, 1)
	assert.Equal(t, nodeproto.AgyErrStall, events[0].Error.Kind)
}

func TestServeRefusesAModelTheAccountDoesNotOffer(t *testing.T) {
	s, _ := newTestService(t, "unknown-model")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	require.Len(t, events, 1)
	assert.Equal(t, nodeproto.AgyErrNoModel, events[0].Error.Kind)
}

func TestServeRefusesAnAgyOlderThanTheMinimum(t *testing.T) {
	s, _ := newTestService(t, "old")
	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	require.Len(t, events, 1)
	assert.Equal(t, nodeproto.AgyErrUnavailable, events[0].Error.Kind)
	assert.Contains(t, events[0].Error.Message, "older than 1.5.5")
}

func TestServeWithoutAgyIsUnavailable(t *testing.T) {
	s := NewService(t.TempDir(), func() (string, error) { return "", exec.ErrNotFound }, nil)

	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	require.Len(t, events, 1)
	assert.Equal(t, nodeproto.AgyErrUnavailable, events[0].Error.Kind)
}

// A tool agy calls ends the turn as a tool call; the prompt left in agy is canceled.
func TestServeEndsATurnWithAToolCall(t *testing.T) {
	s, log := newTestService(t, "tool")

	body, err := json.Marshal(map[string]any{
		"model":    "gemini-3.8-flash-high",
		"messages": []map[string]any{{"role": "user", "content": "weather?"}},
		"tools": []map[string]any{{"type": "function", "function": map[string]any{
			"name": "get_weather", "parameters": map[string]any{"type": "object"},
		}}},
	})
	require.NoError(t, err)

	events := serve(t, s, t.Context(), turnRequest(body))

	require.Len(t, events, 2, "%+v", events)
	require.Equal(t, nodeproto.AgyToolCall, events[0].Kind)
	assert.Equal(t, "get_weather", events[0].ToolCall.Name)
	assert.JSONEq(t, `{"city":"Hanoi"}`, events[0].ToolCall.Arguments)
	assert.True(t, strings.HasPrefix(events[0].ToolCall.ID, "call_"))
	assert.Equal(t, nodeproto.AgyDone, events[1].Kind)
	assert.Nil(t, events[1].Tokens, "the canceled prompt's answer reports no usage")
	assert.Eventually(t, func() bool { return strings.Contains(readLog(t, log), "cancel s-1") }, 3*time.Second,
		10*time.Millisecond)
}

func toolBody(t *testing.T) json.RawMessage {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"model":    "gemini-3.8-flash-high",
		"messages": []map[string]any{{"role": "user", "content": "weather?"}},
		"tools": []map[string]any{{"type": "function", "function": map[string]any{
			"name": "get_weather", "parameters": map[string]any{"type": "object"},
		}}},
	})
	require.NoError(t, err)

	return body
}

// Issue #2106: the prompt canceled after a tool call is handed to the client answers with what it consumed; that
// usage is the turn's, on its done event.
func TestServeSendsTheUsageOfThePromptCanceledForAToolCall(t *testing.T) {
	t.Setenv("FAKE_AGY_TURN_USAGE",
		`{"inputTokens":100,"outputTokens":20,"cachedReadTokens":30,"cachedWriteTokens":5,"thoughtTokens":8}`)

	s, _ := newTestService(t, "tool")
	events := serve(t, s, t.Context(), turnRequest(toolBody(t)))

	require.Len(t, events, 2, "%+v", events)
	require.Equal(t, nodeproto.AgyToolCall, events[0].Kind)
	require.Equal(t, nodeproto.AgyDone, events[1].Kind)
	assert.Equal(t, &nodeproto.Usage{Input: 100, Output: 20, CacheRead: 30, CacheWrite: 5, Reasoning: 8},
		events[1].Tokens)
}

// Issue #2106: an agy that never answers the canceled prompt does not hold the tool call's turn open; it ends,
// untokened, within the bound.
func TestServeEndsAToolCallsTurnWhenTheCancelIsNotAnswered(t *testing.T) {
	t.Setenv("FAKE_AGY_TURN_USAGE", `{"inputTokens":100,"outputTokens":20}`)
	t.Setenv("FAKE_AGY_IGNORE_CANCEL", "1")

	s, _ := newTestService(t, "tool")

	start := time.Now()
	events := serve(t, s, t.Context(), turnRequest(toolBody(t)))

	require.Len(t, events, 2, "%+v", events)
	require.Equal(t, nodeproto.AgyToolCall, events[0].Kind)
	require.Equal(t, nodeproto.AgyDone, events[1].Kind)
	assert.Nil(t, events[1].Tokens)
	assert.Less(t, time.Since(start), 10*time.Second)
}

// A tool called again with other arguments in a later round is a new call to the client, not the earlier result
// of the same tool name (#1969).
func TestServeReturnsARepeatedToolCallToTheClient(t *testing.T) {
	s, _ := newTestService(t, "tool")

	body, err := json.Marshal(map[string]any{
		"model": "gemini-3.8-flash-high",
		"messages": []map[string]any{
			{"role": "user", "content": "weather?"},
			{"role": "assistant", "content": nil, "tool_calls": []map[string]any{{
				"id": "call_1", "type": "function",
				"function": map[string]any{"name": "get_weather", "arguments": `{"city":"Paris"}`},
			}}},
			{"role": "tool", "tool_call_id": "call_1", "content": "sunny"},
		},
		"tools": []map[string]any{{"type": "function", "function": map[string]any{"name": "get_weather"}}},
	})
	require.NoError(t, err)

	events := serve(t, s, t.Context(), turnRequest(body))

	require.Len(t, events, 2, "%+v", events)
	require.Equal(t, nodeproto.AgyToolCall, events[0].Kind)
	assert.Equal(t, "get_weather", events[0].ToolCall.Name)
	assert.JSONEq(t, `{"city":"Hanoi"}`, events[0].ToolCall.Arguments)
	assert.NotEqual(t, "call_1", events[0].ToolCall.ID)
}

// A turn in which agy starts one of its own tools ends with an error.
func TestServeEndsATurnWhenAgyRunsItsOwnTool(t *testing.T) {
	s, log := newTestService(t, "native")

	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	require.NotEmpty(t, events)
	last := events[len(events)-1]
	require.NotNil(t, last.Error, "%+v", events)
	assert.Contains(t, last.Error.Message, "own tools")
	assert.NotContains(t, texts(events), "ran it")
	assert.Contains(t, readLog(t, log), "--agent hypomnema-relay")
}

// Only an MCP call is the client's: the title is compared whole, so a client tool named like a native kind does not
// let agy's own read through, and the flat update shape is read too.
func TestNativeToolStarted(t *testing.T) {
	bridge := &MCPBridge{tools: []MCPTool{{Name: "read"}, {Name: "bash"}}}

	for name, tc := range map[string]struct {
		params string
		native bool
	}{
		"native read, client tool named read": {`{"update":{"sessionUpdate":"tool_call","kind":"read","title":"Read file: /etc/passwd"}}`, true},
		"flat native execute":                 {`{"sessionUpdate":"tool_call","kind":"execute","title":"Run command: ls"}`, true},
		"mcp call_mcp_tool":                   {`{"update":{"sessionUpdate":"tool_call","kind":"read","title":"call_mcp_tool"}}`, false},
		"mcp ide-tools title":                 {`{"update":{"sessionUpdate":"tool_call","kind":"execute","title":"mcp_ide-tools_bash"}}`, false},
		"mcp ide-tools Run title":             {`{"update":{"sessionUpdate":"tool_call","kind":"read","title":"Run mcp_ide-tools_read"}}`, false},
		"title is the client tool":            {`{"update":{"sessionUpdate":"tool_call","kind":"read","title":"read"}}`, false},
		"kind other":                          {`{"update":{"sessionUpdate":"tool_call","kind":"other","title":"x"}}`, false},
		"payload names a tool, title not":     {`{"update":{"kind":"execute","title":"Run: bash -c ls","rawInput":{"name":"bash"}}}`, true},
	} {
		assert.Equal(t, tc.native, nativeToolStarted(json.RawMessage(tc.params), bridge), name)
	}
}

// After a turn the worker stays and a session is prepared: the next turn is served by it, on a new session.
func TestPoolReusesWorkerAndSession(t *testing.T) {
	s, log := newTestService(t, "pool")

	first := texts(serve(t, s, t.Context(), turnRequest(chatBody(t))))

	require.Eventually(t, func() bool {
		s.pool.mu.Lock()
		defer s.pool.mu.Unlock()

		for _, e := range s.pool.entries {
			if e.sid != "" && !e.inUse {
				return true
			}
		}

		return false
	}, 3*time.Second, 10*time.Millisecond)

	second := texts(serve(t, s, t.Context(), turnRequest(chatBody(t))))

	assert.Equal(t, "OK:s-1", first)
	assert.Equal(t, "OK:s-2", second)
	assert.Equal(t, 1, strings.Count(readLog(t, log), "start acp"), "one agy process")
}

// A refreshed token pair replaces the worker that read the old one.
func TestPoolReplacesAWorkerWhoseCredentialsChanged(t *testing.T) {
	s, log := newTestService(t, "pool")

	serve(t, s, t.Context(), turnRequest(chatBody(t)))

	req := turnRequest(chatBody(t))
	req.Credentials = Credentials{AccessToken: "b", RefreshToken: "r2", Expiry: time.Now().Add(time.Hour)}
	serve(t, s, t.Context(), req)

	assert.Equal(t, 2, strings.Count(readLog(t, log), "start acp"))

	token, err := os.ReadFile(filepath.Join(s.Home, "acc_1", ".gemini", "antigravity-cli", "antigravity-oauth-token"))
	require.NoError(t, err)
	assert.Contains(t, string(token), `"access_token":"b"`)
}

// The control plane leaving cancels the prompt and keeps the worker.
func TestServeCancelledKeepsTheWorker(t *testing.T) {
	s, log := newTestService(t, "slow")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := s.Serve(ctx, turnRequest(chatBody(t)), func(ev nodeproto.AgyEvent) error {
		if ev.Kind == nodeproto.AgyText {
			cancel()
		}

		return nil
	})

	require.ErrorIs(t, err, context.Canceled)
	assert.Eventually(t, func() bool { return strings.Contains(readLog(t, log), "cancel s-1") }, 3*time.Second,
		10*time.Millisecond)

	s.pool.mu.Lock()
	workers := len(s.pool.entries)
	s.pool.mu.Unlock()
	assert.Equal(t, 1, workers)
}

// Two turns of one account sent at once are both served, one after the other on the account's one worker.
func TestServeRunsTwoTurnsOfOneAccountAtOnce(t *testing.T) {
	s, log := newTestService(t, "echo")

	var wg sync.WaitGroup

	got := make([]string, 2)

	for i := range 2 {
		wg.Go(func() {
			got[i] = texts(serve(t, s, t.Context(), turnRequest(chatBody(t, map[string]any{
				"role": "user", "content": fmt.Sprintf("turn-%d", i),
			}))))
		})
	}

	wg.Wait()

	assert.Contains(t, got[0], "turn-0")
	assert.Contains(t, got[1], "turn-1")
	assert.Equal(t, 1, strings.Count(readLog(t, log), "start acp"))
}

func TestLaunchIsolatesTheAccountsHome(t *testing.T) {
	s, log := newTestService(t, "hello")
	t.Setenv("GEMINI_API_KEY", "secret-1")
	t.Setenv("GOOGLE_API_KEY", "secret-2")

	serve(t, s, t.Context(), turnRequest(chatBody(t)))

	line := readLog(t, log)
	home := filepath.Join(s.Home, "acc_1")
	assert.Contains(t, line, "start acp --gemini-dir "+filepath.Join(home, ".gemini")+
		" --app-data-dir antigravity-cli --agent hypomnema-relay --dangerously-skip-permissions --log-file "+
		filepath.Join(home, "acp.log")+" HOME="+home)
	assert.Contains(t, line, "GEMINI_API_KEY= ")
	assert.Contains(t, line, "SSH_CONNECTION=127.0.0.1 0 127.0.0.1 22")

	spec := launchSpec("agy", &AccountDir{Root: home})
	for _, e := range spec.env {
		assert.False(t, strings.HasPrefix(e, "GOOGLE_API_KEY="), e)
	}
}

func TestWriteCredentials(t *testing.T) {
	dir, err := NewAccountDir(filepath.Join(t.TempDir(), "acct"))
	require.NoError(t, err)

	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	require.NoError(t, dir.WriteCredentials(Credentials{
		AccessToken: "a", RefreshToken: "r", Expiry: now.Add(time.Hour),
	}, now))

	path := filepath.Join(dir.Root, ".gemini", "antigravity-cli", "antigravity-oauth-token")

	info, err := os.Stat(path)
	require.NoError(t, err)

	if runtime.GOOS != "windows" {
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}

	data, err := os.ReadFile(path) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	assert.JSONEq(t, `{"token":{"access_token":"a","token_type":"Bearer","refresh_token":"r",`+
		`"expiry":"2026-12-04T11:00:00Z","expires_in":3600},"auth_method":"consumer"}`, string(data))

	state, err := os.ReadFile(filepath.Join(dir.Root, ".gemini", "antigravity-cli", "cache", "acp-auth-state.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"methodId":"oauth-personal"}`, string(state))

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)

	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), ".tmp-"), "temp file left: %s", e.Name())
	}

	require.NoError(t, dir.Clear())

	_, err = os.Stat(path)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestBuildPromptFoldsTheConversation(t *testing.T) {
	blocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{
		{Role: "system", Content: json.RawMessage(`"be terse"`)},
		{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"hi"},{"type":"image_url"}]`)},
		{Role: "tool", ToolCallID: "call_1", Content: json.RawMessage(`"result"`)},
	}}, true)

	require.Len(t, blocks, 1)

	for _, want := range []string{"[Hypomnema gateway instruction]", "[System]\nbe terse",
		"[User]\nhi\n[image omitted: inline base64 data URL required]",
		`<message role="tool" tool_call_id="call_1" name="">`, "\nresult\n</message>", continuationInstruction} {
		assert.Contains(t, blocks[0].Text, want)
	}
}

// tinyPNG builds a deterministic 2x2 PNG in memory (no real images of people) and returns its standard base64.
func tinyPNG(t *testing.T, c color.RGBA) string {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := range 2 {
		for x := range 2 {
			img.SetRGBA(x, y, c)
		}
	}

	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))

	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// Text-only chats stay byte-identical to main before image prompt blocks (issue #2056).
func TestBuildPromptTextOnlyGolden(t *testing.T) {
	req := &ChatRequest{Messages: []ChatMessage{
		{Role: "system", Content: json.RawMessage(`"be terse"`)},
		{Role: "user", Content: json.RawMessage(`"hello"`)},
		{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"part1"},{"type":"text","text":"part2"}]`)},
		{
			Role:    "assistant",
			Content: json.RawMessage(`null`),
			ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function",` +
				`"function":{"name":"get_weather","arguments":"{\"city\":\"Hanoi\"}"}}]`),
		},
		{Role: "tool", ToolCallID: "call_1", Content: json.RawMessage(`"sunny"`)},
		{Role: "user", Content: json.RawMessage(`"thanks"`)},
	}}

	want := gatewayPreamble + "\n\n" +
		"\n\n[System]\nbe terse" +
		"\n\n[User]\nhello" +
		"\n\n[User]\npart1part2" +
		"\n\n[Assistant]\n\n<tool_call id=\"call_1\" name=\"get_weather\">{\"city\":\"Hanoi\"}</tool_call>" +
		"\n\n<message role=\"tool\" tool_call_id=\"call_1\" name=\"get_weather\">\nsunny\n</message>" +
		"\n\n[User]\nthanks" +
		"\n\n" + continuationInstruction

	for _, acceptsImages := range []bool{false, true} {
		blocks := BuildPrompt(req, acceptsImages)

		require.Len(t, blocks, 1)
		assert.Equal(t, PromptBlock{Type: "text", Text: want}, blocks[0])

		raw, err := json.Marshal(blocks)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), `"data"`)
		assert.NotContains(t, string(raw), `"mimeType"`)
	}
}

func TestBuildPromptImageEdgeCases(t *testing.T) {
	pngB64 := tinyPNG(t, color.RGBA{R: 120, G: 200, A: 255})

	t.Run("image-only user message is kept", func(t *testing.T) {
		blocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + pngB64 + `"}}]`),
		}}}, true)

		require.Len(t, blocks, 3)
		assert.Contains(t, blocks[0].Text, "[User]\n")
		assert.Equal(t, PromptBlock{Type: "image", Data: pngB64, MimeType: "image/png"}, blocks[1])
		assert.Contains(t, blocks[2].Text, continuationInstruction)
	})

	t.Run("unsupported MIME and remote URL emit markers", func(t *testing.T) {
		svgB64 := base64.StdEncoding.EncodeToString([]byte("<svg/>"))
		blocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{{
			Role: "user",
			Content: json.RawMessage(`[` +
				`{"type":"image_url","image_url":{"url":"data:image/svg+xml;base64,` + svgB64 + `"}},` +
				`{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}` +
				`]`),
		}}}, true)

		require.Len(t, blocks, 1)
		assert.Contains(t, blocks[0].Text, "[unsupported image: image/svg+xml]")
		assert.Contains(t, blocks[0].Text, "[image omitted: inline base64 data URL required]")
	})

	t.Run("exact MaxInlineImage boundary is accepted and +1 byte is omitted", func(t *testing.T) {
		atLimit := base64.StdEncoding.EncodeToString(make([]byte, agenttool.MaxInlineImage))
		okBlocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + atLimit + `"}}]`),
		}}}, true)
		require.Len(t, okBlocks, 3)
		assert.Equal(t, "image", okBlocks[1].Type)

		overLimit := base64.StdEncoding.EncodeToString(make([]byte, agenttool.MaxInlineImage+1))
		overBlocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"image_url","image_url":{"url":"data:image/png;base64,` + overLimit + `"}}]`),
		}}}, true)
		require.Len(t, overBlocks, 1)
		assert.Contains(t, overBlocks[0].Text, "[image omitted: larger than 5 MiB]")
	})

	t.Run("Anthropic base64 image block in tool result is delivered", func(t *testing.T) {
		blocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{{
			Role:       "tool",
			ToolCallID: "call_9",
			Name:       "device_screen",
			Content: json.RawMessage(`[` +
				`{"type":"text","text":"screen"},` +
				`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + pngB64 + `"}}` +
				`]`),
		}}}, true)

		require.Len(t, blocks, 3)
		assert.Contains(t, blocks[0].Text,
			`[Images delivered in the matching <tool_result id="call_9" name="device_screen"> prompt block]`)
		assert.Equal(t, PromptBlock{Type: "image", Data: pngB64, MimeType: "image/png"}, blocks[1])
		assert.Contains(t, blocks[2].Text, "</tool_result>")
	})

	t.Run("two tool results keep first result image before second result", func(t *testing.T) {
		blocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{
			{Role: "user", Content: json.RawMessage(`"check screen and file"`)},
			{
				Role: "assistant",
				ToolCalls: json.RawMessage(`[` +
					`{"id":"toolu_1","type":"function","function":{"name":"screenshot","arguments":"{}"}},` +
					`{"id":"toolu_2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"}}` +
					`]`),
			},
			{
				Role:       "tool",
				ToolCallID: "toolu_1",
				Content: json.RawMessage(`[` +
					`{"type":"text","text":"captured screen"},` +
					`{"type":"image_url","image_url":{"url":"data:image/png;base64,` + pngB64 + `"}}` +
					`]`),
			},
			{Role: "tool", ToolCallID: "toolu_2", Content: json.RawMessage(`"second tool result"`)},
		}}, true)

		require.Len(t, blocks, 3)
		assert.Contains(t, blocks[0].Text, `<message role="tool" tool_call_id="toolu_1" name="screenshot">`)
		assert.Contains(t, blocks[0].Text,
			`[Images delivered in the matching <tool_result id="toolu_1" name="screenshot"> prompt block]`)
		assert.Contains(t, blocks[0].Text, `<tool_result id="toolu_1" name="screenshot">`)
		assert.NotContains(t, blocks[0].Text, `<message role="tool" tool_call_id="toolu_2"`,
			"first tool image must appear before the second tool result")
		assert.NotContains(t, blocks[0].Text, "second tool result")
		assert.Equal(t, PromptBlock{Type: "image", Data: pngB64, MimeType: "image/png"}, blocks[1])
		assert.Contains(t, blocks[2].Text, "</tool_result>")
		assert.Contains(t, blocks[2].Text, `<message role="tool" tool_call_id="toolu_2" name="read_file">`)
		assert.Contains(t, blocks[2].Text, "second tool result")
		assert.NotContains(t, blocks[2].Text, "[User]")
	})

	t.Run("tool result newline-joined text with image preserves text boundary", func(t *testing.T) {
		blocks := BuildPrompt(&ChatRequest{Messages: []ChatMessage{{
			Role:       "tool",
			ToolCallID: "toolu_1",
			Name:       "measure",
			Content: json.RawMessage(`[` +
				`{"type":"text","text":"12\n34"},` +
				`{"type":"image_url","image_url":{"url":"data:image/png;base64,` + pngB64 + `"}}` +
				`]`),
		}}}, true)

		require.Len(t, blocks, 3)
		assert.Contains(t, blocks[0].Text, "<message role=\"tool\" tool_call_id=\"toolu_1\" name=\"measure\">\n12\n34\n"+
			`[Images delivered in the matching <tool_result id="toolu_1" name="measure"> prompt block]`)
		assert.NotContains(t, blocks[0].Text, "1234")
		assert.Equal(t, PromptBlock{Type: "image", Data: pngB64, MimeType: "image/png"}, blocks[1])
		assert.Contains(t, blocks[2].Text, "</tool_result>")
	})
}

// Scenario (issue #2056): gateway turns carry user image_url data URLs and tool-result images as ACP image prompt
// blocks in transcript order when agy declares promptCapabilities.image; when the capability is off or an image
// exceeds maxInlineImage (5 MiB), a short text marker replaces it instead of dropping silently.
func TestServeImagesInPromptsAndToolResults(t *testing.T) {
	userPNG := tinyPNG(t, color.RGBA{R: 255, A: 255})
	toolPNG := tinyPNG(t, color.RGBA{B: 255, A: 255})

	chatWithTwoImages := func(toolImageBlock map[string]any) json.RawMessage {
		return chatBody(t,
			map[string]any{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": "check the header"},
					{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + userPNG}},
				},
			},
			map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []map[string]any{{
					"id": "call_1", "type": "function",
					"function": map[string]any{"name": "agent_browser_screenshot", "arguments": `{}`},
				}},
			},
			map[string]any{
				"role":         "tool",
				"tool_call_id": "call_1",
				"content": []map[string]any{
					{"type": "text", "text": "captured viewport"},
					toolImageBlock,
				},
			},
			map[string]any{"role": "user", "content": "compare them"},
		)
	}

	type wireBlock struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Data     string `json:"data"`
		MimeType string `json:"mimeType"`
	}

	runAndDump := func(t *testing.T, body json.RawMessage, capImage string) []wireBlock {
		t.Helper()

		s, _ := newTestService(t, "hello")
		dump := filepath.Join(t.TempDir(), "prompt.json")
		t.Setenv("FAKE_AGY_PROMPT_FILE", dump)
		t.Setenv("FAKE_AGY_CAP_IMAGE", capImage)

		events := serve(t, s, t.Context(), turnRequest(body))
		require.Equal(t, nodeproto.AgyDone, events[len(events)-1].Kind)

		raw, err := os.ReadFile(dump) //nolint:gosec // test output file
		require.NoError(t, err)

		var got []wireBlock
		require.NoError(t, json.Unmarshal(raw, &got))

		return got
	}

	t.Run("capability on delivers user and tool-result images in order", func(t *testing.T) {
		body := chatWithTwoImages(map[string]any{"type": "image", "data": toolPNG, "mimeType": "image/png"})
		got := runAndDump(t, body, "")

		var imgIdx []int
		for i, b := range got {
			if b.Type == "image" {
				imgIdx = append(imgIdx, i)
			}
		}

		require.Len(t, imgIdx, 2, "expected two image blocks, got %+v", got)
		assert.Equal(t, "image/png", got[imgIdx[0]].MimeType)
		assert.Equal(t, userPNG, got[imgIdx[0]].Data)
		assert.Equal(t, "image/png", got[imgIdx[1]].MimeType)
		assert.Equal(t, toolPNG, got[imgIdx[1]].Data)

		// Text around the two images keeps transcript order and omp's reference wording for tool-result images.
		require.Positive(t, imgIdx[0])
		require.Greater(t, imgIdx[1], imgIdx[0]+1)
		require.Less(t, imgIdx[1], len(got)-1)

		before := got[imgIdx[0]-1].Text
		between := got[imgIdx[0]+1].Text
		after := got[imgIdx[1]+1].Text

		assert.Contains(t, before, "[User]\ncheck the header")
		assert.Contains(t, between, `<tool_call id="call_1" name="agent_browser_screenshot">{}</tool_call>`)
		assert.Contains(t, between, `<message role="tool" tool_call_id="call_1" name="agent_browser_screenshot">`)
		assert.Contains(t, between, "captured viewport")
		assert.Contains(t, between,
			`[Images delivered in the matching <tool_result id="call_1" name="agent_browser_screenshot"> prompt block]`)
		assert.Contains(t, between, `<tool_result id="call_1" name="agent_browser_screenshot">`)
		assert.Contains(t, after, "</tool_result>")
		assert.Contains(t, after, "[User]\ncompare them")
		assert.Contains(t, after, continuationInstruction)
	})

	t.Run("capability on also accepts OpenAI image_url in tool results", func(t *testing.T) {
		body := chatWithTwoImages(map[string]any{
			"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + toolPNG},
		})
		got := runAndDump(t, body, "")

		var imgs []wireBlock
		for _, b := range got {
			if b.Type == "image" {
				imgs = append(imgs, b)
			}
		}

		require.Len(t, imgs, 2)
		assert.Equal(t, userPNG, imgs[0].Data)
		assert.Equal(t, toolPNG, imgs[1].Data)
	})

	t.Run("capability off emits two markers and no image blocks", func(t *testing.T) {
		body := chatWithTwoImages(map[string]any{"type": "image", "data": toolPNG, "mimeType": "image/png"})
		got := runAndDump(t, body, "0")

		require.Len(t, got, 1, "expected one folded text block when capability is off, got %+v", got)
		assert.Equal(t, "text", got[0].Type)
		assert.Equal(t, 2, strings.Count(got[0].Text, "[image omitted: model does not support vision]"))
		assert.NotContains(t, got[0].Text, "<tool_result id=")
	})

	t.Run("oversize image becomes a marker instead of an image block", func(t *testing.T) {
		oversize := base64.StdEncoding.EncodeToString(make([]byte, (5<<20)+1))
		body := chatBody(t, map[string]any{
			"role": "user",
			"content": []map[string]any{
				{"type": "text", "text": "huge shot"},
				{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + oversize}},
			},
		})

		got := runAndDump(t, body, "")

		require.Len(t, got, 1, "oversize image must not be emitted as an ACP image block")
		assert.Equal(t, "text", got[0].Type)
		assert.Contains(t, got[0].Text, "[image omitted: larger than 5 MiB]")
	})
}

func TestMCPBridgeCapturesEveryCall(t *testing.T) {
	bridge, err := StartMCPBridge(t.Context(), []MCPTool{
		{Name: "lookup", InputSchema: map[string]any{}}, {Name: "get_weather", InputSchema: map[string]any{}},
	})
	require.NoError(t, err)

	defer bridge.Close() //nolint:errcheck // test

	var dialer net.Dialer

	conn, err := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(bridge.Port())))
	require.NoError(t, err)

	defer conn.Close() //nolint:errcheck // test

	reader := bufio.NewReader(conn)
	nextID := 0

	call := func(method string, params any) map[string]any {
		t.Helper()

		nextID++
		body, _ := json.Marshal( //nolint:errchkjson // test values
			map[string]any{"jsonrpc": "2.0", "id": nextID, "method": method, "params": params})

		_, err := conn.Write(append(body, '\n'))
		require.NoError(t, err)

		line, err := reader.ReadBytes('\n')
		require.NoError(t, err)

		var out map[string]any
		require.NoError(t, json.Unmarshal(line, &out))

		return out
	}

	initRes := call("initialize", map[string]any{"protocolVersion": "2025-11-25"})
	assert.Equal(t, "2025-11-25", initRes["result"].(map[string]any)["protocolVersion"]) //nolint:forcetypeassert // test

	// Notifications have no id and produce no reply; the next request's response still aligns.
	_, err = conn.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}` + "\n"))
	require.NoError(t, err)

	unknown := call("server/discover", map[string]any{})
	assert.EqualValues(t, jsonRPCMethodNotFound,
		unknown["error"].(map[string]any)["code"]) //nolint:forcetypeassert // test

	assert.False(t, bridge.Listed())
	listed := call("tools/list", map[string]any{})
	assert.True(t, bridge.Listed())
	assert.Len(t, listed["result"].(map[string]any)["tools"], 2) //nolint:forcetypeassert // test

	bridge.beginTurn("s-1")

	call("tools/call", map[string]any{
		"name":      "lookup",
		"arguments": map[string]any{"q": "x"},
		"_meta":     map[string]any{"antigravity.google/conversation_id": "s-1"},
	})

	select {
	case c := <-bridge.Calls():
		assert.Equal(t, "lookup", c.Name)
		assert.JSONEq(t, `{"q":"x"}`, string(c.Args))
	case <-time.After(time.Second):
		t.Fatal("the call was not captured")
	}

	call("tools/call", map[string]any{"name": "lookup", "arguments": map[string]any{"q": "y"}})

	select {
	case c := <-bridge.Calls():
		assert.JSONEq(t, `{"q":"y"}`, string(c.Args))
	case <-time.After(time.Second):
		t.Fatal("the repeated call was not captured")
	}

	// A call from another session or after endTurn is rejected and not queued.
	wrongSession := call("tools/call", map[string]any{
		"name":      "lookup",
		"arguments": map[string]any{"q": "stale"},
		"_meta":     map[string]any{"antigravity.google/conversation_id": "s-other"},
	})
	assert.Equal(t, true, wrongSession["result"].(map[string]any)["isError"]) //nolint:forcetypeassert // test

	bridge.endTurn()

	afterTurn := call("tools/call", map[string]any{"name": "lookup", "arguments": map[string]any{"q": "late"}})
	assert.Equal(t, true, afterTurn["result"].(map[string]any)["isError"]) //nolint:forcetypeassert // test
	assert.Empty(t, bridge.Calls())
}

const usageOK = `{"status":"SUCCESS","conversation_id":"","num_turns":0,"command":{"name":"usage","data":` +
	`{"groups":[{"name":"Gemini","buckets":[{"id":"gemini-5h","name":"5 hours","window":"5h",` +
	`"remaining_fraction":0.25,"reset_time":"2026-12-04T15:00:00Z"}]}]}}}`

func TestServeReadsUsage(t *testing.T) {
	s, log := newTestService(t, "hello")
	t.Setenv("FAKE_AGY_USAGE", usageOK)

	req := turnRequest(nil)
	req.Kind = nodeproto.AgyUsage

	events := serve(t, s, t.Context(), req)

	require.Len(t, events, 1)
	assert.Equal(t, nodeproto.AgyUsageRead, events[0].Kind)
	assert.JSONEq(t, usageOK, string(events[0].Usage))
	assert.Contains(t, readLog(t, log), "usage -p /usage --output-format json --print-timeout 20s HOME="+
		filepath.Join(s.Home, "acc_1"))
}

func TestServeReadsAUsageError(t *testing.T) {
	s, _ := newTestService(t, "hello")
	t.Setenv("FAKE_AGY_USAGE", `{"conversation_id":"","status":"ERROR","error":"Eligibility check failed: `+
		`oauth2: \"invalid_grant\" \"Bad Request\"","num_turns":0}`)
	t.Setenv("FAKE_AGY_USAGE_EXIT", "1")

	req := turnRequest(nil)
	req.Kind = nodeproto.AgyUsage

	events := serve(t, s, t.Context(), req)

	require.Len(t, events, 1)
	assert.Equal(t, nodeproto.AgyErrAuth, events[0].Error.Kind)
}

// An agy that answers /usage as a prompt is not read as a quota (Orca's didRunModelTurn).
func TestUsageEnvelopeRefusesAModelTurn(t *testing.T) {
	_, ok := usageEnvelope(`{"status":"SUCCESS","conversation_id":"c-1","num_turns":1,"command":{"name":"usage"}}`)
	assert.False(t, ok)

	got, ok := usageEnvelope("noise\n" + usageOK + "\n")
	assert.True(t, ok)
	assert.JSONEq(t, usageOK, string(got))
}

func TestVersionAtLeast(t *testing.T) {
	assert.True(t, versionAtLeast("1.5.5", "1.5.5"))
	assert.True(t, versionAtLeast("1.5.23", "1.5.5"))
	assert.True(t, versionAtLeast("2.0.0", "1.5.5"))
	assert.False(t, versionAtLeast("1.4.99", "1.5.5"))
	assert.False(t, versionAtLeast("garbage", "1.5.5"))
}

func TestClassifyError(t *testing.T) {
	t.Parallel()

	for msg, want := range map[string]error{
		"401 unauthorized":                 ErrAuth,
		"Error 401: invalid credentials":   ErrAuth,
		"statusCode: 401":                  ErrAuth,
		"quota exhausted 429":              ErrQuota,
		"Error 429: too many requests":     ErrQuota,
		"request failed (code 429)":        ErrQuota,
		"HTTP 403 Forbidden":               ErrPolicy,
		"request failed with status 403":   ErrPolicy,
		"account disabled policy":          ErrPolicy,
		"acp error -32000: Authentication": ErrAuth,
	} {
		require.ErrorIs(t, classifyError(errors.New(msg)), want, msg)
	}

	// Token counts or identifiers embedding 429/401/403 must not be misread as HTTP status codes.
	for _, msg := range []string{
		"Error 400, Message: The input token count (4291234) exceeds the maximum number of tokens allowed (1048576)., Status: INVALID_ARGUMENT",
		"Error 400, Message: The input token count (1042900) exceeds the maximum number of tokens allowed (1048576)., Status: INVALID_ARGUMENT",
		"Error 400, Message: The input token count (401234) exceeds the maximum number of tokens allowed (1048576)., Status: INVALID_ARGUMENT",
		"Error 400, Message: The input token count (1403000) exceeds the maximum number of tokens allowed (1048576)., Status: INVALID_ARGUMENT",
		"Error 400: request id 8429001 failed",
	} {
		orig := errors.New(msg)
		got := classifyError(orig)
		assert.Equal(t, orig, got, msg)
		require.NotErrorIs(t, got, ErrQuota, msg)
		require.NotErrorIs(t, got, ErrAuth, msg)
		require.NotErrorIs(t, got, ErrPolicy, msg)
	}
}

// The updates of a prompt are drained before its answer ends the turn, and none is left for the next turn on the
// same worker (9router-go TestStreamPromptDrainsQueuedNotifications).
func TestStreamPromptDrainsQueuedNotifications(t *testing.T) {
	c := newPipeClient(t, func(id json.RawMessage, prompt string) string {
		b, _ := json.Marshal(prompt)

		var sb strings.Builder

		for range 16 {
			sb.WriteString(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-1",` +
				`"update":{"sessionUpdate":"tool_call_update"}}}` + "\n")
		}

		fmt.Fprintf(&sb, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s-1","update":`+
			`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%s}}}}`+"\n"+
			`{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}`+"\n", b, id)

		return sb.String()
	})

	for i := range 30 {
		want := fmt.Sprintf("turn-%d", i)

		var got strings.Builder

		err := streamPromptOnce(t.Context(), c, "s-1", []PromptBlock{{Type: "text", Text: want}}, nil,
			func(ev TurnEvent) { got.WriteString(ev.Text) })
		require.NoError(t, err)
		require.Equal(t, want, got.String())
		require.Empty(t, c.Notifications())
	}
}

// newPipeClient is a Client whose agent is a function over pipes.
func newPipeClient(t *testing.T, reply func(id json.RawMessage, prompt string) string) *Client {
	t.Helper()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := newClient(&exec.Cmd{}, inW, outR, io.NopCloser(strings.NewReader("")))

	go func() {
		defer outW.Close() //nolint:errcheck // test

		lines := bufio.NewScanner(inR)
		for lines.Scan() {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params struct {
					Prompt []struct {
						Text string `json:"text"`
					} `json:"prompt"`
				} `json:"params"`
			}

			if json.Unmarshal(lines.Bytes(), &req) != nil || req.Method != "session/prompt" {
				continue
			}

			if _, err := outW.Write([]byte(reply(req.ID, req.Params.Prompt[0].Text))); err != nil {
				return
			}
		}
	}()

	go c.readLoop()

	t.Cleanup(func() {
		c.Close()
		_ = inR.Close()
	})

	return c
}

// Review of PR #1889: agy's "You have exhausted your capacity on this model." is Orca's quota notice
// (antigravity-quota-notice.ts, QUOTA_NOTICE_LEAD). It is a quota failure the gateway rests the model on, never an
// answer.
func TestReviewAgyCapacityBanner(t *testing.T) {
	for _, banner := range []string{
		"⚠ You have exhausted your capacity on this model.",
		"\n⚠ You have exhausted your quota on this model.\n",
	} {
		t.Run(strings.TrimSpace(banner), func(t *testing.T) {
			s, _ := newTestService(t, "banner")
			t.Setenv("FAKE_AGY_BANNER", banner)

			events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

			require.Len(t, events, 1, "only the failure: %+v", events)
			require.Equal(t, nodeproto.AgyFailed, events[0].Kind)
			assert.Equal(t, nodeproto.AgyErrQuota, events[0].Error.Kind)
			assert.Contains(t, events[0].Error.Message, "exhausted your")
		})
	}
}

// gatedTurn runs a turn of the account in the background; its events come on the channel when it ends.
func gatedTurn(t *testing.T, s *Service, content string, started chan<- struct{}) <-chan []nodeproto.AgyEvent {
	t.Helper()

	done := make(chan []nodeproto.AgyEvent, 1)
	req := turnRequest(chatBody(t, map[string]any{"role": "user", "content": content}))

	go func() {
		var events []nodeproto.AgyEvent

		_ = s.Serve(t.Context(), req,
			func(ev nodeproto.AgyEvent) error {
				events = append(events, ev)

				if started != nil && ev.Kind == nodeproto.AgyText {
					close(started)
					started = nil
				}

				return nil
			})

		done <- events
	}()

	return done
}

func waitTurn(t *testing.T, done <-chan []nodeproto.AgyEvent) []nodeproto.AgyEvent {
	t.Helper()

	select {
	case events := <-done:
		return events
	case <-time.After(10 * time.Second):
		t.Fatal("the turn did not end")

		return nil
	}
}

// Review of PR #1889: an account has one warm worker on a node (issue #1867's design, "one warm worker per account
// home"). A second turn of the account waits for the first to end and runs on the same worker; it never starts a
// second agy on the same home.
func TestReviewOneWarmWorkerPerAccount(t *testing.T) {
	s, log := newTestService(t, "gate")
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("FAKE_AGY_GATE", gate)

	started := make(chan struct{})
	first := gatedTurn(t, s, "first", started)
	<-started

	second := gatedTurn(t, s, "second", nil)

	assert.Never(t, func() bool { return strings.Count(readLog(t, log), "start acp") > 1 }, 500*time.Millisecond,
		10*time.Millisecond, "a second agy started on the account's home")

	require.NoError(t, os.WriteFile(gate, nil, 0o600))

	assert.Equal(t, "working", texts(waitTurn(t, first)))
	assert.Equal(t, "working", texts(waitTurn(t, second)))
	assert.Equal(t, 1, strings.Count(readLog(t, log), "start acp"), "one agy process for the account")

	s.pool.mu.Lock()
	workers := len(s.pool.entries)
	s.pool.mu.Unlock()
	assert.Equal(t, 1, workers)
}

// Review of PR #1889: a turn of the account that fails while another of it runs never clears the credentials the
// running one reads.
func TestReviewFailedPeerKeepsActiveCredentials(t *testing.T) {
	s, _ := newTestService(t, "gate")
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("FAKE_AGY_GATE", gate)

	token := filepath.Join(s.Home, "acc_1", ".gemini", "antigravity-cli", "antigravity-oauth-token")

	started := make(chan struct{})
	first := gatedTurn(t, s, "first", started)
	<-started

	second := gatedTurn(t, s, "QUOTA", nil)

	assert.Never(t, func() bool {
		_, err := os.Stat(token)

		return err != nil
	}, 500*time.Millisecond, 10*time.Millisecond, "the running turn's token file was removed")

	require.NoError(t, os.WriteFile(gate, nil, 0o600))

	assert.Equal(t, "working", texts(waitTurn(t, first)))

	failed := waitTurn(t, second)
	require.Len(t, failed, 1, "%+v", failed)
	assert.Equal(t, nodeproto.AgyErrQuota, failed[0].Error.Kind)
}

// A turn of the account still running when another's wait ends answers busy, which the gateway passes over for
// another node (agy_adapter.go, agyServe).
func TestASecondTurnOfARunningAccountIsBusyAfterTheWait(t *testing.T) {
	s, _ := newTestService(t, "gate")
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("FAKE_AGY_GATE", gate)

	s.manager.waitTime = 100 * time.Millisecond

	started := make(chan struct{})
	first := gatedTurn(t, s, "first", started)
	<-started

	busy := waitTurn(t, gatedTurn(t, s, "second", nil))
	require.Len(t, busy, 1, "%+v", busy)
	assert.Equal(t, nodeproto.AgyErrBusy, busy[0].Error.Kind)

	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	assert.Equal(t, "working", texts(waitTurn(t, first)))
}

func accountTurn(
	t *testing.T, s *Service, account, content string, started chan<- struct{},
) <-chan []nodeproto.AgyEvent {
	t.Helper()

	done := make(chan []nodeproto.AgyEvent, 1)
	req := turnRequest(chatBody(t, map[string]any{"role": "user", "content": content}))
	req.AccountID = account

	go func() {
		var events []nodeproto.AgyEvent

		_ = s.Serve(t.Context(), req, func(ev nodeproto.AgyEvent) error {
			events = append(events, ev)

			if started != nil && ev.Kind == nodeproto.AgyText {
				close(started)
				started = nil
			}

			return nil
		})

		done <- events
	}()

	return done
}

// The account wait and the place wait share one deadline: a later turn of an account whose first turn waits for a
// place ends with it, not a wait after it (9router-go manager.go's one wait).
func TestReviewDefaultWaitCoversBothQueues(t *testing.T) {
	s, _ := newTestService(t, "gate")
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("FAKE_AGY_GATE", gate)

	const wait = 600 * time.Millisecond

	s.manager = NewManager(1, 0, wait)

	started := make(chan struct{})
	running := accountTurn(t, s, "acc_a", "a", started)
	<-started

	first := accountTurn(t, s, "acc_b", "b1", nil)

	time.Sleep(wait / 2)

	begin := time.Now()
	second := accountTurn(t, s, "acc_b", "b2", nil)

	busy := waitTurn(t, second)
	elapsed := time.Since(begin)

	require.Len(t, busy, 1, "%+v", busy)
	assert.Equal(t, nodeproto.AgyErrBusy, busy[0].Error.Kind)
	assert.Less(t, elapsed, wait+wait/4, "the second turn waited in both queues one after the other")

	assert.Equal(t, nodeproto.AgyErrBusy, waitTurn(t, first)[0].Error.Kind)

	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	assert.Equal(t, "working", texts(waitTurn(t, running)))
}

// A turn waiting for its account's worker counts against the waiter cap like one waiting for a place.
func TestReviewDefaultWaiterCapIncludesAccountQueue(t *testing.T) {
	s, _ := newTestService(t, "gate")
	gate := filepath.Join(t.TempDir(), "gate")
	t.Setenv("FAKE_AGY_GATE", gate)

	s.manager = NewManager(4, 1, 5*time.Second)

	started := make(chan struct{})
	running := accountTurn(t, s, "acc_a", "a", started)
	<-started

	waiting := accountTurn(t, s, "acc_a", "a2", nil) // Waits for its account: the one waiter.

	require.Eventually(t, func() bool {
		s.manager.mu.Lock()
		defer s.manager.mu.Unlock()

		return s.manager.waiters == 1
	}, 2*time.Second, 5*time.Millisecond)

	refused := waitTurn(t, accountTurn(t, s, "acc_b", "b", nil))
	require.Len(t, refused, 1, "%+v", refused)
	assert.Equal(t, nodeproto.AgyErrBusy, refused[0].Error.Kind)

	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	assert.Equal(t, "working", texts(waitTurn(t, running)))
	assert.Equal(t, "working", texts(waitTurn(t, waiting)))
}

// Regression for issue #2026: agy 1.5.24 loads custom agents from a flat <geminiDir>/config/agents/<name>.md file
// (omp host.ts:939-943) and strips session/new mcpServers tools whenever a custom --agent is active, exposing only
// tools served over --ide-mcp-port (omp host.ts:885-894, mcp-bridge.ts). Any stale directory-form agent from an
// earlier release is removed on spawn.
func TestServeFlatRelayAgentAndIDEMCPBridge(t *testing.T) {
	s, log := newTestService(t, "flat-only")

	legacyDir := filepath.Join(s.Home, "acc_1", ".gemini", "config", "agents", relayAgentName)
	require.NoError(t, os.MkdirAll(legacyDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(legacyDir, "agent.md"), []byte("stale"), 0o600))

	body, err := json.Marshal(map[string]any{
		"model":    "gemini-3.8-flash-high",
		"messages": []map[string]any{{"role": "user", "content": "weather?"}},
		"tools": []map[string]any{{"type": "function", "function": map[string]any{
			"name": "get_weather", "parameters": map[string]any{"type": "object"},
		}}},
	})
	require.NoError(t, err)

	events := serve(t, s, t.Context(), turnRequest(body))

	require.Len(t, events, 2, "%+v", events)
	require.Equal(t, nodeproto.AgyToolCall, events[0].Kind)
	assert.Equal(t, "get_weather", events[0].ToolCall.Name)
	assert.JSONEq(t, `{"city":"Hanoi"}`, events[0].ToolCall.Arguments)
	assert.Equal(t, nodeproto.AgyDone, events[1].Kind)

	flatPath := filepath.Join(s.Home, "acc_1", ".gemini", "config", "agents", relayAgentName+".md")
	//nolint:gosec // The test's own temp folder.
	raw, err := os.ReadFile(flatPath)
	require.NoError(t, err)

	for _, want := range []string{
		"name: " + relayAgentName,
		"mainAgent: true",
		"subagent: false",
		"tools: []",
		"inheritCustomizations: false",
		"excludeDefaultComponents: true",
	} {
		assert.Contains(t, string(raw), want)
	}

	assert.NotContains(t, string(raw), "inheritMcp: false")

	_, err = os.Stat(legacyDir)
	require.ErrorIs(t, err, os.ErrNotExist, "stale directory-form relay agent should be removed")

	said := readLog(t, log)
	assert.Contains(t, said, "--ide-mcp-port ")
	assert.Contains(t, said, "mcp=0")
}

// Regression for issue #2026: when agy reports that the relay agent was not found and fell back to the default
// agent, the turn must fail as a setup error before any prompt runs, and the worker is dropped.
func TestServeFailsWhenAgyFallsBackFromRelayAgent(t *testing.T) {
	s, log := newTestService(t, "missing-agent")

	events := serve(t, s, t.Context(), turnRequest(chatBody(t)))

	require.Len(t, events, 1, "%+v", events)
	require.Equal(t, nodeproto.AgyFailed, events[0].Kind)
	require.NotNil(t, events[0].Error)
	assert.Contains(t, events[0].Error.Message, relayAgentName)
	assert.NotContains(t, readLog(t, log), "prompt s-1", "must not run a prompt on the default agent")

	s.pool.mu.Lock()
	workers := len(s.pool.entries)
	s.pool.mu.Unlock()
	assert.Equal(t, 0, workers, "a worker that fell back to default must not stay in the pool")
}

// A warm worker with --ide-mcp-port is reused across turns with the same tool set and replaced when the tool set
// changes (oh-my-pi host.ts:255). A tool turn without nc on PATH fails unavailable so the gateway fails over.
func TestPoolReusesOrReplacesWorkerByToolsAndRequiresNC(t *testing.T) {
	s, log := newTestService(t, "flat-only")

	toolBody := func(name string) json.RawMessage {
		body, err := json.Marshal(map[string]any{
			"model":    "gemini-3.8-flash-high",
			"messages": []map[string]any{{"role": "user", "content": "go"}},
			"tools": []map[string]any{{"type": "function", "function": map[string]any{
				"name": name, "parameters": map[string]any{"type": "object"},
			}}},
		})
		require.NoError(t, err)

		return body
	}

	first := serve(t, s, t.Context(), turnRequest(toolBody("read")))
	require.Equal(t, nodeproto.AgyToolCall, first[0].Kind)
	assert.Equal(t, "read", first[0].ToolCall.Name)

	// Same tool set reuses the warm agy process.
	second := serve(t, s, t.Context(), turnRequest(toolBody("read")))
	require.Equal(t, nodeproto.AgyToolCall, second[0].Kind)
	assert.Equal(t, 1, strings.Count(readLog(t, log), "start acp"), "same tools reuse one agy process")

	// Different tool set replaces the process so --ide-mcp-port serves the new tools.
	third := serve(t, s, t.Context(), turnRequest(toolBody("bash")))
	require.Equal(t, nodeproto.AgyToolCall, third[0].Kind)
	assert.Equal(t, "bash", third[0].ToolCall.Name)
	assert.Equal(t, 2, strings.Count(readLog(t, log), "start acp"), "changed tools respawn agy")

	// Without nc on PATH and without a fallback NodeExe, a tool turn fails unavailable (ErrBinary).
	sNoNC, _ := newTestService(t, "flat-only")
	t.Setenv("PATH", t.TempDir())

	failed := serve(t, sNoNC, t.Context(), turnRequest(toolBody("read")))
	require.Len(t, failed, 1, "%+v", failed)
	require.Equal(t, nodeproto.AgyFailed, failed[0].Kind)
	assert.Equal(t, nodeproto.AgyErrUnavailable, failed[0].Error.Kind)
	assert.Contains(t, failed[0].Error.Message, "nc")
}

// MainNC is the loopback-only TCP stdio relay for `hypomnema-node agy-nc`: it must relay NDJSON MCP messages
// cleanly (including draining responses after stdin half-close) and refuse non-loopback hosts or bad ports.
func TestMainNCRelaysLoopbackAndRefusesRemoteHosts(t *testing.T) {
	t.Parallel()

	for _, bad := range [][]string{
		nil,
		{"127.0.0.1"},
		{"127.0.0.1", "80", "extra"},
		{"example.com", "80"},
		{"8.8.8.8", "53"},
		{"192.168.1.1", "8080"},
		{"127.0.0.1", "0"},
		{"127.0.0.1", "70000"},
		{"127.0.0.1", "notaport"},
	} {
		err := MainNC(t.Context(), bad, strings.NewReader(""), io.Discard)
		require.Error(t, err, "args=%v", bad)
	}

	bridge, err := StartMCPBridge(t.Context(), []MCPTool{{Name: "read", InputSchema: map[string]any{"type": "object"}}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = bridge.Close() })

	req := "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"protocolVersion\":\"2025-06-18\"}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/list\",\"params\":{}}\n"

	var out strings.Builder
	require.NoError(t, MainNC(t.Context(), []string{"127.0.0.1", strconv.Itoa(bridge.Port())},
		strings.NewReader(req), &out))

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 2, out.String())
	assert.Contains(t, lines[0], `"hypomnema-client-tools"`)
	assert.Contains(t, lines[1], `"read"`)
	assert.True(t, bridge.Listed())
}
