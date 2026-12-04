package claude

// Ported from CLIProxyAPI's internal/runtime/executor/helps/
// claude_diagnostics.go and claude_client_detection.go at commit c5e4a6d6
// (MIT License, Copyright (c) 2025 Luis Pater, Router-For.ME).
//
// The probe, title-helper and subagent detectors, the measured Haiku helper
// profiles, and the strong-signal test that tells a real Claude Code client
// from one that only copied its User-Agent.

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/google/uuid"
)

const claudeCodeSessionHeader = "X-Claude-Code-Session-Id"

var (
	claudeRequestIDPattern = regexp.MustCompile(`^req_[A-Za-z0-9_-]{1,36}$`)
	//nolint:lll // one RFC 4122 expression, kept on one line.
	claudePromptIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	deviceIDPattern       = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// headerValue returns the first non-empty value of a header, case-insensitively.
func headerValue(headers http.Header, name string) string {
	if headers == nil {
		return ""
	}

	if value := strings.TrimSpace(headers.Get(name)); value != "" {
		return value
	}

	for key, values := range headers {
		if !strings.EqualFold(key, name) {
			continue
		}

		for _, value := range values {
			if value = strings.TrimSpace(value); value != "" {
				return value
			}
		}
	}

	return ""
}

func headerValues(headers http.Header, name string) []string {
	if headers == nil {
		return nil
	}

	var out []string

	for key, values := range headers {
		if !strings.EqualFold(key, name) {
			continue
		}

		for _, value := range values {
			if value = strings.TrimSpace(value); value != "" {
				out = append(out, value)
			}
		}
	}

	return out
}

// normalizedBetaHeader joins every Anthropic-Beta value in wire order.
func normalizedBetaHeader(headers http.Header) string {
	values := headers.Values("Anthropic-Beta")
	if len(values) == 0 {
		keys := make([]string, 0, 2)

		for key := range headers {
			if strings.EqualFold(key, "Anthropic-Beta") {
				keys = append(keys, key)
			}
		}

		sort.Strings(keys)

		for _, key := range keys {
			values = append(values, headers[key]...)
		}
	}

	betas := make([]string, 0, 12)
	for _, value := range values {
		for _, beta := range strings.Split(value, ",") {
			if beta = strings.TrimSpace(beta); beta != "" {
				betas = append(betas, beta)
			}
		}
	}

	return strings.Join(betas, ",")
}

func headerContainsClaudeCodeBeta(headers http.Header) bool {
	for _, beta := range strings.Split(normalizedBetaHeader(headers), ",") {
		if strings.TrimSpace(beta) == claudeCodeBeta {
			return true
		}
	}

	return false
}

// IsProbeOrHelper reports whether body is a minimal probe (max_tokens: 1) or an
// automated title helper, which in native Claude Code carry no turn fields.
func IsProbeOrHelper(body item) bool {
	return isProbeRequest(body) || isTitleHelperRequest(body)
}

// IsQuotaProbe reports the max_tokens=1 quota probe alone.
func IsQuotaProbe(body item) bool {
	return isProbeRequest(body)
}

func isProbeRequest(body item) bool {
	maxTokens, ok := numberAt(body, "max_tokens")
	if !ok || maxTokens.String() != "1" {
		return false
	}

	if tools := arrayAt(body, "tools"); len(tools) > 0 {
		return false
	}

	messages := arrayAt(body, "messages")
	if len(messages) == 0 {
		return true
	}

	if len(messages) != 1 {
		return false
	}

	first, _ := messages[0].(item)
	if first == nil || stringAt(first, "role") != "user" {
		return false
	}

	switch content := first["content"].(type) {
	case string:
		text := strings.TrimSpace(content)

		return text == "quota" || text == "test" || text == "." || text == "probe"
	case []any:
		nonReminder := 0
		matched := false

		for _, part := range content {
			block, _ := part.(item)
			text := strings.TrimSpace(stringAt(block, "text"))
			if strings.Contains(text, "<system-reminder>") {
				continue
			}

			nonReminder++

			if text == "quota" || text == "test" || text == "." || text == "probe" ||
				(text == "Hi" && existsAt(block, "cache_control")) {
				matched = true
			}
		}

		return nonReminder == 1 && matched
	default:
		return false
	}
}

func isTitleHelperInstruction(body item) bool {
	matches := func(text string) bool {
		return strings.Contains(text, "Return a short title") ||
			strings.Contains(text, "naming a coding session") ||
			strings.Contains(text, "Write the title in the predominant language") ||
			strings.Contains(text, "<session>")
	}

	if matchSystemText(body["system"], matches) {
		return true
	}

	for _, raw := range arrayAt(body, "messages") {
		message, _ := raw.(item)

		switch content := message["content"].(type) {
		case []any:
			for _, part := range content {
				block, _ := part.(item)
				if matches(stringAt(block, "text")) {
					return true
				}
			}
		case string:
			if matches(content) {
				return true
			}
		}
	}

	return false
}

func isTitleHelperRequest(body item) bool {
	if !jsonMayContain(body, "output_config", "naming a coding session", "Return a short title",
		"Write the title in the predominant language") {
		return false
	}

	if properties := objectAt(body, "output_config", "format", "schema", "properties"); properties != nil {
		if existsAt(properties, "title") && len(properties) == 1 {
			return isTitleHelperInstruction(body)
		}

		return false
	}

	matches := func(text string) bool {
		return strings.Contains(text, "naming a coding session") ||
			strings.Contains(text, "Return a short title") ||
			strings.Contains(text, "Write the title in the predominant language")
	}

	if matchSystemText(body["system"], matches) {
		return true
	}

	for _, raw := range arrayAt(body, "messages") {
		message, _ := raw.(item)
		if stringAt(message, "role") != "system" {
			continue
		}

		switch content := message["content"].(type) {
		case []any:
			for _, part := range content {
				block, _ := part.(item)
				if matches(stringAt(block, "text")) {
					return true
				}
			}
		case string:
			if matches(content) {
				return true
			}
		}
	}

	return false
}

func matchSystemText(system any, matches func(string) bool) bool {
	switch value := system.(type) {
	case []any:
		for _, raw := range value {
			block, _ := raw.(item)
			if matches(stringAt(block, "text")) {
				return true
			}
		}
	case string:
		return matches(value)
	}

	return false
}

func jsonMayContain(body item, needles ...string) bool {
	raw, err := json.Marshal(body)
	if err != nil {
		return false
	}

	encoded := string(raw)
	for _, needle := range needles {
		if strings.Contains(encoded, needle) {
			return true
		}
	}

	return false
}

// IsSubagentRequest reports whether the request originates from a Claude Code
// subagent.
func IsSubagentRequest(headers http.Header, body item) bool {
	if headerValue(headers, "X-Claude-Code-Agent-Id") != "" ||
		headerValue(headers, "X-Claude-Code-Parent-Agent-Id") != "" {
		return true
	}

	if existsAt(body, "metadata", "user_id", "parent_session_id") {
		return true
	}

	if userID := stringAt(body, "metadata", "user_id"); userID != "" &&
		strings.Contains(userID, `"parent_session_id"`) {
		return true
	}

	system := arrayAt(body, "system")
	if len(system) > 0 {
		first, _ := system[0].(item)
		if strings.Contains(stringAt(first, "text"), "cc_is_subagent=true") {
			return true
		}
	} else if strings.Contains(stringAt(body, "system"), "cc_is_subagent=true") {
		return true
	}

	return false
}

// PayloadHas1hTTL reports whether the body carries a cache_control with ttl 1h.
func PayloadHas1hTTL(body item) bool {
	if top := objectAt(body, "cache_control"); top != nil && stringAt(top, "ttl") == "1h" {
		return true
	}

	for _, raw := range arrayAt(body, "tools") {
		if block, _ := raw.(item); block != nil {
			if cc := objectAt(block, "cache_control"); cc != nil && stringAt(cc, "ttl") == "1h" {
				return true
			}
		}
	}

	for _, raw := range arrayAt(body, "system") {
		if block, _ := raw.(item); block != nil {
			if cc := objectAt(block, "cache_control"); cc != nil && stringAt(cc, "ttl") == "1h" {
				return true
			}
		}
	}

	for _, raw := range arrayAt(body, "messages") {
		message, _ := raw.(item)
		for _, part := range arrayAt(message, "content") {
			if block, _ := part.(item); block != nil {
				if cc := objectAt(block, "cache_control"); cc != nil && stringAt(cc, "ttl") == "1h" {
					return true
				}
			}
		}
	}

	return false
}

// SubagentRequests1h reports whether a subagent explicitly requested a 1h TTL.
func SubagentRequests1h(headers http.Header, body item) bool {
	if PayloadHas1hTTL(body) {
		return true
	}

	return strings.Contains(strings.Join(headerValues(headers, "Anthropic-Beta"), ","), claudeExtendedCacheTTLBeta)
}

// IsValidUserID reports whether a metadata.user_id is the shape Claude Code
// sends: a device id of 64 hex, a UUID session and an optional UUID account.
func IsValidUserID(userID string) bool {
	var value struct {
		DeviceID    string `json:"device_id"`
		AccountUUID string `json:"account_uuid"`
		SessionID   string `json:"session_id"`
	}

	if json.Unmarshal([]byte(userID), &value) != nil {
		return false
	}

	if !deviceIDPattern.MatchString(value.DeviceID) {
		return false
	}

	if _, err := uuid.Parse(value.SessionID); err != nil {
		return false
	}

	if value.AccountUUID == "" {
		return true
	}

	_, err := uuid.Parse(value.AccountUUID)

	return err == nil
}

// isValidPromptID verifies strict RFC 4122 UUIDv4 semantics.
func isValidPromptID(id string) bool {
	id = strings.TrimSpace(id)
	if !claudePromptIDPattern.MatchString(id) {
		return false
	}

	parsed, err := uuid.Parse(id)

	return err == nil && parsed.Version() == 4 && parsed.Variant() == uuid.RFC4122
}

// IsNewPromptTurn reports whether the request starts a new user prompt rather
// than continues one with a tool result.
func IsNewPromptTurn(body item) bool {
	if IsProbeOrHelper(body) {
		return false
	}

	messages := arrayAt(body, "messages")
	if len(messages) == 0 {
		return true
	}

	last, _ := messages[len(messages)-1].(item)
	if stringAt(last, "role") != "user" {
		return false
	}

	for _, raw := range arrayAt(last, "content") {
		part, _ := raw.(item)
		if stringAt(part, "type") == "tool_result" {
			return false
		}
	}

	return true
}

// legacySystemReminderModels are the official IDs that reject a mid-conversation
// role=system turn (util/claude_model.go in CLIProxyAPI).
var legacySystemReminderModels = map[string]struct{}{
	"claude-3-5-haiku-20241022":  {},
	"claude-3-5-haiku-latest":    {},
	"claude-3-7-sonnet-20250219": {},
	"claude-3-7-sonnet-latest":   {},
	"claude-haiku-4-5":           {},
	"claude-haiku-4-5-20251001":  {},
	"claude-opus-4":              {},
	"claude-opus-4-20250514":     {},
	"claude-opus-4-1":            {},
	"claude-opus-4-1-20250805":   {},
	"claude-opus-4-5":            {},
	"claude-opus-4-5-20251101":   {},
	"claude-opus-4-6":            {},
	"claude-opus-4-7":            {},
	"claude-sonnet-4":            {},
	"claude-sonnet-4-20250514":   {},
	"claude-sonnet-4-5":          {},
	"claude-sonnet-4-5-20250929": {},
	"claude-sonnet-4-6":          {},
}

// UsesLegacySystemReminder reports whether model rejects a mid-conversation
// role=system turn. Unknown and future IDs are optimistic.
func UsesLegacySystemReminder(model string) bool {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if slash := strings.LastIndexByte(normalized, '/'); slash >= 0 {
		normalized = normalized[slash+1:]
	}

	_, legacy := legacySystemReminderModels[normalized]

	return legacy
}

// Detection is what DetectClient read of a request.
type Detection struct {
	Confirmed      bool
	ConfirmedShape bool
	HelperProfile  bool
	Entrypoint     string
	Subclient      string
}

var nativeClaudeEntrypoints = map[string]bool{
	"cli": true, "sdk-cli": true, "sdk-ts": true, "claude-vscode": true,
}

var claudeCodeSubclientByEntrypoint = map[string]string{
	"cli": "claude-code-cli", "sdk-cli": "claude-code-cli-sdk", "sdk-ts": "claude-code-sdk-ts",
	"claude-vscode": "claude-code-vscode", "mcp": "claude-code-mcp", "bench": "claude-code-bench",
}

// DetectClient mirrors CLIProxyAPI's strong-signal contract: a standard Messages
// request needs X-App, a plausible claude-cli User-Agent, the Claude Code beta
// and a valid metadata.user_id; count_tokens omits the user id. A measured
// native Haiku helper that omits claude-code-20250219 is recognized separately.
func DetectClient(headers http.Header, body item, countTokens bool) Detection {
	userAgent, validUserAgent := parseClaudeUserAgent(headerValue(headers, "User-Agent"))
	entrypoint := userAgent.entrypoint

	detection := Detection{
		Entrypoint: entrypoint, Subclient: claudeCodeSubclientByEntrypoint[entrypoint],
	}

	xAppCLI := isNativeXApp(headerValue(headers, "X-App"))
	plausibleUA := validUserAgent && plausibleUserAgentVersion(userAgent.version)
	betasPresent := headerContainsClaudeCodeBeta(headers)
	metadataUserID := stringAt(body, "metadata", "user_id")
	validMetadata := existsAt(body, "metadata", "user_id") && IsValidUserID(metadataUserID)
	nativeClient := nativeClaudeEntrypoints[entrypoint]

	standard := xAppCLI && plausibleUA && betasPresent && (countTokens || validMetadata)
	helper := nativeClient && !countTokens && !betasPresent && xAppCLI && plausibleUA && validMetadata &&
		matchesMeasuredHelper(headers, body, detection)

	detection.HelperProfile = helper
	detection.ConfirmedShape = standard || helper || (!countTokens && xAppCLI && plausibleUA && validMetadata &&
		detection.Subclient != "" && matchesMeasuredHaiku55Helper(headers, body, detection))
	detection.Confirmed = (standard || helper) && nativeClient

	return detection
}

// DetectBytes decodes a request body and detects the client.
func DetectBytes(headers http.Header, raw []byte, countTokens bool) Detection {
	body, err := normalizeBody(raw)
	if err != nil {
		return Detection{}
	}

	return DetectClient(headers, body, countTokens)
}

func isNativeXApp(value string) bool {
	return value == "cli" || value == "cli-bg"
}

func plausibleUserAgentVersion(candidate cliVersion) bool {
	baseline, ok := parseCLIVersion(defaultUserAgent)

	return ok && plausibleVersion(candidate, baseline)
}

// claudeCodeHelperBetaProfile is one measured markerless helper beta sequence.
func claudeCodeHelperBetaProfile(redactThinking bool, trailing ...string) string {
	betas := []string{claudeOAuthBeta, "interleaved-thinking-2025-05-14"}
	if redactThinking {
		betas = append(betas, claudeRedactThinkingBeta)
	}

	betas = append(betas, claudeThinkingTokenCountBeta, "context-management-2025-06-27", "prompt-caching-scope-2026-01-05")
	betas = append(betas, trailing...)

	return strings.Join(betas, ",")
}

type helperShape uint8

const (
	helperShapeNone helperShape = iota
	helperShapeMinimal
	helperShapeStructured
	helperShapeTitle280

	helperModel = "claude-haiku-4-5-20251001"
)

var measuredHelperProfiles = map[string]helperShape{
	claudeCodeHelperBetaProfile(true):  helperShapeMinimal,
	claudeCodeHelperBetaProfile(false): helperShapeMinimal,
	claudeCodeHelperBetaProfile(true,
		claudeAdvisorToolBeta, claudeStructuredOutputsBeta, claudeCacheDiagnosisBeta): helperShapeStructured,
	claudeCodeHelperBetaProfile(true, claudeStructuredOutputsBeta, claudeFallbackCreditBeta): helperShapeStructured,
	claudeCodeHelperBetaProfile(true, claudeStructuredOutputsBeta):                           helperShapeStructured,
	claudeCodeHelperBetaProfile(false, claudeStructuredOutputsBeta):                          helperShapeStructured,
	claudeCodeHelperBetaProfile(true, claudeStructuredOutputsBeta, claudeServerSideFallbackBeta,
		claudeFallbackCreditBeta, claudeCacheDiagnosisBeta): helperShapeTitle280,
}

func matchesMeasuredHelper(headers http.Header, body item, detection Detection) bool {
	if detection.Entrypoint != "cli" {
		return false
	}

	shape := measuredHelperProfiles[normalizedBetaHeader(headers)]
	if shape == helperShapeNone || helperBodyShape(body) != shape {
		return false
	}

	return measuredHelperHeadersMatch(headers) && measuredHelperSessionMatches(headers, body)
}

func measuredHelperHeadersMatch(headers http.Header) bool {
	expected := map[string]string{
		"Accept": "application/json", "Content-Type": "application/json", "X-Stainless-Lang": "js",
		"X-Stainless-Runtime": "node", "X-Stainless-Retry-Count": "0", "X-Stainless-Timeout": "600",
		"Anthropic-Version": "2023-06-01", "Anthropic-Dangerous-Direct-Browser-Access": "true",
	}

	for name, want := range expected {
		if headerValue(headers, name) != want {
			return false
		}
	}

	for _, name := range []string{
		"X-Stainless-Package-Version", "X-Stainless-Runtime-Version", "X-Stainless-OS", "X-Stainless-Arch",
	} {
		if headerValue(headers, name) == "" {
			return false
		}
	}

	if headerValue(headers, "X-Stainless-Async") != "" {
		return false
	}

	if headerValue(headers, "Accept-Encoding") != "gzip, deflate, br, zstd" {
		return false
	}

	if requestID := headerValue(headers, "X-Client-Request-Id"); requestID != "" {
		if _, err := uuid.Parse(requestID); err != nil {
			return false
		}
	}

	return true
}

func measuredHelperSessionMatches(headers http.Header, body item) bool {
	userID := stringAt(body, "metadata", "user_id")
	if !IsValidUserID(userID) {
		return false
	}

	var identity map[string]json.RawMessage
	if json.Unmarshal([]byte(userID), &identity) != nil {
		return false
	}

	if len(identity) < 3 {
		return false
	}

	for key := range identity {
		switch key {
		case "device_id", "account_uuid", "session_id", "parent_session_id":
		default:
			return false
		}
	}

	var sessionID string
	_ = json.Unmarshal(identity["session_id"], &sessionID)

	return headerValue(headers, claudeCodeSessionHeader) == sessionID
}

func helperBodyShape(body item) helperShape {
	minimalKeys := []string{"model", "max_tokens", "messages", "metadata"}
	structuredKeys := []string{
		"model", "messages", "system", "tools", "metadata", "max_tokens", "thinking", "temperature", "output_config", "stream",
	}
	title280Keys := []string{"model", "max_tokens", "messages", "metadata", "output_config"}

	var shape helperShape

	switch {
	case objectHasKeys(body, minimalKeys):
		shape = helperShapeMinimal
	case objectHasKeys(body, structuredKeys):
		shape = helperShapeStructured
	case objectHasKeys(body, title280Keys):
		shape = helperShapeTitle280
	default:
		return helperShapeNone
	}

	maxTokens, ok := numberAt(body, "max_tokens")
	if stringAt(body, "model") != helperModel || !ok {
		return helperShapeNone
	}

	messages := arrayAt(body, "messages")
	if len(messages) != 1 {
		return helperShapeNone
	}

	message, _ := messages[0].(item)
	if !objectHasKeys(message, []string{"role", "content"}) || stringAt(message, "role") != "user" {
		return helperShapeNone
	}

	switch shape {
	case helperShapeNone:
		return helperShapeNone
	case helperShapeStructured:
		// Handled below: the structured shape has the same content checks.
	case helperShapeMinimal:
		if maxTokens.String() != "1" {
			return helperShapeNone
		}

		if _, ok := message["content"].(string); !ok {
			return helperShapeNone
		}

		return shape
	case helperShapeTitle280:
		outputConfig := objectAt(body, "output_config")
		format := objectAt(outputConfig, "format")
		schema := objectAt(format, "schema")

		if maxTokens.String() != "80" || !objectHasKeys(outputConfig, []string{"format"}) ||
			!objectHasKeys(format, []string{"type", "schema"}) || stringAt(format, "type") != "json_schema" ||
			!objectHasKeys(schema, []string{"type"}) || stringAt(schema, "type") != "object" {
			return helperShapeNone
		}

		return shape
	}

	content := arrayAt(message, "content")
	if len(content) != 1 {
		return helperShapeNone
	}

	block, _ := content[0].(item)
	if !objectHasKeys(block, []string{"type", "text"}) || stringAt(block, "type") != "text" {
		return helperShapeNone
	}

	if !measuredHelperSystemMatches(body["system"]) {
		return helperShapeNone
	}

	if tools := arrayAt(body, "tools"); len(tools) != 0 {
		return helperShapeNone
	}

	thinking := objectAt(body, "thinking")
	outputConfig := objectAt(body, "output_config")
	format := objectAt(outputConfig, "format")
	schema := objectAt(format, "schema")
	properties := objectAt(schema, "properties")
	title := objectAt(properties, "title")

	if !objectHasKeys(thinking, []string{"type"}) || stringAt(thinking, "type") != "disabled" {
		return helperShapeNone
	}

	required := arrayAt(schema, "required")

	if !objectHasKeys(outputConfig, []string{"format"}) || !objectHasKeys(format, []string{"type", "schema"}) ||
		stringAt(format, "type") != "json_schema" ||
		!objectHasKeys(schema, []string{"type", "properties", "required", "additionalProperties"}) ||
		stringAt(schema, "type") != "object" || !objectHasKeys(properties, []string{"title"}) ||
		!objectHasKeys(title, []string{"type"}) || stringAt(title, "type") != "string" ||
		len(required) != 1 || required[0] != "title" ||
		at(schema, "additionalProperties") != false {
		return helperShapeNone
	}

	if maxTokens.String() != "32000" || at(body, "temperature") != json.Number("1") || at(body, "stream") != true {
		return helperShapeNone
	}

	return shape
}

func measuredHelperSystemMatches(system any) bool {
	blocks, ok := system.([]any)
	if !ok || len(blocks) != 3 {
		return false
	}

	for _, raw := range blocks {
		block, _ := raw.(item)
		if !objectHasKeys(block, []string{"type", "text"}) || stringAt(block, "type") != "text" {
			return false
		}
	}

	first, _ := blocks[0].(item)
	second, _ := blocks[1].(item)
	billing := stringAt(first, "text")

	return strings.HasPrefix(billing, "x-anthropic-billing-header:") &&
		measuredBillingCCH(billing) && strings.HasPrefix(stringAt(second, "text"), "You are Claude Code")
}

func measuredBillingCCH(billing string) bool {
	marker := strings.Index(billing, " cch=")
	if marker < 0 {
		return false
	}

	start := marker + len(" cch=")
	end := start + 5

	return end < len(billing) && billing[end] == ';' && isLowerHex([]byte(billing[start:end]))
}

// objectHasKeys reports whether a JSON object has exactly the keys want, in order.
func objectHasKeys(object item, want []string) bool {
	if len(object) != len(want) {
		return false
	}

	for _, key := range want {
		if !existsAt(object, key) {
			return false
		}
	}

	return true
}

func matchesMeasuredHaiku55Helper(headers http.Header, body item, detection Detection) bool {
	if !nativeClaudeEntrypoints[detection.Entrypoint] || stringAt(body, "model") != "claude-haiku-5-5" {
		return false
	}

	if !measuredHaiku55HelperHeadersMatch(headers) || !measuredHelperSessionMatches(headers, body) {
		return false
	}

	return measuredHaiku55HelperBodyMatches(body)
}

func measuredHaiku55HelperHeadersMatch(headers http.Header) bool {
	expected := map[string]string{
		"Accept": "application/json", "Content-Type": "application/json", "X-Stainless-Lang": "js",
		"X-Stainless-Runtime": "node", "X-Stainless-Retry-Count": "0", "X-Stainless-Timeout": "600",
		"Anthropic-Version": "2023-06-01", "Anthropic-Dangerous-Direct-Browser-Access": "true",
	}

	for name, want := range expected {
		if headerValue(headers, name) != want {
			return false
		}
	}

	for _, name := range []string{
		"X-Stainless-Package-Version", "X-Stainless-Runtime-Version", "X-Stainless-OS", "X-Stainless-Arch",
	} {
		if headerValue(headers, name) == "" {
			return false
		}
	}

	if !plausibleUserAgentVersion(mustParseCLIVersion(headerValue(headers, "User-Agent"))) {
		return false
	}

	if !plausiblePackageVersion(headerValue(headers, "X-Stainless-Package-Version")) ||
		!plausibleRuntimeVersion(headerValue(headers, "X-Stainless-Runtime-Version")) {
		return false
	}

	if headerValue(headers, "X-Stainless-Async") != "" ||
		headerValue(headers, "Accept-Encoding") != "gzip, deflate, br, zstd" {
		return false
	}

	betas := normalizedBetaHeader(headers)

	return strings.Contains(betas, "interleaved-thinking-2025-05-14") &&
		strings.Contains(betas, claudeThinkingTokenCountBeta) &&
		strings.Contains(betas, "context-management-2025-06-27")
}

func mustParseCLIVersion(userAgent string) cliVersion {
	version, _ := parseCLIVersion(userAgent)

	return version
}

func measuredHaiku55HelperBodyMatches(body item) bool {
	if _, ok := numberAt(body, "max_tokens"); !ok {
		return false
	}

	messages := arrayAt(body, "messages")
	if len(messages) != 1 {
		return false
	}

	message, _ := messages[0].(item)
	if stringAt(message, "role") != "user" {
		return false
	}

	tools := arrayAt(body, "tools")
	if tools == nil {
		return false
	}

	if len(tools) == 0 {
		format := objectAt(body, "output_config", "format")
		required := arrayAt(format, "schema", "required")

		return stringAt(format, "type") == "json_schema" &&
			stringAt(format, "schema", "type") == "object" &&
			stringAt(format, "schema", "properties", "title", "type") == "string" &&
			len(required) == 1 && required[0] == "title" &&
			at(format, "schema", "additionalProperties") == false
	}

	if len(tools) == 1 {
		tool, _ := tools[0].(item)

		return stringAt(tool, "name") == "web_search" && strings.HasPrefix(stringAt(tool, "type"), "web_search_")
	}

	return false
}
