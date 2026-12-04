package claude

// Ported cases from CLIProxyAPI's claude_executor_diagnostics_test.go and
// claude_executor_cloaking.go at commit c5e4a6d6 (MIT License, Copyright (c)
// 2025 Luis Pater, Router-For.ME).

import (
	"net/http"
	"strings"
	"testing"
)

func billingFields(t *testing.T, text string) map[string]string {
	t.Helper()

	out := map[string]string{}
	for _, field := range strings.Split(text, ";") {
		field = strings.TrimSpace(field)
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}

		out[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}

	return out
}

func TestBillingContinuityAcrossTurns(t *testing.T) {
	resetContinuityForTest()

	account, session := "account-1", "session-1"

	turn1, err := normalizeBody([]byte(
		`{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"first prompt"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	plan1 := PlanBilling(account, session, turn1, true, "cli", nil, false)
	fields1 := billingFields(t, plan1.Text)

	if !strings.Contains(plan1.Text, " cch=00000;") {
		t.Fatalf("billing = %q, want a CCH placeholder", plan1.Text)
	}

	if !isValidPromptID(fields1["cc_prompt_id"]) {
		t.Fatalf("cc_prompt_id = %q, want a UUIDv4", fields1["cc_prompt_id"])
	}

	if fields1["cc_turn_origin"] != "human" || fields1["cc_prompt_index"] != "0" || fields1["cc_turn_index"] != "1" {
		t.Fatalf("turn 1 billing = %q, want human 0/1", plan1.Text)
	}

	if _, has := fields1["cc_prev_req"]; has {
		t.Fatalf("turn 1 must not carry cc_prev_req: %q", plan1.Text)
	}

	plan1.Continuity.Commit("msg_1", "req_first")

	toolTurn, err := normalizeBody([]byte(`{"model":"claude-sonnet-5-5","messages":[` +
		`{"role":"user","content":"first prompt"},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}

	plan2 := PlanBilling(account, session, toolTurn, true, "cli", nil, false)
	fields2 := billingFields(t, plan2.Text)

	if fields2["cc_prompt_id"] != fields1["cc_prompt_id"] {
		t.Fatalf("tool continuation prompt id = %q, want reused %q", fields2["cc_prompt_id"], fields1["cc_prompt_id"])
	}

	if fields2["cc_prompt_index"] != "0" || fields2["cc_turn_index"] != "2" {
		t.Fatalf("tool continuation counters = %s/%s, want 0/2", fields2["cc_prompt_index"], fields2["cc_turn_index"])
	}

	if fields2["cc_prev_req"] != "req_first" {
		t.Fatalf("tool continuation cc_prev_req = %q, want req_first", fields2["cc_prev_req"])
	}

	plan2.Continuity.Commit("msg_2", "req_tool")

	turn2, err := normalizeBody([]byte(`{"model":"claude-sonnet-5-5","messages":[` +
		`{"role":"user","content":"first prompt"},{"role":"assistant","content":"done"},` +
		`{"role":"user","content":"second prompt"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	plan3 := PlanBilling(account, session, turn2, true, "cli", nil, false)
	fields3 := billingFields(t, plan3.Text)

	if !isValidPromptID(fields3["cc_prompt_id"]) || fields3["cc_prompt_id"] == fields1["cc_prompt_id"] {
		t.Fatalf("turn 2 prompt id = %q, want a fresh UUID", fields3["cc_prompt_id"])
	}

	if fields3["cc_prompt_index"] != "1" || fields3["cc_turn_index"] != "1" {
		t.Fatalf("turn 2 counters = %s/%s, want 1/1", fields3["cc_prompt_index"], fields3["cc_turn_index"])
	}

	if fields3["cc_prev_req"] != "req_tool" {
		t.Fatalf("turn 2 cc_prev_req = %q, want req_tool", fields3["cc_prev_req"])
	}
}

func TestBillingProbeCarriesNoTurnFields(t *testing.T) {
	resetContinuityForTest()

	body, err := normalizeBody([]byte(`{"model":"claude-haiku-4-5-20251001","max_tokens":1,` +
		`"messages":[{"role":"user","content":"quota"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	plan := PlanBilling("account-1", "session-1", body, true, "cli", nil, false)
	fields := billingFields(t, plan.Text)

	for _, absent := range []string{"cc_prev_req", "cc_prompt_id", "cc_turn_origin", "cc_prompt_index"} {
		if _, has := fields[absent]; has {
			t.Fatalf("probe billing carries %s: %q", absent, plan.Text)
		}
	}

	if !strings.Contains(plan.Text, " cch=00000;") {
		t.Fatalf("probe billing = %q, want a CCH placeholder", plan.Text)
	}

	if plan.Continuity.valid {
		t.Fatal("a probe must not open a continuity generation")
	}
}

func TestDiagnosticsCarriesPreviousMessageID(t *testing.T) {
	body, err := normalizeBody([]byte(`{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	InjectDiagnostics(body, "")
	if got := at(body, "diagnostics", "previous_message_id"); got != nil {
		t.Fatalf("first diagnostics = %#v, want explicit null", got)
	}

	InjectDiagnostics(body, "msg_01ABCDEF")
	if got := stringAt(body, "diagnostics", "previous_message_id"); got != "msg_01ABCDEF" {
		t.Fatalf("diagnostics previous_message_id = %q", got)
	}
}

func TestDeviceProfileIsLearnedFromAConfirmedClientAndPlatformPinned(t *testing.T) {
	resetDeviceProfilesForTest()

	incoming := http.Header{
		"User-Agent":                  {"claude-cli/2.1.330 (external, sdk-cli)"},
		"X-Stainless-Package-Version": {"0.130.0"},
		"X-Stainless-Runtime-Version": {"v26.13.0"},
		"X-Stainless-Os":              {"Linux"},
		"X-Stainless-Arch":            {"x64"},
	}

	scope := deviceProfileScope("account-1", "sdk-cli")
	LearnDeviceProfile(scope, incoming)

	profile := ResolveDeviceProfile(scope)
	if profile.UserAgent != "claude-cli/2.1.330 (external, sdk-cli)" {
		t.Fatalf("User-Agent = %q, want the learned one", profile.UserAgent)
	}

	if profile.Version() != "2.1.330" {
		t.Fatalf("Version() = %q, want 2.1.330", profile.Version())
	}

	if profile.OS != defaultOS || profile.Arch != defaultArch {
		t.Fatalf("platform = %s/%s, want the pinned %s/%s", profile.OS, profile.Arch, defaultOS, defaultArch)
	}

	if profile.PackageVersion != "0.130.0" || profile.RuntimeVersion != "v26.13.0" {
		t.Fatalf("software tuple = %s/%s", profile.PackageVersion, profile.RuntimeVersion)
	}

	// A foreign User-Agent cannot replace the learned profile.
	LearnDeviceProfile(scope, http.Header{"User-Agent": {"curl/8.7.1"}})
	if got := ResolveDeviceProfile(scope).UserAgent; got != profile.UserAgent {
		t.Fatalf("User-Agent changed to %q after a foreign client", got)
	}

	// Another sub-client keeps its own profile.
	other := ResolveDeviceProfile(deviceProfileScope("account-1", "cli"))
	if other.UserAgent != defaultUserAgent {
		t.Fatalf("cli scope = %q, want the baseline", other.UserAgent)
	}
}

func TestBillingVersionFollowsDeviceProfile(t *testing.T) {
	resetDeviceProfilesForTest()

	LearnDeviceProfile(deviceProfileScope("account-1", "cli"), http.Header{
		"User-Agent":                  {"claude-cli/2.1.330 (external, cli)"},
		"X-Stainless-Package-Version": {"0.130.0"},
		"X-Stainless-Runtime-Version": {"v26.13.0"},
	})

	body, err := normalizeBody([]byte(`{"model":"claude-sonnet-5-5","messages":[{"role":"user","content":"say ok"}]}`))
	if err != nil {
		t.Fatal(err)
	}

	plan := PlanBilling("account-1", "session-2", body, true, "cli", nil, false)
	if !strings.Contains(plan.Text, "cc_version=2.1.330.") {
		t.Fatalf("billing = %q, want cc_version from the device profile", plan.Text)
	}
}
