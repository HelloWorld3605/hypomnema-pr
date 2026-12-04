package claude

// Ported from CLIProxyAPI's internal/runtime/executor/claude_executor_request.go
// at commit c5e4a6d6 (MIT License, Copyright (c) 2025 Luis Pater, Router-For.ME).
//
// The Anthropic-Beta list is per-request, not a fixed string: Claude Code
// 2.1.321 emits each capability only for the model or body shape that sends
// it, in a fixed relative order. Every function here mirrors that table.

import (
	"net/http"
	"slices"
	"strings"
)

const (
	claudeTokenCountingBeta          = "token-counting-2024-11-01"
	claudeFastModeBeta               = "fast-mode-2026-02-01"
	claudeOAuthBeta                  = "oauth-2025-04-20"
	claudeCodeBeta                   = "claude-code-20250219"
	claudeContext1MBeta              = "context-1m-2025-08-07"
	claudeMidConvSystemBeta          = "mid-conversation-system-2026-04-07"
	claudePerTurnControlBeta         = "per-turn-control-2026-07-01"
	claudePerTurnTimingBeta          = "timing-2026-09-09"
	claudeMidConvToolChangesBeta     = "mid-conversation-tool-changes-2026-07-01"
	claudeInlineToolsBeta            = "inline-tools-2026-09-15"
	claudeMidConvSystemClearAtBeta   = "mid-conversation-system-clear-at-2026-08-21"
	claudeDangerousToolUseBeta       = "dangerous-tool-use-2026-09-03"
	claudeAdvisorToolBeta            = "advisor-tool-2026-03-01"
	claudeAdvancedToolUseBeta        = "advanced-tool-use-2025-11-20"
	claudeToolProvenanceBeta         = "tool-provenance-2026-10-26"
	claudeEffortBeta                 = "effort-2025-11-24"
	claudeServerSideFallbackBeta     = "server-side-fallback-2026-06-01"
	claudeFallbackCreditBeta         = "fallback-credit-2026-06-01"
	claudeStructuredOutputsBeta      = "structured-outputs-2025-12-15"
	claudeThinkingDisplayUpdatesBeta = "thinking-display-updates-2026-08-18"
	claudeThinkingBindingBeta        = "thinking-binding-controls-2026-08-01"
	claudeThinkingResumptionBeta     = "thinking-resumption-2026-07-17"
	claudeExtendedCacheTTLBeta       = "extended-cache-ttl-2025-04-11"
	claudePromptCachingEvictBeta     = "prompt-caching-evict-2026-05-12"
	claudeCacheDiagnosisBeta         = "cache-diagnosis-2026-04-07"
	claudeRedactThinkingBeta         = "redact-thinking-2026-02-12"
	claudeAFKModeBeta                = "afk-mode-2026-01-31"
	claudeThinkingTokenCountBeta     = "thinking-token-count-2026-05-13"
	claudeMessageThreadsBeta         = "message-threads-2026-08-12"
)

// claudeCodeCLIConstantBetas are the betas Claude Code sends on every
// /v1/messages request from the "cli" entrypoint, excluding the leading
// claude-code-20250219.
var claudeCodeCLIConstantBetas = []string{
	"interleaved-thinking-2025-05-14",
	claudeRedactThinkingBeta,
	"context-management-2025-06-27",
	"prompt-caching-scope-2026-01-05",
}

// claudeCodeTrailingBetas are caller-supplied betas real Claude Code emits
// after effort-2025-11-24.
var claudeCodeTrailingBetas = []string{
	claudeServerSideFallbackBeta,
	claudeFallbackCreditBeta,
	claudeStructuredOutputsBeta,
}

var claudeManagedBetaSet = func() map[string]bool {
	managed := []string{
		claudeTokenCountingBeta, claudeFastModeBeta, claudeOAuthBeta, claudeCodeBeta, claudeContext1MBeta,
		claudeMidConvSystemBeta, claudePerTurnControlBeta, claudePerTurnTimingBeta, claudeMidConvToolChangesBeta,
		claudeInlineToolsBeta, claudeMidConvSystemClearAtBeta, claudeDangerousToolUseBeta, claudeAdvisorToolBeta,
		claudeAdvancedToolUseBeta, claudeToolProvenanceBeta, claudeEffortBeta, claudeServerSideFallbackBeta,
		claudeFallbackCreditBeta, claudeStructuredOutputsBeta, claudeThinkingDisplayUpdatesBeta,
		claudeThinkingBindingBeta, claudeThinkingResumptionBeta, claudeExtendedCacheTTLBeta,
		claudePromptCachingEvictBeta, claudeCacheDiagnosisBeta, claudeRedactThinkingBeta, claudeAFKModeBeta,
		claudeThinkingTokenCountBeta, claudeMessageThreadsBeta,
	}
	managed = append(managed, claudeCodeCLIConstantBetas...)
	managed = append(managed, claudeCodeTrailingBetas...)

	set := make(map[string]bool, len(managed))
	for _, beta := range managed {
		set[beta] = true
	}

	return set
}()

func isManagedBeta(beta string) bool {
	return claudeManagedBetaSet[strings.TrimSpace(beta)]
}

// RequestedBetas collects every beta the caller asked for.
func RequestedBetas(incoming string, extra []string) map[string]bool {
	requested := make(map[string]bool)

	for _, beta := range strings.Split(incoming, ",") {
		if beta = strings.TrimSpace(beta); beta != "" {
			requested[beta] = true
		}
	}

	for _, beta := range extra {
		if beta = strings.TrimSpace(beta); beta != "" {
			requested[beta] = true
		}
	}

	return requested
}

// Betas assembles the Anthropic-Beta baseline the way Claude Code 2.1.321 does.
func Betas(body item, requested map[string]bool, oauth bool, entrypoint string) string {
	betas := make([]string, 0, len(claudeCodeCLIConstantBetas)+len(claudeCodeTrailingBetas)+12)
	isProbeOrHelper := IsProbeOrHelper(body)
	isQuotaProbe := IsQuotaProbe(body)
	model := stringAt(body, "model")
	claudeCodeAfterScope := isHaiku55Model(model)

	if !isQuotaProbe && !claudeCodeAfterScope {
		betas = append(betas, claudeCodeBeta)
	}

	if oauth {
		betas = append(betas, claudeOAuthBeta)
	}

	if requested[claudeContext1MBeta] {
		betas = append(betas, claudeContext1MBeta)
	}

	redactThinking := !thinkingDisplaySet(body) && !strings.EqualFold(strings.TrimSpace(entrypoint), "sdk-cli")

	for _, beta := range claudeCodeCLIConstantBetas {
		if beta == claudeRedactThinkingBeta && !redactThinking {
			continue
		}

		betas = append(betas, beta)
	}

	if !isQuotaProbe && claudeCodeAfterScope {
		betas = append(betas, claudeCodeBeta)
	}

	if !UsesLegacySystemReminder(model) {
		if requested[claudeMidConvSystemBeta] {
			betas = append(betas, claudeMidConvSystemBeta)
		}

		if includePerTurnControl(body, requested) {
			betas = append(betas, claudePerTurnControlBeta)
		}

		if includePerTurnTiming(body, requested) {
			betas = append(betas, claudePerTurnTimingBeta)
		}

		if !isSonnet5Model(model) {
			betas = append(betas, claudeMidConvToolChangesBeta)
		}

		if includeInlineTools(body, requested) {
			betas = append(betas, claudeInlineToolsBeta)
		}
	} else {
		if includePerTurnControl(body, requested) {
			betas = append(betas, claudePerTurnControlBeta)
		}

		if includePerTurnTiming(body, requested) {
			betas = append(betas, claudePerTurnTimingBeta)
		}
	}

	if requested[claudeAdvisorToolBeta] || bodyHasAdvisorTool(body) {
		betas = append(betas, claudeAdvisorToolBeta)
	}

	if !isQuotaProbe || requested[claudeThinkingTokenCountBeta] {
		betas = append(betas, claudeThinkingTokenCountBeta)
	}

	if requested[claudeAdvancedToolUseBeta] || bodyUsesAdvancedToolUse(body) {
		betas = append(betas, claudeAdvancedToolUseBeta)
	}

	if (!isQuotaProbe && !isProbeOrHelper) || requested[claudeToolProvenanceBeta] {
		betas = append(betas, claudeToolProvenanceBeta)
	}

	if !UsesLegacySystemReminder(model) && includeMidConvClearAt(body, requested) {
		betas = append(betas, claudeMidConvSystemClearAtBeta)
	}

	if requestSupportsEffort(body) {
		betas = append(betas, claudeEffortBeta)
	}

	if requested[claudeDangerousToolUseBeta] || existsAt(body, "safeguards") {
		betas = append(betas, claudeDangerousToolUseBeta)
	}

	if !isProbeOrHelper && (requested[claudeServerSideFallbackBeta] || existsAt(body, "fallbacks")) {
		betas = append(betas, claudeServerSideFallbackBeta)
	}

	shouldIncludeFallbackCredit := requested[claudeFallbackCreditBeta] ||
		existsAt(body, "fallback_credit_token") ||
		(oauth && existsAt(body, "fallbacks"))
	if shouldIncludeFallbackCredit {
		betas = append(betas, claudeFallbackCreditBeta)
	}

	for _, beta := range claudeCodeTrailingBetas {
		if beta == claudeServerSideFallbackBeta || beta == claudeFallbackCreditBeta {
			continue
		}

		if requested[beta] {
			betas = append(betas, beta)
		}
	}

	thinkingType := stringAt(body, "thinking", "type")
	if requested[claudeThinkingBindingBeta] || existsAt(body, "thinking", "block_binding") ||
		(!isProbeOrHelper && modelUsesProgressDisplay(model) && thinkingType != "disabled") {
		betas = append(betas, claudeThinkingBindingBeta)
	}

	if !isProbeOrHelper && thinkingType != "disabled" &&
		(requested[claudeThinkingDisplayUpdatesBeta] || thinkingDisplayUpdates(body)) {
		betas = append(betas, claudeThinkingDisplayUpdatesBeta)
	}

	if requested[claudeThinkingResumptionBeta] {
		betas = append(betas, claudeThinkingResumptionBeta)
	}

	if requestUsesFastMode(body, requested) {
		betas = append(betas, claudeFastModeBeta)
	}

	if requested[claudeAFKModeBeta] {
		betas = append(betas, claudeAFKModeBeta)
	}

	if !isProbeOrHelper {
		includeExtended := (oauth && !IsSubagentRequest(nil, body)) ||
			requested[claudeExtendedCacheTTLBeta] ||
			PayloadHas1hTTL(body)
		if includeExtended {
			betas = append(betas, claudeExtendedCacheTTLBeta)
		}
	}

	if requested[claudePromptCachingEvictBeta] || jsonContains(body, `"evict_on_complete"`) {
		betas = append(betas, claudePromptCachingEvictBeta)
	}

	if objectAt(body, "diagnostics") != nil {
		betas = append(betas, claudeCacheDiagnosisBeta)
	}

	if requested[claudeMessageThreadsBeta] || objectAt(body, "thread") != nil {
		betas = append(betas, claudeMessageThreadsBeta)
	}

	return strings.Join(betas, ",")
}

func jsonContains(body item, needle string) bool {
	return jsonMayContain(body, needle)
}

// claudeCountTokensBetas is the fixed profile Claude Code sends to
// /v1/messages/count_tokens.
var claudeCountTokensBetas = []string{
	claudeCodeBeta,
	"interleaved-thinking-2025-05-14",
	"context-management-2025-06-27",
	claudeTokenCountingBeta,
}

// CountTokensBetas is the count_tokens profile for a credential.
func CountTokensBetas(oauth bool) string {
	betas := make([]string, 0, len(claudeCountTokensBetas)+1)
	betas = append(betas, claudeCodeBeta)

	if oauth {
		betas = append(betas, claudeOAuthBeta)
	}

	betas = append(betas, claudeCountTokensBetas[1:]...)

	return strings.Join(betas, ",")
}

// WithCountTokensOAuthBeta inserts the OAuth beta after claude-code-20250219.
func WithCountTokensOAuthBeta(betas string) string {
	parts := make([]string, 0, len(claudeCountTokensBetas)+1)
	seen := make(map[string]bool)

	for _, beta := range strings.Split(betas, ",") {
		if beta = strings.TrimSpace(beta); beta != "" && !seen[beta] {
			parts = append(parts, beta)
			seen[beta] = true
		}
	}

	if seen[claudeOAuthBeta] {
		return strings.Join(parts, ",")
	}

	insertAt := 0
	if len(parts) > 0 && parts[0] == claudeCodeBeta {
		insertAt = 1
	}

	parts = append(parts, "")
	copy(parts[insertAt+1:], parts[insertAt:])
	parts[insertAt] = claudeOAuthBeta

	return strings.Join(parts, ",")
}

// WithOAuthCredentialBetas restores the credential-scoped betas that describe
// the selected upstream OAuth account rather than caller capability.
func WithOAuthCredentialBetas(betas string, includeExtendedCacheTTL bool) string {
	parts := make([]string, 0, 16)
	seen := make(map[string]bool)

	for _, beta := range strings.Split(betas, ",") {
		if beta = strings.TrimSpace(beta); beta != "" && !seen[beta] {
			parts = append(parts, beta)
			seen[beta] = true
		}
	}

	if !seen[claudeOAuthBeta] {
		insertAt := 0
		if len(parts) > 0 && parts[0] == claudeCodeBeta {
			insertAt = 1
		}

		parts = append(parts, "")
		copy(parts[insertAt+1:], parts[insertAt:])
		parts[insertAt] = claudeOAuthBeta
	}

	if includeExtendedCacheTTL && !seen[claudeExtendedCacheTTLBeta] {
		parts = append(parts, claudeExtendedCacheTTLBeta)
	}

	return strings.Join(parts, ",")
}

// claudeFirstPartyBetaCanonicalOrder defines the relative wire order of known
// Claude Code betas.
var claudeFirstPartyBetaCanonicalOrder = []string{
	claudeCodeBeta, claudeOAuthBeta, claudeContext1MBeta, "interleaved-thinking-2025-05-14",
	claudeRedactThinkingBeta, "context-management-2025-06-27", "prompt-caching-scope-2026-01-05",
	claudeMidConvSystemBeta, claudePerTurnControlBeta, claudePerTurnTimingBeta, claudeMidConvToolChangesBeta,
	claudeInlineToolsBeta, claudeAdvisorToolBeta, claudeThinkingTokenCountBeta, claudeAdvancedToolUseBeta,
	claudeToolProvenanceBeta, claudeMidConvSystemClearAtBeta, claudeEffortBeta, claudeDangerousToolUseBeta,
	claudeServerSideFallbackBeta, claudeFallbackCreditBeta, claudeStructuredOutputsBeta,
	claudeThinkingBindingBeta, claudeThinkingDisplayUpdatesBeta, claudeThinkingResumptionBeta,
	claudeFastModeBeta, claudeAFKModeBeta, claudeExtendedCacheTTLBeta, claudePromptCachingEvictBeta,
	claudeCacheDiagnosisBeta, claudeMessageThreadsBeta,
}

// claudePassthroughFirstPartyBetas are the betas genuine Claude Code drops when
// ANTHROPIC_BASE_URL points somewhere other than api.anthropic.com.
var claudePassthroughFirstPartyBetas = map[string]bool{
	"prompt-caching-scope-2026-01-05": true,
	claudeToolProvenanceBeta:          true,
	claudeMidConvSystemClearAtBeta:    true,
	claudeThinkingBindingBeta:         true,
	claudeCacheDiagnosisBeta:          true,
}

// MergePassthroughFirstPartyBetas merges the first-party betas into the
// incoming header in first-party wire order.
func MergePassthroughFirstPartyBetas(incoming, baseline string, includeExtendedCacheTTL bool) string {
	parts := make([]string, 0, 20)
	seen := make(map[string]bool, 20)

	for _, beta := range strings.Split(incoming, ",") {
		if beta = strings.TrimSpace(beta); beta != "" && !seen[beta] {
			parts = append(parts, beta)
			seen[beta] = true
		}
	}

	baselineBetas := make([]string, 0, 20)
	for _, beta := range strings.Split(baseline, ",") {
		if beta = strings.TrimSpace(beta); beta != "" {
			baselineBetas = append(baselineBetas, beta)
		}
	}

	indexInParts := func(target string) int {
		for idx, existing := range parts {
			if existing == target {
				return idx
			}
		}

		return -1
	}

	canonicalIndex := func(target string) int {
		for idx, known := range claudeFirstPartyBetaCanonicalOrder {
			if known == target {
				return idx
			}
		}

		return -1
	}

	for i, beta := range baselineBetas {
		allowed := claudePassthroughFirstPartyBetas[beta] ||
			(includeExtendedCacheTTL && beta == claudeExtendedCacheTTLBeta)
		if !allowed || seen[beta] {
			continue
		}

		order := claudeFirstPartyBetaCanonicalOrder

		anchorIdx := canonicalIndex(beta)
		if anchorIdx < 0 {
			order = baselineBetas
			anchorIdx = i
		}

		insertAt := len(parts)
		placed := false

		for j := anchorIdx - 1; j >= 0; j-- {
			if pos := indexInParts(order[j]); pos >= 0 {
				insertAt = pos + 1
				placed = true

				break
			}
		}

		if !placed {
			for j := anchorIdx + 1; j < len(order); j++ {
				if pos := indexInParts(order[j]); pos >= 0 {
					insertAt = pos

					break
				}
			}
		}

		parts = slices.Insert(parts, insertAt, beta)
		seen[beta] = true
	}

	return strings.Join(parts, ",")
}

// WithBetaInCanonicalOrder inserts beta at its canonical first-party position.
func WithBetaInCanonicalOrder(existing, beta string) string {
	beta = strings.TrimSpace(beta)
	if beta == "" {
		return existing
	}

	parts := make([]string, 0, 20)

	for _, part := range strings.Split(existing, ",") {
		if part = strings.TrimSpace(part); part != "" {
			if part == beta {
				return existing
			}

			parts = append(parts, part)
		}
	}

	canonicalIdx := -1
	for idx, known := range claudeFirstPartyBetaCanonicalOrder {
		if known == beta {
			canonicalIdx = idx

			break
		}
	}

	indexInParts := func(target string) int {
		for idx, candidate := range parts {
			if candidate == target {
				return idx
			}
		}

		return -1
	}

	if canonicalIdx < 0 {
		return strings.Join(append(parts, beta), ",")
	}

	insertAt := len(parts)
	placed := false

	for j := canonicalIdx - 1; j >= 0; j-- {
		if pos := indexInParts(claudeFirstPartyBetaCanonicalOrder[j]); pos >= 0 {
			insertAt = pos + 1
			placed = true

			break
		}
	}

	if !placed {
		for j := canonicalIdx + 1; j < len(claudeFirstPartyBetaCanonicalOrder); j++ {
			if pos := indexInParts(claudeFirstPartyBetaCanonicalOrder[j]); pos >= 0 {
				insertAt = pos

				break
			}
		}
	}

	parts = slices.Insert(parts, insertAt, beta)

	return strings.Join(parts, ",")
}

// WithoutBeta removes one beta from a comma-separated list.
func WithoutBeta(betas, remove string) string {
	parts := strings.Split(betas, ",")
	out := make([]string, 0, len(parts))

	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" && part != remove {
			out = append(out, part)
		}
	}

	return strings.Join(out, ",")
}

// WithBetaAppended appends beta unless it is already present.
func WithBetaAppended(betas, beta string) string {
	beta = strings.TrimSpace(beta)
	if beta == "" {
		return betas
	}

	for _, existing := range strings.Split(betas, ",") {
		if strings.TrimSpace(existing) == beta {
			return betas
		}
	}

	if strings.TrimSpace(betas) == "" {
		return beta
	}

	return betas + "," + beta
}

// WithExtendedCacheTTLBeta appends the extended-cache beta unless present.
func WithExtendedCacheTTLBeta(betas string) string {
	return withBetaAtEnd(betas, claudeExtendedCacheTTLBeta)
}

func withBetaAtEnd(betas, add string) string {
	parts := make([]string, 0, 16)
	seen := make(map[string]bool)

	for _, beta := range strings.Split(betas, ",") {
		if beta = strings.TrimSpace(beta); beta != "" && !seen[beta] {
			parts = append(parts, beta)
			seen[beta] = true
		}
	}

	if !seen[add] {
		parts = append(parts, add)
	}

	return strings.Join(parts, ",")
}

// WithAdvisorToolBeta ensures the advisor beta sits before advanced-tool-use
// and effort.
func WithAdvisorToolBeta(betas string) string {
	if strings.TrimSpace(betas) == "" {
		return claudeAdvisorToolBeta
	}

	parts := make([]string, 0, 16)
	seen := make(map[string]bool)

	for _, beta := range strings.Split(betas, ",") {
		if beta = strings.TrimSpace(beta); beta != "" && beta != claudeAdvisorToolBeta && !seen[beta] {
			parts = append(parts, beta)
			seen[beta] = true
		}
	}

	insertAt := len(parts)

	for index, beta := range parts {
		if beta == claudeAdvancedToolUseBeta || beta == claudeEffortBeta ||
			beta == claudeServerSideFallbackBeta || beta == claudeFallbackCreditBeta ||
			beta == claudeStructuredOutputsBeta || beta == claudeFastModeBeta ||
			beta == claudeAFKModeBeta || beta == claudeExtendedCacheTTLBeta ||
			beta == claudeCacheDiagnosisBeta {
			insertAt = index

			break
		}
	}

	parts = append(parts, "")
	copy(parts[insertAt+1:], parts[insertAt:])
	parts[insertAt] = claudeAdvisorToolBeta

	return strings.Join(parts, ",")
}

// PassthroughEntrypoint reads the entrypoint from the billing header, the
// User-Agent's "(external, X)" segment, or the CLI default.
func PassthroughEntrypoint(body item, headers http.Header) string {
	system := arrayAt(body, "system")

	var billing string
	if len(system) > 0 {
		first, _ := system[0].(item)
		billing = stringAt(first, "text")
	} else {
		billing = stringAt(body, "system")
	}

	if entrypoint := billingTagValue(billing, "cc_entrypoint"); entrypoint != "" {
		return entrypoint
	}

	if userAgent := headerValue(headers, "User-Agent"); userAgent != "" {
		if start := strings.Index(userAgent, "(external,"); start >= 0 {
			rest := userAgent[start+len("(external,"):]
			if end := strings.IndexByte(rest, ')'); end >= 0 {
				if entrypoint := strings.TrimSpace(rest[:end]); entrypoint != "" {
					return entrypoint
				}
			}
		}
	}

	return "cli"
}

func canonicalModel(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if slash := strings.LastIndexByte(model, '/'); slash >= 0 {
		model = model[slash+1:]
	}

	return model
}

func isHaikuModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "haiku")
}

func isOpus55Model(model string) bool {
	model = canonicalModel(model)

	return model == "claude-opus-5-5" || strings.HasPrefix(model, "claude-opus-5-5[")
}

func isSonnet55Model(model string) bool {
	model = canonicalModel(model)

	return model == "claude-sonnet-5-5" || strings.HasPrefix(model, "claude-sonnet-5-5-") ||
		strings.HasPrefix(model, "claude-sonnet-5-5[")
}

func isSonnet5Model(model string) bool {
	model = canonicalModel(model)
	if isSonnet55Model(model) {
		return false
	}

	return model == "claude-sonnet-5" || strings.HasPrefix(model, "claude-sonnet-5-") ||
		strings.HasPrefix(model, "claude-sonnet-5[")
}

func isHaiku55Model(model string) bool {
	model = canonicalModel(model)

	return model == "claude-haiku-5-5" || strings.HasPrefix(model, "claude-haiku-5-5-") ||
		strings.HasPrefix(model, "claude-haiku-5-5[") || model == "claude-haiku-5.5" ||
		strings.HasPrefix(model, "claude-haiku-5.5-") || strings.HasPrefix(model, "claude-haiku-5.5[")
}

func isFable52Model(model string) bool {
	model = canonicalModel(model)

	for _, prefix := range []string{"claude-fable-5-2", "claude-fable-5.2"} {
		if model == prefix || strings.HasPrefix(model, prefix+"-") || strings.HasPrefix(model, prefix+"[") {
			return true
		}
	}

	return false
}

func isFable51Model(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))

	for _, target := range []string{"fable-5-1", "fable-5.1", "mythos-5-1", "mythos-5.1"} {
		idx := strings.Index(m, target)
		if idx != -1 {
			nextIdx := idx + len(target)
			if nextIdx >= len(m) || m[nextIdx] < '0' || m[nextIdx] > '9' {
				return true
			}
		}
	}

	return false
}

func modelUsesProgressDisplay(model string) bool {
	return isOpus55Model(model) || isFable51Model(model) || isFable52Model(model) ||
		isSonnet5Model(model) || isSonnet55Model(model) || isHaiku55Model(model)
}

func modelHasPerTurnEffort(model string) bool {
	return isOpus55Model(model) || strings.HasPrefix(canonicalModel(model), "claude-fable-5-1") ||
		isFable52Model(model) || isSonnet55Model(model) || isHaiku55Model(model)
}

func modelHasPerTurnTiming(model string) bool {
	model = canonicalModel(model)
	if isHaiku55Model(model) {
		return false
	}

	return modelHasPerTurnEffort(model) || strings.HasPrefix(model, "claude-mythos-5-1") ||
		strings.HasPrefix(model, "claude-mythos-5-2") || strings.HasPrefix(model, "claude-mythos-5.2")
}

func includePerTurnControl(body item, requested map[string]bool) bool {
	if requested[claudePerTurnControlBeta] {
		return true
	}

	return modelHasPerTurnEffort(stringAt(body, "model"))
}

func includePerTurnTiming(body item, requested map[string]bool) bool {
	if requested[claudePerTurnTimingBeta] {
		return true
	}

	if !modelHasPerTurnTiming(stringAt(body, "model")) {
		return false
	}

	if existsAt(body, "output_config", "timing") {
		return true
	}

	for _, raw := range arrayAt(body, "messages") {
		message, _ := raw.(item)
		if existsAt(message, "output_config", "timing") {
			return true
		}
	}

	return false
}

func includeInlineTools(body item, requested map[string]bool) bool {
	if requested[claudeInlineToolsBeta] {
		return true
	}

	for _, raw := range arrayAt(body, "messages") {
		message, _ := raw.(item)

		for _, rawPart := range arrayAt(message, "content") {
			part, _ := rawPart.(item)
			if strings.EqualFold(strings.TrimSpace(stringAt(part, "type")), "tool_addition") &&
				existsAt(part, "tool", "definition") {
				return true
			}
		}
	}

	return false
}

func includeMidConvClearAt(body item, requested map[string]bool) bool {
	if requested[claudeMidConvSystemClearAtBeta] || modelUsesProgressDisplay(stringAt(body, "model")) {
		return true
	}

	for _, raw := range arrayAt(body, "messages") {
		message, _ := raw.(item)
		if existsAt(message, "clear_at") {
			return true
		}
	}

	return false
}

func requestSupportsEffort(body item) bool {
	if IsProbeOrHelper(body) {
		return false
	}

	model := strings.ToLower(strings.TrimSpace(stringAt(body, "model")))
	if isHaikuModel(model) && !isHaiku55Model(model) {
		return false
	}

	thinkingType := strings.ToLower(strings.TrimSpace(stringAt(body, "thinking", "type")))

	return thinkingType != "disabled"
}

// RequestSupportsEffort is exported for the header pipeline.
func RequestSupportsEffort(body item) bool { return requestSupportsEffort(body) }

func thinkingDisplayUpdates(body item) bool {
	display := stringAt(body, "thinking", "display")

	return strings.EqualFold(strings.TrimSpace(display), "updates")
}

// ThinkingDisplaySet reports whether the request carries a thinking.display.
func ThinkingDisplaySet(body item) bool { return thinkingDisplaySet(body) }

func thinkingDisplaySet(body item) bool {
	display, ok := at(body, "thinking", "display").(string)

	return ok && strings.TrimSpace(display) != ""
}

func bodyUsesAdvancedToolUse(body item) bool {
	for _, raw := range arrayAt(body, "tools") {
		tool, _ := raw.(item)

		toolType := strings.ToLower(strings.TrimSpace(stringAt(tool, "type")))
		if strings.HasPrefix(toolType, "tool_search_tool_") {
			return true
		}

		if boolAt(tool, "defer_loading") || existsAt(tool, "input_examples") || existsAt(tool, "allowed_callers") {
			return true
		}
	}

	return false
}

func bodyHasAdvisorTool(body item) bool {
	for _, raw := range arrayAt(body, "tools") {
		tool, _ := raw.(item)
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(stringAt(tool, "type"))), "advisor_") {
			return true
		}
	}

	return false
}

func requestUsesFastMode(body item, requested map[string]bool) bool {
	if requested[claudeFastModeBeta] {
		return true
	}

	return strings.EqualFold(strings.TrimSpace(stringAt(body, "speed")), "fast")
}
