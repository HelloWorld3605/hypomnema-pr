package claude

// Ported from CLIProxyAPI's internal/runtime/executor/claude_executor_request.go
// (applyClaudeHeadersWithDeviceProfile) at commit c5e4a6d6 (MIT License,
// Copyright (c) 2025 Luis Pater, Router-For.ME).
//
// The headers a request carries to api.anthropic.com under a subscription: the
// Claude Code identity, the per-request beta list, the first-party completion
// headers a gateway-pointed client omits, and the transport negotiation.

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// Wire is what a built request must send and what to commit once it answered.
type Wire struct {
	Headers map[string]string
	// Continuity is the request's continuity generation; zero for probes and
	// count_tokens.
	Continuity Continuity
}

// Commit advances continuity after a complete answer.
func (w *Wire) Commit(messageID, requestID string) {
	if w == nil {
		return
	}

	w.Continuity.Commit(messageID, requestID)
}

// WireKind is the shape of request being built.
type WireKind int

const (
	// WireCloaked is a client that is not Claude Code, dressed as it.
	WireCloaked WireKind = iota
	// WireConfirmed is a confirmed Claude Code client, passed through.
	WireConfirmed
	// WireCountTokens is /v1/messages/count_tokens.
	WireCountTokens
)

// WireOptions are the inputs of the header set.
type WireOptions struct {
	Kind       WireKind
	AccountID  string
	Session    string
	Entrypoint string
	Incoming   http.Header
	Body       item
	ExtraBetas []string
	Requested  map[string]bool
	OAuth      bool
	Plan       BillingPlan
}

// WireForBody builds the cloaked header set for an already-prepared body, for
// the gateway's other Messages callers (the web search).
func WireForBody(raw []byte, accountID, session, entrypoint string, oauth bool, extra []string) Wire {
	body, err := normalizeBody(raw)
	if err != nil {
		return Wire{}
	}

	return BuildWire(WireOptions{
		Kind: WireCloaked, AccountID: accountID, Session: session, Entrypoint: entrypoint,
		Body: body, ExtraBetas: extra, Requested: RequestedBetas("", extra), OAuth: oauth,
	})
}

// BuildWire assembles the header set for one request.
func BuildWire(opt WireOptions) Wire {
	profile, entrypoint := resolveWireProfile(opt)

	if opt.Entrypoint == "" {
		opt.Entrypoint = entrypoint
	}

	if opt.Plan.Entrypoint == "" {
		opt.Plan.Entrypoint = opt.Entrypoint
	}

	switch opt.Kind {
	case WireCountTokens:
		return Wire{Headers: countTokensHeaders(opt, profile)}
	case WireConfirmed:
		return Wire{Headers: confirmedHeaders(opt, profile), Continuity: opt.Plan.Continuity}
	default:
		return Wire{Headers: cloakedHeaders(opt, profile), Continuity: opt.Plan.Continuity}
	}
}

func resolveWireProfile(opt WireOptions) (DeviceProfile, string) {
	entrypoint := opt.Entrypoint
	if entrypoint == "" {
		entrypoint = "cli"
	}

	if opt.Kind == WireConfirmed {
		LearnDeviceProfile(deviceProfileScope(opt.AccountID, entrypoint), opt.Incoming)
	}

	return ResolveDeviceProfile(deviceProfileScope(opt.AccountID, entrypoint)), entrypoint
}

func deviceProfileScope(accountID, entrypoint string) string {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return ""
	}

	entrypoint = strings.ToLower(strings.TrimSpace(entrypoint))
	if entrypoint == "" || entrypoint == "cli" {
		return accountID
	}

	if nativeClaudeEntrypoints[entrypoint] {
		return accountID + "|subclient:" + entrypoint
	}

	return accountID + "|subclient:other"
}

// cloakedHeaders is the full CLI identity, for a client that is not Claude Code.
func cloakedHeaders(opt WireOptions, profile DeviceProfile) map[string]string {
	betas := Betas(opt.Body, opt.Requested, opt.OAuth, opt.Entrypoint)
	betas = appendCallerBetas(betas, opt)

	return identityHeaders(opt, profile, betas)
}

// countTokensHeaders keeps the measured count_tokens profile: the same identity,
// a smaller beta set, and no X-Stainless-Timeout.
func countTokensHeaders(opt WireOptions, profile DeviceProfile) map[string]string {
	betas := CountTokensBetas(opt.OAuth)

	if opt.Requested[claudeAdvisorToolBeta] || bodyHasAdvisorTool(opt.Body) {
		betas = withAdvisorToolBeta(betas)
	}

	betas = appendCallerBetas(betas, opt)

	return identityHeaders(opt, profile, betas)
}

// appendCallerBetas forwards caller betas the pinned profile does not manage:
// newer client features would otherwise fail outright (#5738). Managed betas
// are dropped, because appending them to the measured baseline produces a
// combination real Claude Code never sends.
func appendCallerBetas(base string, opt WireOptions) string {
	for _, beta := range strings.Split(normalizedBetaHeader(opt.Incoming), ",") {
		beta = strings.TrimSpace(beta)
		if beta == "" || isManagedBeta(beta) {
			continue
		}

		base = WithBetaAppended(base, beta)
	}

	for _, beta := range opt.ExtraBetas {
		beta = strings.TrimSpace(beta)
		if beta == "" || isManagedBeta(beta) {
			continue
		}

		base = WithBetaAppended(base, beta)
	}

	return base
}

func identityHeaders(opt WireOptions, profile DeviceProfile, betas string) map[string]string {
	headers := map[string]string{
		"User-Agent":                                profile.UserAgent,
		"X-Stainless-Package-Version":               profile.PackageVersion,
		"X-Stainless-Runtime-Version":               profile.RuntimeVersion,
		"X-Stainless-Os":                            profile.OS,
		"X-Stainless-Arch":                          profile.Arch,
		"Anthropic-Version":                         "2023-06-01",
		"Anthropic-Beta":                            betas,
		"Anthropic-Dangerous-Direct-Browser-Access": "true",
		"X-App":                   "cli",
		"X-Stainless-Retry-Count": "0",
		"X-Stainless-Runtime":     "node",
		"X-Stainless-Lang":        "js",
		"Connection":              "keep-alive",
		"Accept":                  "application/json",
		"Accept-Encoding":         "gzip, deflate, br, zstd",
		"X-Client-Request-Id":     newUUID(),
	}

	if opt.Kind != WireCountTokens {
		headers["X-Stainless-Timeout"] = "600"
	}

	if session := strings.TrimPrefix(opt.Session, "claude:"); session != "" {
		headers[claudeCodeSessionHeader] = session
	}

	if opt.Kind != WireCountTokens && !IsProbeOrHelper(opt.Body) {
		if !IsSubagentRequest(opt.Incoming, opt.Body) {
			headers["X-Claude-Code-Request-Class"] = "main"
		}

		promptID := opt.Plan.PromptID
		if promptID == "" {
			promptID = newUUID()
		}

		headers["X-Claude-Code-Prompt-Id"] = promptID
		headers["X-Claude-Code-Sandy-Plover"] = "[]"
	}

	if opt.Kind == WireCloaked && opt.Entrypoint != "" {
		headers["User-Agent"] = userAgentWithEntrypoint(profile.UserAgent, opt.Entrypoint)
	}

	return headers
}

// confirmedHeaders keeps the client's own fingerprint where it is plausible and
// completes the first-party fields a gateway-pointed client omits.
func confirmedHeaders(opt WireOptions, profile DeviceProfile) map[string]string {
	incoming := opt.Incoming

	betas := confirmedBetas(opt)

	headers := map[string]string{
		"User-Agent":                                profile.UserAgent,
		"X-Stainless-Package-Version":               profile.PackageVersion,
		"X-Stainless-Runtime-Version":               profile.RuntimeVersion,
		"X-Stainless-Os":                            profile.OS,
		"X-Stainless-Arch":                          profile.Arch,
		"Anthropic-Version":                         "2023-06-01",
		"Anthropic-Beta":                            betas,
		"Anthropic-Dangerous-Direct-Browser-Access": "true",
		"X-App":                   "cli",
		"X-Stainless-Retry-Count": "0",
		"X-Stainless-Runtime":     "node",
		"X-Stainless-Lang":        "js",
		"X-Stainless-Timeout":     "600",
		"Connection":              "keep-alive",
		"Accept":                  "application/json",
		"Accept-Encoding":         "gzip, deflate, br, zstd",
	}

	if session := strings.TrimPrefix(opt.Session, "claude:"); session != "" {
		headers[claudeCodeSessionHeader] = session
	}

	// A confirmed client's own values win; only what it omitted is filled.
	for _, name := range []string{
		"Anthropic-Version", "Anthropic-Dangerous-Direct-Browser-Access", "X-App",
		"X-Stainless-Retry-Count", "X-Stainless-Runtime", "X-Stainless-Lang", "X-Stainless-Timeout",
		"X-Stainless-Package-Version", "X-Stainless-Runtime-Version", "X-Stainless-Os", "X-Stainless-Arch",
		"X-Stainless-Async", "User-Agent", "X-Client-Request-Id", "Accept", "Accept-Encoding",
		claudeCodeSessionHeader, "X-Claude-Code-Agent-Id", "X-Claude-Code-Parent-Agent-Id",
		"X-Claude-Remote-Container-Id", "X-Claude-Remote-Session-Id", "X-Client-App",
		"X-Anthropic-Additional-Protection", "X-Claude-Code-Request-Class", "X-Claude-Code-Prompt-Id",
		"X-Claude-Code-Sandy-Plover", "X-Claude-Code-Agent-Type", "X-Claude-Code-Prev-Tool-Durations",
		"X-Claude-Code-Compaction", "X-Claude-Code-Context-Compacted",
	} {
		if value := headerValue(incoming, name); value != "" {
			headers[name] = value
		}
	}

	if headerValue(incoming, "X-Stainless-Async") != "async" {
		delete(headers, "X-Stainless-Async")
	}

	if headers["X-Client-Request-Id"] == "" {
		headers["X-Client-Request-Id"] = newUUID()
	}

	if !IsProbeOrHelper(opt.Body) {
		if !IsSubagentRequest(incoming, opt.Body) && headers["X-Claude-Code-Request-Class"] == "" {
			headers["X-Claude-Code-Request-Class"] = "main"
		}

		if promptID := opt.Plan.PromptID; promptID != "" {
			headers["X-Claude-Code-Prompt-Id"] = promptID
		} else if headers["X-Claude-Code-Prompt-Id"] == "" {
			headers["X-Claude-Code-Prompt-Id"] = newUUID()
		}

		if headers["X-Claude-Code-Sandy-Plover"] == "" {
			headers["X-Claude-Code-Sandy-Plover"] = "[]"
		}
	}

	return headers
}

// confirmedBetas restores the credential-scoped betas and the first-party
// betas genuine Claude Code drops on a proxy base URL.
func confirmedBetas(opt WireOptions) string {
	incomingBetas := normalizedBetaHeader(opt.Incoming)
	base := incomingBetas

	advisorNeeded := opt.Requested[claudeAdvisorToolBeta] || bodyHasAdvisorTool(opt.Body)

	if base == "" {
		base = Betas(opt.Body, opt.Requested, opt.OAuth, opt.Entrypoint)
	} else if advisorNeeded {
		base = withAdvisorToolBeta(base)
	}

	if opt.OAuth {
		isSubagent := IsSubagentRequest(opt.Incoming, opt.Body)
		isProbe := IsProbeOrHelper(opt.Body)
		subagent1h := isSubagent && SubagentRequests1h(opt.Incoming, opt.Body)
		includeExtended := (!isSubagent || subagent1h) && !isProbe

		if incomingBetas != "" {
			willMerge := !isProbe
			base = withOAuthCredentialBetas(base, includeExtended && !willMerge)

			if willMerge {
				baseline := Betas(opt.Body, opt.Requested, opt.OAuth, PassthroughEntrypoint(opt.Body, opt.Incoming))
				base = MergePassthroughFirstPartyBetas(base, baseline, includeExtended)
			}
		} else {
			base = withOAuthCredentialBetas(base, includeExtended)
		}
	}

	if !requestSupportsEffort(opt.Body) {
		base = withoutBeta(base, claudeEffortBeta)
	}

	if IsProbeOrHelper(opt.Body) {
		base = withoutBeta(base, claudeServerSideFallbackBeta)
		base = withoutBeta(base, claudeThinkingDisplayUpdatesBeta)
		base = withoutBeta(base, claudeExtendedCacheTTLBeta)
	}

	if stringAt(opt.Body, "thinking", "type") == "disabled" {
		base = withoutBeta(base, claudeThinkingDisplayUpdatesBeta)
	}

	if existsAt(opt.Body, "thinking", "block_binding") {
		base = withBetaAppended(base, claudeThinkingBindingBeta)
	}

	if objectAt(opt.Body, "diagnostics") != nil {
		base = withBetaAppended(base, claudeCacheDiagnosisBeta)
	}

	return base
}

func newUUID() string { return uuid.NewString() }

func withOAuthCredentialBetas(betas string, includeExtended bool) string {
	return WithOAuthCredentialBetas(betas, includeExtended)
}

func withAdvisorToolBeta(betas string) string {
	return WithAdvisorToolBeta(betas)
}

func withoutBeta(betas, remove string) string {
	return WithoutBeta(betas, remove)
}

func withBetaAppended(betas, add string) string {
	return WithBetaAppended(betas, add)
}

// userAgentWithEntrypoint replaces the entrypoint segment of a Claude Code UA.
func userAgentWithEntrypoint(userAgent, entrypoint string) string {
	entrypoint = strings.TrimSpace(entrypoint)
	if entrypoint == "" {
		return userAgent
	}

	trimmed := strings.TrimSpace(userAgent)

	prefix, comment, ok := strings.Cut(trimmed, "(")
	if !ok || !strings.HasSuffix(comment, ")") {
		return userAgent
	}

	comment = strings.TrimSuffix(comment, ")")
	fields := strings.Split(comment, ",")

	if len(fields) < 2 || !strings.EqualFold(strings.TrimSpace(fields[0]), "external") {
		return userAgent
	}

	fields[1] = " " + entrypoint

	return prefix + "(" + strings.Join(fields, ",") + ")"
}

// ExtractAndRemoveBetas lifts a body's "betas" array out of the request.
func ExtractAndRemoveBetas(body item) []string {
	raw, ok := body["betas"]
	if !ok {
		return nil
	}

	delete(body, "betas")

	switch value := raw.(type) {
	case []any:
		var betas []string

		for _, one := range value {
			if text, ok := one.(string); ok && strings.TrimSpace(text) != "" {
				betas = append(betas, text)
			}
		}

		return betas
	case string:
		if strings.TrimSpace(value) != "" {
			return []string{value}
		}
	}

	return nil
}
