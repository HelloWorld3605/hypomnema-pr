//nolint:lll // ported reference vectors keep their original lines
package claude

// Ported from CLIProxyAPI's claude_signing_test.go at commit c5e4a6d6
// (MIT License, Copyright (c) 2025 Luis Pater, Router-For.ME).

import (
	"bytes"
	"strings"
	"testing"
)

const cchBaseBody = `{"model":"model-a","messages":[{"role":"user","content":[{"type":"text","text":"x"}]}],"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.220.test; cc_entrypoint=sdk-cli; cch=00000;"},{"type":"text","text":"system-x"}],"tools":[],"metadata":{"user_id":"meta-x"},"max_tokens":1,"thinking":{"type":"adaptive","display":"omitted"},"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"output_config":{"effort":"high"},"stream":true}`

func TestSignBodyClaudeCode21220KnownVectors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "base", body: cchBaseBody, want: "7ee87"},
		{name: "model value ignored", body: strings.Replace(cchBaseBody, `"model":"model-a"`, `"model":"model-b"`, 1), want: "7ee87"},
		{name: "max tokens ignored", body: strings.Replace(cchBaseBody, `"max_tokens":1`, `"max_tokens":2`, 1), want: "7ee87"},
		{name: "message changes hash", body: strings.Replace(cchBaseBody, `"text":"x"`, `"text":"y"`, 1), want: "b9cc8"},
		{name: "system changes hash", body: strings.Replace(cchBaseBody, `"system-x"`, `"system-y"`, 1), want: "a30d3"},
		{name: "metadata changes hash", body: strings.Replace(cchBaseBody, `"user_id":"meta-x"`, `"user_id":"meta-y"`, 1), want: "7a89d"},
		{name: "thinking changes hash", body: strings.Replace(cchBaseBody, `"thinking":{"type":"adaptive","display":"omitted"}`, `"thinking":{"type":"disabled"}`, 1), want: "7205c"},
		{name: "context changes hash", body: strings.Replace(cchBaseBody, `"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}`, `"context_management":{"edits":[]}`, 1), want: "05073"},
		{name: "effort changes hash", body: strings.Replace(cchBaseBody, `"effort":"high"`, `"effort":"low"`, 1), want: "12366"},
		{name: "stream changes hash", body: strings.Replace(cchBaseBody, `"stream":true`, `"stream":false`, 1), want: "60400"},
		{name: "tool changes hash", body: strings.Replace(cchBaseBody, `"tools":[]`, `"tools":[{"name":"t","description":"d","input_schema":{"type":"object"}}]`, 1), want: "3d78d"},
		{name: "extra field changes hash", body: strings.Replace(cchBaseBody, `"stream":true}`, `"stream":true,"extra_top":"extra"}`, 1), want: "2d622"},
		{
			name: "field order remains significant",
			body: `{"stream":true,"output_config":{"effort":"high"},"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},"thinking":{"type":"adaptive","display":"omitted"},"max_tokens":1,"metadata":{"user_id":"meta-x"},"tools":[],"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.220.test; cc_entrypoint=sdk-cli; cch=00000;"},{"type":"text","text":"system-x"}],"messages":[{"role":"user","content":[{"type":"text","text":"x"}]}],"model":"model-a"}`,
			want: "e5b6c",
		},
		{name: "nested model value ignored", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","model":"a"}`, 1), want: "0601b"},
		{name: "nested max tokens member omitted", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","max_tokens":2}`, 1), want: "7ee87"},
		{name: "top level fallbacks member omitted", body: strings.Replace(cchBaseBody, `"stream":true}`, `"stream":true,"fallbacks":[{"model":"fallback-a"}]}`, 1), want: "7ee87"},
		{name: "nested fallbacks member omitted", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","fallbacks":[{"model":"nested-a"}]}`, 1), want: "7ee87"},
		{name: "top level fallback credit token omitted", body: strings.Replace(cchBaseBody, `"stream":true}`, `"stream":true,"fallback_credit_token":"a"}`, 1), want: "7ee87"},
		{name: "nested fallback credit token omitted", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","fallback_credit_token":"a"}`, 1), want: "7ee87"},
		{name: "trailing dispatch run keeps native comma", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","max_tokens":999,"fallbacks":[{"model":"fallback-model"}]}`, 1), want: "4589b"},
		{name: "model before trailing dispatch run", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","model":"nested-model","max_tokens":999,"fallbacks":[{"model":"fallback-model"}],"fallback_credit_token":"not-a-real-token"}`, 1), want: "2d312"},
		{name: "model splits dispatch runs", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","max_tokens":999,"model":"nested-model","fallbacks":[{"model":"fallback-model"}]}`, 1), want: "0601b"},
		{name: "ordinary nested member remains", body: strings.Replace(cchBaseBody, `"metadata":{"user_id":"meta-x"}`, `"metadata":{"user_id":"meta-x","plain":"a"}`, 1), want: "8d74c"},
		{name: "billing block only", body: `{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.220.test; cc_entrypoint=sdk-cli; cch=00000;"}]}`, want: "f2edb"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			signed, err := FinalizeCCH([]byte(tt.body), "")
			if err != nil {
				t.Fatalf("FinalizeCCH() error = %v", err)
			}

			got, ok := CCH(signed)
			if !ok {
				t.Fatalf("billing CCH not found: %s", signed)
			}

			if got != tt.want {
				t.Fatalf("cch = %q, want %q\nbody: %s", got, tt.want, signed)
			}
		})
	}
}

func TestSignBodyPreservesFinalSerializedBytes(t *testing.T) {
	t.Parallel()

	literal := "keep literal cch=00000; in the message"
	body := []byte(strings.Replace(cchBaseBody, `"text":"x"`, `"text":"`+literal+`"`, 1))

	signed, err := FinalizeCCH(body, "")
	if err != nil {
		t.Fatalf("FinalizeCCH() error = %v", err)
	}

	offset, ok := cchDigitsOffset(signed)
	if !ok {
		t.Fatal("signed billing CCH not found")
	}

	unsigned := bytes.Clone(signed)
	copy(unsigned[offset:offset+cchLength], cchZero)

	if !bytes.Equal(unsigned, body) {
		t.Fatalf("signing changed bytes outside CCH\n got: %s\nwant: %s", unsigned, body)
	}
}

func TestFinalizeCCHInsertsMissingPlaceholder(t *testing.T) {
	t.Parallel()

	body := []byte(strings.Replace(cchBaseBody, " cch=00000;", "", 1))

	signed, err := FinalizeCCH(body, "")
	if err != nil {
		t.Fatalf("FinalizeCCH() error = %v", err)
	}

	if got, _ := CCH(signed); got != "7ee87" {
		t.Fatalf("cch = %q, want 7ee87", got)
	}

	if !strings.Contains(string(signed), "cc_entrypoint=sdk-cli; cch=7ee87;") {
		t.Fatalf("billing header does not carry the CCH after entrypoint: %s", signed)
	}
}

func TestFinalizeCCHAddsMissingBillingBlock(t *testing.T) {
	t.Parallel()

	body := []byte(`{"model":"claude-opus-4-6","system":"keep this system text","messages":[{"role":"user","content":"hello"}],"max_tokens":128}`)
	fallback := "x-anthropic-billing-header: cc_version=2.1.220.test; cc_entrypoint=sdk-cli; cch=00000;"

	signed, err := FinalizeCCH(body, fallback)
	if err != nil {
		t.Fatalf("FinalizeCCH() error = %v", err)
	}

	decoded, err := normalizeBody(signed)
	if err != nil {
		t.Fatal(err)
	}

	if got := stringAt(decoded, "system", "0", "text"); !strings.HasPrefix(got, "x-anthropic-billing-header:") {
		t.Fatalf("system.0.text = %q, want billing block", got)
	}

	if got := stringAt(decoded, "system", "1", "text"); got != "keep this system text" {
		t.Fatalf("system.1.text = %q, want preserved system text", got)
	}

	if _, ok := CCH(signed); !ok {
		t.Fatalf("generated billing block is missing CCH: %s", signed)
	}
}
