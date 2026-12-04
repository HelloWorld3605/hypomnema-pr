//nolint:lll // ported reference vectors keep their original lines
package claude

// Ported from CLIProxyAPI's claude_executor_cli_2321_test.go at commit c5e4a6d6
// (MIT License, Copyright (c) 2025 Luis Pater, Router-For.ME).

import (
	"strings"
	"testing"
)

// claudeCode2321MainBetas is the Anthropic-Beta value native Claude Code
// 2.1.321 sent for an interactive cli main-thread turn.
const claudeCode2321MainBetas = "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14," +
	"context-management-2025-06-27,prompt-caching-scope-2026-01-05,per-turn-control-2026-07-01," +
	"mid-conversation-tool-changes-2026-07-01,inline-tools-2026-09-15,advisor-tool-2026-03-01," +
	"thinking-token-count-2026-05-13,advanced-tool-use-2025-11-20,tool-provenance-2026-10-26,mid-conversation-system-clear-at-2026-08-21," +
	"effort-2025-11-24,dangerous-tool-use-2026-09-03,thinking-binding-controls-2026-08-01," +
	"thinking-display-updates-2026-08-18,afk-mode-2026-01-31,extended-cache-ttl-2025-04-11," +
	"cache-diagnosis-2026-04-07,message-threads-2026-08-12"

func claudeCode2321MainBody(t *testing.T, model, display string) item {
	t.Helper()

	body, err := normalizeBody([]byte(`{"model":"` + model + `","max_tokens":128000,` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"say ok"}]},` +
		`{"role":"system","content":[{"type":"text","text":"tools changed"},` +
		`{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"mcp__docs__guide","input_schema":{"type":"object"}}}}]}],` +
		`"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."},` +
		`{"type":"text","text":"prompt","cache_control":{"type":"ephemeral","ttl":"1h","scope":"global"}}],` +
		`"tools":[{"name":"Read","input_schema":{"type":"object"}},` +
		`{"name":"DeferredToolPlaceholder","input_schema":{"type":"object"},"defer_loading":true},` +
		`{"type":"advisor_20260301","name":"advisor","model":"claude-opus-5-5","defer_loading":true}],` +
		`"thinking":{"type":"adaptive","display":"` + display + `"},` +
		`"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},` +
		`"safeguards":{"type":"dangerous_tool_use"},"output_config":{"effort":"medium"},` +
		`"thread":{"type":"create"},"diagnostics":{"previous_message_id":null},` +
		`"metadata":{"user_id":"user"},"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}

	return body
}

func TestClaudeCodeCLIBetasMatches2321Captures(t *testing.T) {
	haiku55 := strings.Replace(claudeCode2321MainBetas,
		"claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,context-management-2025-06-27,prompt-caching-scope-2026-01-05,",
		"oauth-2025-04-20,interleaved-thinking-2025-05-14,context-management-2025-06-27,prompt-caching-scope-2026-01-05,claude-code-20250219,", 1)
	sdkCLI := WithoutBeta(claudeCode2321MainBetas, claudeThinkingDisplayUpdatesBeta)

	tests := []struct {
		name       string
		body       item
		entrypoint string
		native     string
	}{
		{name: "fable-5-2 cli", body: claudeCode2321MainBody(t, "claude-fable-5-2", "updates"), native: claudeCode2321MainBetas},
		{name: "fable-5-1 cli", body: claudeCode2321MainBody(t, "claude-fable-5-1", "updates"), native: claudeCode2321MainBetas},
		{name: "opus-5-5 cli", body: claudeCode2321MainBody(t, "claude-opus-5-5", "updates"), native: claudeCode2321MainBetas},
		{name: "sonnet-5-5 cli", body: claudeCode2321MainBody(t, "claude-sonnet-5-5", "updates"), native: claudeCode2321MainBetas},
		{name: "haiku-5-5 cli", body: claudeCode2321MainBody(t, "claude-haiku-5-5", "updates"), native: haiku55},
		{name: "fable-5-2 sdk-cli", body: claudeCode2321MainBody(t, "claude-fable-5-2", "omitted"), entrypoint: "sdk-cli", native: sdkCLI},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entrypoint := tt.entrypoint
			if entrypoint == "" {
				entrypoint = "cli"
			}

			requested := RequestedBetas(tt.native, nil)
			if got := Betas(tt.body, requested, true, entrypoint); got != tt.native {
				t.Fatalf("with native betas requested:\n got: %s\nwant: %s", got, tt.native)
			}

			// A caller that sends no betas gets the same list minus afk-mode,
			// which Claude Code only sends from auto-mode sessions.
			want := WithoutBeta(tt.native, claudeAFKModeBeta)
			if got := Betas(tt.body, nil, true, entrypoint); got != want {
				t.Fatalf("with no betas requested:\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestClaudeCodeCLIBetasQuotaProbe(t *testing.T) {
	body, err := normalizeBody([]byte(`{"model":"claude-haiku-4-5-20251001","max_tokens":1,` +
		`"messages":[{"role":"user","content":"quota"}],"metadata":{"user_id":"user"}}`))
	if err != nil {
		t.Fatal(err)
	}

	want := "oauth-2025-04-20,interleaved-thinking-2025-05-14,redact-thinking-2026-02-12," +
		"context-management-2025-06-27,prompt-caching-scope-2026-01-05"
	if got := Betas(body, nil, true, "cli"); got != want {
		t.Fatalf("quota probe betas:\n got: %s\nwant: %s", got, want)
	}
}

// The 2.1.321 capture of the prompt "say ok" carried cc_version=2.1.321.20d.
func TestFingerprintMatches2321Capture(t *testing.T) {
	if got := BillingFingerprint("say ok", "2.1.321"); got != "20d" {
		t.Fatalf("fingerprint() = %q, want 20d", got)
	}
}

func TestIncludePerTurnTiming2321CatalogModels(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{model: "claude-fable-5-2", want: true},
		{model: "claude-fable-5-2[1m]", want: true},
		{model: "claude-fable-5-1", want: true},
		{model: "claude-opus-5-5", want: true},
		{model: "claude-sonnet-5-5", want: true},
		{model: "claude-mythos-5-2", want: true},
		{model: "claude-haiku-5-5", want: false},
		{model: "claude-fable-5", want: false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			body, err := normalizeBody([]byte(`{"model":"` + tc.model + `","output_config":{"timing":{"type":"enabled"}}}`))
			if err != nil {
				t.Fatal(err)
			}

			if got := includePerTurnTiming(body, nil); got != tc.want {
				t.Fatalf("includePerTurnTiming(%s) = %v, want %v", tc.model, got, tc.want)
			}
		})
	}
}

func TestCountTokensBetasProfile(t *testing.T) {
	want := "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14," +
		"context-management-2025-06-27,token-counting-2024-11-01"
	if got := CountTokensBetas(true); got != want {
		t.Fatalf("countTokens betas = %q, want %q", got, want)
	}

	wantAPIKey := "claude-code-20250219,interleaved-thinking-2025-05-14," +
		"context-management-2025-06-27,token-counting-2024-11-01"
	if got := CountTokensBetas(false); got != wantAPIKey {
		t.Fatalf("API-key countTokens betas = %q, want %q", got, wantAPIKey)
	}
}
