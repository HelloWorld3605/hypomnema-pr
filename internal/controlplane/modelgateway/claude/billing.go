package claude

// Ported from CLIProxyAPI's internal/runtime/executor/claude_executor_cloaking.go
// and helps/claude_diagnostics.go at commit c5e4a6d6 (MIT License, Copyright
// (c) 2025 Luis Pater, Router-For.ME).
//
// The billing block Claude Code prepends to its system prompt, including the
// per-turn fields a client pointed at a gateway omits (cc_prev_req,
// cc_prompt_id, cc_turn_origin, cc_prompt_index, cc_turn_index), and the
// continuity that carries them across turns.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
)

const (
	continuityTTL          = time.Hour
	continuityMaxEntries   = 4096
	continuityEvictBatch   = 256
	billingFingerprintSalt = "59cf53e54c78"
)

// fingerprint is the three-hex build fingerprint in cc_version.
func fingerprint(messageText, version string) string {
	units := utf16.Encode([]rune(messageText))

	var sampled [3]uint16
	for i, idx := range [...]int{4, 7, 20} {
		sampled[i] = '0'
		if idx < len(units) {
			sampled[i] = units[idx]
		}
	}

	sum := sha256.Sum256([]byte(billingFingerprintSalt + string(utf16.Decode(sampled[:])) + version))

	return hex.EncodeToString(sum[:])[:3]
}

// BillingFingerprint is exported for tests.
func BillingFingerprint(messageText, version string) string { return fingerprint(messageText, version) }

// BillingMessageText is the first user message's text, skipping the currentDate
// and context reminders Claude Code inserts ahead of it.
func BillingMessageText(body item) string {
	messages := arrayAt(body, "messages")

	for _, raw := range messages {
		message, _ := raw.(item)
		if stringAt(message, "role") != "user" {
			continue
		}

		if text, ok := message["content"].(string); ok {
			return text
		}

		for _, rawPart := range arrayAt(message, "content") {
			part, _ := rawPart.(item)
			if stringAt(part, "type") != "text" {
				continue
			}

			text := stringAt(part, "text")
			if !isCurrentDateReminder(text) && !isContextReminder(text) {
				return text
			}
		}

		return ""
	}

	return ""
}

func isContextReminder(text string) bool {
	return strings.HasPrefix(text, "<system-reminder>") && strings.Contains(text, "</system-reminder>")
}

func isCurrentDateReminder(text string) bool {
	return strings.HasPrefix(text,
		"<system-reminder>\nAs you answer the user's questions, you can use the following context:\n"+
			"# currentDate\nToday's date is ")
}

// BillingOptions is one billing block to generate.
type BillingOptions struct {
	Signing             bool
	Version             string
	MessageText         string
	Entrypoint          string
	IsSubagent          bool
	PrevReq             string
	PromptID            string
	TurnOrigin          string
	PromptIndex         int
	TurnIndex           int
	IncludeTurnCounters bool
}

// BillingHeader builds x-anthropic-billing-header for one request.
func BillingHeader(opt BillingOptions) string {
	entrypoint := opt.Entrypoint
	if entrypoint == "" {
		entrypoint = "cli"
	}

	version := opt.Version
	if version == "" {
		version = CLIVersion
	}

	var builder strings.Builder
	builder.WriteString("x-anthropic-billing-header: cc_version=")
	builder.WriteString(version)
	builder.WriteByte('.')
	builder.WriteString(fingerprint(opt.MessageText, version))
	builder.WriteString("; cc_entrypoint=")
	builder.WriteString(entrypoint)
	builder.WriteByte(';')

	if opt.Signing {
		builder.WriteString(" cch=00000;")
	}

	if opt.IsSubagent {
		builder.WriteString(" cc_is_subagent=true;")
	}

	if opt.Signing {
		if opt.PrevReq != "" {
			builder.WriteString(" cc_prev_req=")
			builder.WriteString(opt.PrevReq)
			builder.WriteByte(';')
		}

		if opt.PromptID != "" {
			builder.WriteString(" cc_prompt_id=")
			builder.WriteString(opt.PromptID)
			builder.WriteByte(';')
		}

		if opt.TurnOrigin == "human" || opt.TurnOrigin == "sdk" {
			builder.WriteString(" cc_turn_origin=")
			builder.WriteString(opt.TurnOrigin)
			builder.WriteByte(';')

			if opt.IncludeTurnCounters && opt.PromptID != "" {
				promptIndex := max(opt.PromptIndex, 0)
				turnIndex := max(opt.TurnIndex, 1)
				fmt.Fprintf(&builder, " cc_prompt_index=%d; cc_turn_index=%d;", promptIndex, turnIndex)
			}
		}
	}

	return builder.String()
}

// TurnOrigin maps an entrypoint to the cc_turn_origin value.
func TurnOrigin(entrypoint string) string {
	switch strings.ToLower(strings.TrimSpace(entrypoint)) {
	case "sdk-cli", "sdk-ts", "sdk-py":
		return "sdk"
	default:
		return "human"
	}
}

// BillingTags reads cc_prev_req and cc_prompt_id from an existing billing block.
func BillingTags(body item) (prevReq, promptID string) {
	billing := billingTextFromBody(body)
	if billing == "" || !strings.HasPrefix(billing, "x-anthropic-billing-header:") {
		return "", ""
	}

	if prev := billingTagValue(billing, "cc_prev_req"); prev != "" && claudeRequestIDPattern.MatchString(prev) {
		prevReq = prev
	}

	if id := billingTagValue(billing, "cc_prompt_id"); isValidPromptID(id) {
		promptID = strings.ToLower(id)
	}

	return prevReq, promptID
}

// ExtractClaudeBillingTags is the exported tag reader (ported name).
func ExtractClaudeBillingTags(body item) (prevReq, promptID string) { return BillingTags(body) }

func billingTextFromBody(body item) string {
	system := arrayAt(body, "system")

	if len(system) > 0 {
		first, _ := system[0].(item)

		return stringAt(first, "text")
	}

	return stringAt(body, "system")
}

func billingTagValue(billing, key string) string {
	if !strings.HasPrefix(billing, "x-anthropic-billing-header:") || key == "" {
		return ""
	}

	needle := key + "="

	searchFrom := len("x-anthropic-billing-header:")
	for searchFrom < len(billing) {
		relative := strings.Index(billing[searchFrom:], needle)
		if relative < 0 {
			return ""
		}

		candidate := searchFrom + relative
		prev := billing[candidate-1]
		if prev == ':' || prev == ';' || prev == ' ' || prev == '\t' {
			value := billing[candidate+len(needle):]
			if end := strings.IndexByte(value, ';'); end >= 0 {
				value = value[:end]
			}

			return strings.TrimSpace(value)
		}

		searchFrom = candidate + len(needle)
	}

	return ""
}

// continuityEntry is the committed state of one conversation.
type continuityEntry struct {
	previousMessageID string
	previousRequestID string
	promptID          string
	promptIndex       int
	turnIndex         int
	hasPrompt         bool
	committedSequence uint64
	lastAccess        uint64
	expiresAt         time.Time
}

// Continuity carries one request's continuity state to its commit.
type Continuity struct {
	key         string
	sequence    uint64
	promptID    string
	prevReq     string
	promptIdx   int
	turnIdx     int
	hasCounters bool
	valid       bool
}

var continuityStore = struct {
	sync.Mutex
	entries      map[string]continuityEntry
	nextSequence uint64
	nextAccess   uint64
}{entries: map[string]continuityEntry{}}

// BeginContinuity starts one request generation for an account and session.
func BeginContinuity(accountID, session string, newTurn bool, explicitPromptID string) Continuity {
	accountID = strings.TrimSpace(accountID)
	session = strings.TrimSpace(session)
	if accountID == "" || session == "" {
		return Continuity{}
	}

	digest := sha256.Sum256([]byte(accountID + "\x00" + session))
	key := hex.EncodeToString(digest[:])
	now := time.Now()

	continuityStore.Lock()
	defer continuityStore.Unlock()

	cleanupContinuityLocked(now)

	entry, found := continuityStore.entries[key]
	if !found || (!entry.expiresAt.IsZero() && now.After(entry.expiresAt)) {
		if !found {
			evictContinuityLocked()
		}

		entry = continuityEntry{}
	}

	continuityStore.nextSequence++
	sequence := continuityStore.nextSequence

	activePromptID := entry.promptID
	explicit := strings.TrimSpace(explicitPromptID)
	explicitValid := explicit != "" && isValidPromptID(explicit)

	startedNewPrompt := false

	switch {
	case explicitValid:
		normalized := strings.ToLower(explicit)
		startedNewPrompt = entry.hasPrompt && !strings.EqualFold(normalized, entry.promptID)
		activePromptID = normalized
	case newTurn || activePromptID == "":
		startedNewPrompt = entry.hasPrompt
		activePromptID = uuid.NewString()
	}

	var promptIndex, turnIndex int

	switch {
	case !entry.hasPrompt:
		promptIndex, turnIndex = 0, 1
	case startedNewPrompt:
		promptIndex, turnIndex = entry.promptIndex+1, 1
	default:
		promptIndex, turnIndex = entry.promptIndex, max(entry.turnIndex+1, 2)
	}

	continuityStore.nextAccess++
	entry.lastAccess = continuityStore.nextAccess
	entry.expiresAt = now.Add(continuityTTL)
	continuityStore.entries[key] = entry

	return Continuity{
		key: key, sequence: sequence, promptID: activePromptID, prevReq: entry.previousRequestID,
		promptIdx: promptIndex, turnIdx: turnIndex, hasCounters: true, valid: true,
	}
}

// PromptID is the cc_prompt_id this request carries.
func (c Continuity) PromptID() string { return c.promptID }

// PreviousRequestID is the last committed upstream request id.
func (c Continuity) PreviousRequestID() string { return c.prevReq }

// PreviousMessageID is the last committed upstream message id.
func (c Continuity) PreviousMessageID() string {
	continuityStore.Lock()
	defer continuityStore.Unlock()

	if entry, ok := continuityStore.entries[c.key]; ok {
		return entry.previousMessageID
	}

	return ""
}

// Commit advances continuity once a complete answer was observed.
func (c Continuity) Commit(messageID, requestID string) {
	messageID = strings.TrimSpace(messageID)
	requestID = strings.TrimSpace(requestID)
	if c.key == "" || c.sequence == 0 || messageID == "" {
		return
	}

	now := time.Now()

	continuityStore.Lock()
	defer continuityStore.Unlock()

	entry, ok := continuityStore.entries[c.key]
	if !ok || (!entry.expiresAt.IsZero() && now.After(entry.expiresAt)) || c.sequence < entry.committedSequence {
		return
	}

	continuityStore.nextAccess++
	entry.previousMessageID = messageID

	if claudeRequestIDPattern.MatchString(requestID) {
		entry.previousRequestID = requestID
	} else {
		entry.previousRequestID = ""
	}

	if valid := strings.TrimSpace(c.promptID); valid != "" && isValidPromptID(valid) {
		entry.promptID = strings.ToLower(valid)
	}

	if c.hasCounters {
		entry.promptIndex = max(c.promptIdx, 0)
		entry.turnIndex = max(c.turnIdx, 1)
		entry.hasPrompt = true
	}

	entry.committedSequence = c.sequence
	entry.lastAccess = continuityStore.nextAccess
	entry.expiresAt = now.Add(continuityTTL)
	continuityStore.entries[c.key] = entry
}

func cleanupContinuityLocked(now time.Time) {
	for key, entry := range continuityStore.entries {
		if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
			delete(continuityStore.entries, key)
		}
	}
}

func evictContinuityLocked() {
	if len(continuityStore.entries) < continuityMaxEntries {
		return
	}

	type candidate struct {
		key        string
		lastAccess uint64
	}

	candidates := make([]candidate, 0, len(continuityStore.entries))
	for key, entry := range continuityStore.entries {
		candidates = append(candidates, candidate{key: key, lastAccess: entry.lastAccess})
	}

	for i := 0; i < len(candidates); i++ {
		for j := i + 1; j < len(candidates); j++ {
			if candidates[j].lastAccess < candidates[i].lastAccess {
				candidates[i], candidates[j] = candidates[j], candidates[i]
			}
		}
	}

	count := min(continuityEvictBatch, len(candidates))
	for _, candidate := range candidates[:count] {
		delete(continuityStore.entries, candidate.key)
	}
}

func resetContinuityForTest() {
	continuityStore.Lock()
	continuityStore.entries = map[string]continuityEntry{}
	continuityStore.nextSequence = 0
	continuityStore.nextAccess = 0
	continuityStore.Unlock()
}

// InjectDiagnostics writes diagnostics.previous_message_id, the field genuine
// Claude Code sends on a first-party request and a gateway-pointed client omits.
func InjectDiagnostics(body item, previousMessageID string) {
	if previousMessageID == "" {
		body["diagnostics"] = item{"previous_message_id": nil}

		return
	}

	body["diagnostics"] = item{"previous_message_id": previousMessageID}
}

// CompleteBillingTurnFields appends the first-party turn fields to an existing
// billing block. Caller-supplied tags are preserved.
func CompleteBillingTurnFields(body item, opt BillingOptions) bool {
	system := arrayAt(body, "system")

	var (
		billing  string
		isString bool
	)

	switch {
	case len(system) > 0:
		first, _ := system[0].(item)
		billing = stringAt(first, "text")
	case stringAt(body, "system") != "":
		billing = stringAt(body, "system")
		isString = true
	default:
		return false
	}

	if !strings.HasPrefix(billing, "x-anthropic-billing-header:") {
		return false
	}

	updated := strings.TrimSpace(billing)
	changed := false

	appendTag := func(key, value string) {
		if value == "" || billingTagValue(updated, key) != "" {
			return
		}

		if !strings.HasSuffix(updated, ";") {
			updated += ";"
		}

		updated += " " + key + "=" + value + ";"
		changed = true
	}

	appendTag("cc_prev_req", opt.PrevReq)
	appendTag("cc_prompt_id", opt.PromptID)

	if !opt.IsSubagent {
		entrypoint := billingTagValue(updated, "cc_entrypoint")
		if entrypoint == "" {
			entrypoint = opt.Entrypoint
		}

		appendTag("cc_turn_origin", TurnOrigin(entrypoint))

		if opt.IncludeTurnCounters && billingTagValue(updated, "cc_prompt_id") != "" {
			promptIndex := max(opt.PromptIndex, 0)
			turnIndex := max(opt.TurnIndex, 1)

			appendTag("cc_prompt_index", fmt.Sprintf("%d", promptIndex))
			appendTag("cc_turn_index", fmt.Sprintf("%d", turnIndex))
		}
	}

	if !changed {
		return false
	}

	if isString {
		body["system"] = []any{item{"type": "text", "text": updated}}

		return true
	}

	system[0] = item{"type": "text", "text": updated}
	body["system"] = system

	return true
}

// BillingPlan is the billing state computed for one request.
type BillingPlan struct {
	Text       string
	PromptID   string
	PrevReq    string
	Continuity Continuity
	IsSubagent bool
	Entrypoint string
}

// PlanBilling computes the billing block and continuity for one request.
func PlanBilling(
	accountID, session string, body item, oauth bool, entrypoint string, incoming http.Header, countTokens bool,
) BillingPlan {
	profile := ResolveDeviceProfile(accountID)

	plan := BillingPlan{Entrypoint: entrypoint}
	if plan.Entrypoint == "" {
		plan.Entrypoint = "cli"
	}

	if countTokens {
		return plan
	}

	isProbeOrHelper := IsProbeOrHelper(body)
	plan.IsSubagent = IsSubagentRequest(incoming, body)

	if isProbeOrHelper {
		plan.Text = BillingHeader(BillingOptions{
			Signing: oauth, Version: profile.Version(), MessageText: BillingMessageText(body),
			Entrypoint: plan.Entrypoint,
		})

		return plan
	}

	existingPrevReq, existingPromptID := BillingTags(body)

	continuity := BeginContinuity(accountID, session, IsNewPromptTurn(body), existingPromptID)
	plan.Continuity = continuity

	prevReq := existingPrevReq
	if prevReq == "" {
		prevReq = continuity.PreviousRequestID()
	}

	promptID := existingPromptID
	if promptID == "" {
		promptID = continuity.PromptID()
	}

	plan.PrevReq = prevReq
	plan.PromptID = promptID

	turnOrigin := ""
	includeCounters := false

	if !plan.IsSubagent {
		turnOrigin = TurnOrigin(plan.Entrypoint)
		includeCounters = true // The gateway's only upstream is api.anthropic.com.
	}

	plan.Text = BillingHeader(BillingOptions{
		Signing: oauth, Version: profile.Version(), MessageText: BillingMessageText(body),
		Entrypoint: plan.Entrypoint, IsSubagent: plan.IsSubagent,
		PrevReq: prevReq, PromptID: promptID, TurnOrigin: turnOrigin,
		PromptIndex: continuity.promptIdx, TurnIndex: continuity.turnIdx, IncludeTurnCounters: includeCounters,
	})

	return plan
}
