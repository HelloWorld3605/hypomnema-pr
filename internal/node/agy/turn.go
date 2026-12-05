package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Ported from 9router-go's internal/acp/agy/turn.go (MIT); the provider failure notices and the quota words are
// Orca's (src/main/acp/acp-dialects/antigravity-executor-error.ts, antigravity-quota-notice.ts,
// src/shared/agent-accounts/antigravity/antigravity-quota-words.ts), and the environment Orca's too
// (antigravity-acp-environment-sanitizer.ts).

// The failures a turn reports, by kind (nodeproto.AgyErr*).
var (
	ErrAuth   = errors.New("agy authentication failed; the account needs a new sign-in")
	ErrQuota  = errors.New("agy quota exhausted")
	ErrPolicy = errors.New("agy account disabled or policy violation")
	// ErrVerification: Google wants the account verified before it serves it (issue #2009).
	ErrVerification = errors.New("agy: Google asks for the account to be verified")
	ErrBinary       = errors.New("agy is not available on this node")
	ErrNoModel      = errors.New("the account's agy does not offer the model")
	ErrStall        = errors.New("agy returned only a status message and no answer")
	// ErrRefusal is the model's refusal (stop reason refusal); 9router-go reads it as ErrPolicy, which here would
	// take the account out of use for the request's content.
	ErrRefusal = errors.New("the model refused the request")
	// ErrNativeTool is agy starting one of its own tools: they run in the account's home, not at the client, so the
	// turn ends (Hermes plugin design.md 3.4, which kills the run on the ACTIVE event).
	ErrNativeTool = errors.New("agy started one of its own tools; only the client's tools may act")
	// ErrRelayAgent is agy failing to load the relay agent or its --ide-mcp-port tool bridge (issue #2026); the turn
	// fails before any prompt runs, never silently on agy's default agent.
	ErrRelayAgent = errors.New("agy relay agent setup failed")
)

// TurnEvent is one thing a turn shows: text, thinking or a call of a client's tool.
type TurnEvent struct {
	Kind     UpdateKind
	Text     string
	ToolCall *MCPCall
	// Usage is the turn's consumption, on an UpdateUsage event (issue #1996).
	Usage *nodeproto.Usage
}

// TurnOptions are one turn's account and tools.
type TurnOptions struct {
	// AccountRoot is the account's own home on the node.
	AccountRoot string
	// Credentials are written into the home before agy starts.
	Credentials Credentials
	// MCPTools are the client's tools on the loopback bridge; none makes the turn text only.
	MCPTools []MCPTool
	// FallbackNC is the hypomnema-node executable used to supply a loopback-only `nc` wrapper when system `nc`
	// is missing from PATH. Empty preserves the fail-fast `nc` check.
	FallbackNC string
}

// runTurn runs one prompt on a warm worker of the account and gives what it shows to onEvent until the turn ends.
// The client leaving cancels the prompt (session/cancel) and keeps the worker; a fault of the agent drops it.
func runTurn(ctx context.Context, pool *Pool, opts TurnOptions, bin, model string, chat *ChatRequest,
	onEvent func(TurnEvent),
) error {
	l, err := pool.acquire(ctx, opts, bin, model)
	if err != nil {
		return err
	}
	defer l.release() //nolint:contextcheck // The worker and its refill belong to the pool, not the turn.

	bridge := l.entry.bridge

	sid := l.sid
	if sid == "" {
		sid, err = l.newSession(ctx, model)
		if err != nil {
			return err
		}
	}

	bridge.beginTurn(sid)
	defer bridge.endTurn()

	prompt := BuildPrompt(chat, l.entry.acceptsImages)

	if err := streamPrompt(ctx, l.entry.client, sid, prompt, bridge, onEvent); err != nil {
		l.dirty = ctx.Err() == nil

		return err
	}

	return nil
}

// selectModel switches the session to the model asked for. agy answers -32602 "Unknown model ID" for a model the
// account does not offer: that fails, rather than serving the account's default in its place.
func selectModel(ctx context.Context, client *Client, sessionID, model string) error {
	if model == "" {
		return nil
	}

	_, err := client.Call(ctx, "session/set_model", map[string]any{"sessionId": sessionID, "modelId": model})
	if err == nil {
		return nil
	}

	var rpcErr *rpcError
	if errors.As(err, &rpcErr) {
		if rpcErr.Code == jsonRPCMethodNotFound {
			return nil // An older agy has no switch and takes session/new's model.
		}

		if rpcErr.Code == jsonRPCInvalidParams && strings.Contains(strings.ToLower(rpcErr.Message), "unknown model") {
			return fmt.Errorf("%w: agy does not offer %q", ErrNoModel, model)
		}
	}

	return classifyError(err)
}

// errStatusOnly says agy ended a turn with only a "checking … in the background" line and no answer.
var errStatusOnly = errors.New("agy: status-only turn")

// nudgePrompt is sent on the same session when agy defers the answer.
const nudgePrompt = "Continue and finish the previous request now. Provide the actual answer in this turn; do not " +
	"defer it to the background."

// streamPrompt runs one prompt, and when agy ends it with only a deferred-status line, nudges it on the same session
// up to two times; a turn that only ever defers is ErrStall, so the gateway moves on.
func streamPrompt(ctx context.Context, client *Client, sid string, prompt []PromptBlock, bridge *MCPBridge,
	onEvent func(TurnEvent),
) error {
	for attempt := range 3 {
		current := prompt
		if attempt > 0 {
			current = []PromptBlock{{Type: "text", Text: nudgePrompt}}
		}

		err := streamPromptOnce(ctx, client, sid, current, bridge, onEvent)
		if !errors.Is(err, errStatusOnly) {
			return err
		}
	}

	return fmt.Errorf("%w: agy kept deferring the answer to the background", ErrStall)
}

// streamPromptOnce sends one prompt and gives the session's updates to onEvent until the turn ends.
//
// agy reports a fatal fault (a dead credential, a used-up quota, a banned account) as ordinary text after "⚠" and
// ends the turn with end_turn, not as a JSON-RPC error. The turn's leading text is held until real output shows the
// turn is alive, and a lone diagnostic becomes a classified error, never a billed answer.
func streamPromptOnce(ctx context.Context, client *Client, sid string, prompt []PromptBlock, bridge *MCPBridge,
	onEvent func(TurnEvent),
) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	turnCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()

	promptResult := make(chan json.RawMessage, 1)
	promptErr := make(chan error, 1)

	go func() {
		res, err := client.Call(turnCtx, "session/prompt", map[string]any{"sessionId": sid, "prompt": prompt})
		if err != nil {
			promptErr <- err

			return
		}

		promptResult <- res
	}()

	cancelPrompt := func() {
		_ = client.Notification("session/cancel", map[string]any{"sessionId": sid})
	}

	var lead strings.Builder

	leadAlive := false // real output was seen; the leading text is no longer suspect

	// emit checks the caller's context right after each event: onEvent may end it (the client left), and the
	// prompt's result may arrive in the same pass; success after that would bill a canceled turn.
	emit := func(ev TurnEvent) error {
		onEvent(ev)

		if err := ctx.Err(); err != nil {
			cancelPrompt()

			return err
		}

		return nil
	}

	flushLead := func() error {
		if lead.Len() == 0 {
			return nil
		}

		text := lead.String()
		lead.Reset()

		return emit(TurnEvent{Kind: UpdateText, Text: text})
	}

	// settle decides a turn that ended with only its leading text.
	settle := func() error {
		d := strings.TrimSpace(lead.String())
		if leadAlive {
			return nil
		}

		if isAgentDiagnostic(d) {
			return classifyError(fmt.Errorf("agy: %s", d))
		}

		if isDeferredStatus(d) {
			return errStatusOnly
		}

		return flushLead()
	}

	handleNote := func(note notification) (bool, error) {
		if note.Method != "session/update" && note.Method != "$/update" {
			return false, nil
		}

		if other := noteSession(note.Params); other != "" && other != sid {
			return false, nil // A late update of a session this worker served before.
		}

		kind, text, err := ParseUpdate(note.Params)
		if err != nil {
			return false, nil //nolint:nilerr // An update that does not parse is skipped.
		}

		switch kind {
		case UpdateText:
			if text == "" {
				return false, nil
			}

			if leadAlive {
				if err := emit(TurnEvent{Kind: UpdateText, Text: text}); err != nil {
					return true, err
				}

				return false, nil
			}

			lead.WriteString(text)

			if !isAgentDiagnosticPrefix(lead.String()) && !isDeferredStatus(lead.String()) {
				leadAlive = true

				if err := flushLead(); err != nil {
					return true, err
				}
			}
		case UpdateThinking:
			leadAlive = true

			if err := flushLead(); err != nil {
				return true, err
			}

			if err := emit(TurnEvent{Kind: UpdateThinking, Text: text}); err != nil {
				return true, err
			}
		case UpdateError:
			return true, classifyError(fmt.Errorf("agy: %s", text))
		case UpdateDone:
			return true, settle()
		case UpdateToolCall:
			// agy calls the client's tools through the bridge, so its updates of those are advisory; one of
			// agy's own tools acting on the node ends the turn.
			if nativeToolStarted(note.Params, bridge) {
				cancelPrompt()

				return true, ErrNativeTool
			}
		case UpdateIgnore, UpdateUsage:
		}

		return false, nil
	}

	for {
		// select picks a ready case at random: the caller leaving is checked first.
		if err := ctx.Err(); err != nil {
			cancelPrompt()

			return err
		}

		select {
		case <-ctx.Done():
			cancelPrompt()

			select {
			case err := <-promptErr:
				_ = err // The caller left: the prompt's own end says nothing more.
			case <-promptResult:
			case <-client.done:
			case <-time.After(cancelGrace):
			}

			drainNotifications(client)

			return ctx.Err()
		case err := <-promptErr:
			return classifyError(err)
		case res := <-promptResult:
			// dispatch queues every update before it delivers the prompt's answer: drain them first.
			for drained := false; !drained; {
				select {
				case note := <-client.Notifications():
					if done, err := handleNote(note); done {
						return err
					}
				default:
					drained = true
				}
			}

			if u := FinalUsage(res); u != nil {
				if err := emit(TurnEvent{Kind: UpdateUsage, Usage: u}); err != nil {
					return err
				}
			}

			text, stop := FinalResult(res)
			if text != "" {
				whole := strings.TrimSpace(lead.String() + text)
				if !leadAlive && isDeferredStatus(whole) {
					return errStatusOnly
				}

				if !leadAlive && isAgentDiagnostic(whole) {
					return classifyError(fmt.Errorf("agy: %s", whole))
				}

				if err := flushLead(); err != nil {
					return err
				}

				leadAlive = true

				if err := emit(TurnEvent{Kind: UpdateText, Text: text}); err != nil {
					return err
				}
			}

			if err := settle(); err != nil {
				return err
			}

			return stopReasonError(stop)
		case note := <-client.Notifications():
			if done, err := handleNote(note); done {
				return err
			}
		case call := <-bridgeCalls(bridge):
			if err := flushLead(); err != nil {
				return err
			}

			if err := emit(TurnEvent{Kind: UpdateToolCall, ToolCall: &call}); err != nil {
				return err
			}

			// The turn ends here: the client runs the tool and sends its result next. The prompt still runs in
			// agy, so it is canceled, and the worker kept.
			cancelPrompt()

			// The canceled prompt's answer carries what the turn consumed (Hermes acp_adapter/server.py:1071-1079
			// answers a canceled prompt with its usage), so it is read for that usage, waiting at most
			// cancelGrace as for a client that left (9router-go internal/acp/agy/turn.go:376-384; omp waits for
			// the same answer, host.ts:637-658). The updates that come before it are the canceled prompt's own.
			if u := canceledUsage(promptResult, promptErr, client); u != nil {
				onEvent(TurnEvent{Kind: UpdateUsage, Usage: u})
			}

			return nil
		case <-client.done:
			return classifyError(client.processError())
		}
	}
}

// cancelGrace is how long a turn waits for the answer of a prompt it canceled (9router-go
// internal/acp/agy/turn.go:383).
const cancelGrace = 2 * time.Second

// canceledUsage waits up to cancelGrace for the answer of a prompt canceled after a tool call, and gives its usage,
// nil when it has none, fails, or does not come in time. The updates agy sends before it are the canceled prompt's
// and are dropped, so the worker's next turn does not read them.
func canceledUsage(result <-chan json.RawMessage, failed <-chan error, client *Client) *nodeproto.Usage {
	defer drainNotifications(client)

	timer := time.NewTimer(cancelGrace)
	defer timer.Stop()

	for {
		select {
		case res := <-result:
			return FinalUsage(res)
		case err := <-failed:
			_ = err // A canceled prompt's failure says nothing of its usage.

			return nil
		case <-client.done:
			return nil
		case <-timer.C:
			return nil
		case <-client.Notifications():
		}
	}
}

// drainNotifications drops the updates already queued.
func drainNotifications(client *Client) {
	for {
		select {
		case <-client.Notifications():
		default:
			return
		}
	}
}

// nativeKinds are the ACP tool kinds that read, write or run something on the node. An MCP call is "other".
var nativeKinds = map[string]bool{"read": true, "edit": true, "delete": true, "move": true, "search": true,
	"execute": true, "fetch": true}

// mcpToolTitle is how agy titles a call to the MCP server's tools: "call_mcp_tool" (Hermes),
// "mcp_ide-tools_<name>" (omp), or "Run mcp_ide-tools_<name>" (agy 1.5.24 live probe).
var mcpToolTitle = regexp.MustCompile(`^(?:call_mcp_tool|(?:Run\s+)?mcp_ide-tools_\S+)$`)

// nativeToolStarted says a tool_call update is one of agy's own tools: a kind that acts on the node whose title is
// not an MCP call. Only the parsed title is compared, whole, never the payload.
//
// Adapted from oh-my-pi (MIT) packages/ai/src/providers/antigravity-cli/host.ts, #onUpdate: it takes an MCP call
// by its title (MCP_TOOL_NAME) and ignores the rest of a tool_call.
func nativeToolStarted(params json.RawMessage, bridge *MCPBridge) bool {
	var outer struct {
		Update json.RawMessage `json:"update"`
	}

	if json.Unmarshal(params, &outer) != nil {
		return false
	}

	payload := params
	if len(outer.Update) > 0 {
		payload = outer.Update // the flat shape carries kind and title on params itself
	}

	var u struct {
		Kind  string `json:"kind"`
		Title string `json:"title"`
	}

	if json.Unmarshal(payload, &u) != nil || !nativeKinds[strings.ToLower(u.Kind)] {
		return false
	}

	title := strings.TrimSpace(u.Title)
	if mcpToolTitle.MatchString(title) {
		return false
	}

	if bridge != nil {
		for _, t := range bridge.tools {
			if strings.EqualFold(title, t.Name) {
				return false
			}
		}
	}

	return true
}

// noteSession is the session an update names, "" when it names none.
func noteSession(params json.RawMessage) string {
	var p struct {
		SessionID string `json:"sessionId"`
	}

	_ = json.Unmarshal(params, &p)

	return p.SessionID
}

// isDeferredStatus says a whole turn is one of agy's "I'll check the model/config in the background" lines (9router-
// go: English, or the model's translation, "latar belakang").
func isDeferredStatus(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" || len(t) > 300 || strings.Contains(t, "\n") {
		return false
	}

	hasCheck := strings.Contains(t, "checking") || strings.Contains(t, "check ") || strings.Contains(t, "model") ||
		strings.Contains(t, "configur") || strings.Contains(t, "konfigurasi")
	hasBackground := strings.Contains(t, "background") || strings.Contains(t, "latar belakang")

	return hasCheck && hasBackground
}

// diagnosticMarkers are the words of agy's own fault lines (9router-go, from agy 1.5.x's strings).
var diagnosticMarkers = []string{
	"failed to construct executor",
	"plan model not specified",
	"needs sign-in", "needs sign in", "needs setup",
	"quota", "rate limit", "rate_limit",
	"unauthorized", "invalid_grant", "authentication",
	"permission denied",
	// Google's ban of the account (live capture 2026-12-03, agy 1.5.23).
	"disabled in this account", "violation of terms of service",
	"not have a valid license",
}

// Orca's provider failure notices: a Google RPC status or an executor or request error, alone after "⚠"
// (antigravity-executor-error.ts, GOOGLE_RPC_STATUS_ERROR and EXECUTOR_OR_REQUEST_ERROR). A blank line between
// paragraphs is the model's prose.
var (
	//nolint:misspell // Google's own status word.
	googleRPCStatusError = regexp.MustCompile(`^\x{26a0} (?:CANCELLED|UNKNOWN|INVALID_ARGUMENT|DEADLINE_EXCEEDED|` +
		`NOT_FOUND|ALREADY_EXISTS|PERMISSION_DENIED|RESOURCE_EXHAUSTED|FAILED_PRECONDITION|ABORTED|OUT_OF_RANGE|` +
		`UNIMPLEMENTED|INTERNAL|UNAVAILABLE|DATA_LOSS|UNAUTHENTICATED) \(code (?:[45]\d{2}|[1-9]|1[0-6])\)` +
		`(?::(?: |$|\r?\n)|$)`)
	executorOrRequestError = regexp.MustCompile(`^\x{26a0} (?:(?:agent executor error|failed to construct executor|` +
		`request failed \(code [45]\d{2}\)|request failed with status [45]\d{2}):(?: |$|\r?\n)|` +
		`request failed with empty body \(code [45]\d{2}\)$)`)
	blankLine = regexp.MustCompile(`\r?\n[ \t]*\r?\n`)
)

// Orca's quota notice: agy's own lead after "⚠", on one line no longer than a notice (antigravity-quota-notice.ts,
// QUOTA_NOTICE_LEAD and MAX_NOTICE_LENGTH). Only these leads are agy's; other warning prose naming a quota is the
// model's.
var quotaNoticeLead = regexp.MustCompile(`^\x{26a0} (?:Individual quota reached|You have exhausted your ` +
	`(?:quota|capacity) on this model)\b`)

const maxNoticeLength = 2048

// isQuotaNotice says text is wholly agy's notice that the account or model ran out of quota (Orca's
// isAntigravityQuotaNotice).
func isQuotaNotice(text string) bool {
	if len(text) > maxNoticeLength {
		return false
	}

	t := strings.TrimSpace(text)

	return !strings.Contains(t, "\n") && quotaNoticeLead.MatchString(t)
}

// verificationNotice is agy's line when Google wants the account verified: "⚠ Verification Required" alone, as seen
// on a new account (zm, 2026-12-04, issue #2009). Only this whole trimmed line is agy's.
var verificationNotice = regexp.MustCompile(`(?i)^\x{26a0} verification required$`)

// isVerificationNotice says text is wholly agy's notice that the account must be verified (Orca's rule for the
// quota notice, bounded to this exact trimmed line).
func isVerificationNotice(text string) bool {
	if len(text) > maxNoticeLength {
		return false
	}

	t := strings.TrimSpace(text)

	return !strings.Contains(t, "\n") && verificationNotice.MatchString(t)
}

// isAgentDiagnostic says a whole turn's text is one of agy's fault lines rather than the model's answer: "⚠" and a
// marker (9router-go), or a quota or provider failure notice (Orca).
func isAgentDiagnostic(text string) bool {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "⚠") {
		return false
	}

	if isQuotaNotice(text) || isVerificationNotice(text) {
		return true
	}

	lower := strings.ToLower(t)
	if httpStatus403.MatchString(lower) {
		return true
	}

	for _, marker := range diagnosticMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}

	return !blankLine.MatchString(t) && (googleRPCStatusError.MatchString(t) || executorOrRequestError.MatchString(t))
}

// warningFaultLead matches agy's own single-line "⚠" account, auth, ban and quota banners anchored right after "⚠ "
// (9router-go's agy 1.5.x strings and live capture 2026-12-03), so streamed warning prose such as
// "⚠ Note: check your quota setting before rerunning." is never misclassified.
var warningFaultLead = regexp.MustCompile(`(?i)^\x{26a0} (?:` +
	`needs sign[- ]in\b|needs setup\b|` +
	`unauthorized(?::| |$)|invalid_grant\b|authentication (?:failed|required)\b|` +
	`quota exhausted\b|` +
	`(?:gemini|this service) has been disabled in this account\b|` +
	`you do not have a valid license\b)`)

// Non-"⚠" fault notices from agy: Orca's TURN_FAILURE_NOTICE (stablyai/orca@15a131ce,
// src/main/acp/acp-dialects/antigravity-dialect.ts:206-210) and Hermes's vendor digests
// (rhgo1749/hermes-antigravity-acp@73b8e7be, scripts/antigravity-acp-mux.py:35-50,108-131).
// Each is anchored to the vendor's full prefix and bounded by maxNoticeLength and whole-line/blank-line guards
// so prose like "Agent execution error: the quota retry is covered by tests." is never misclassified.
const rejectedKeyNotice = "API key not valid. Please pass a valid API key."

var (
	// Orca TURN_FAILURE_NOTICE: single-line Gemini client creation failure.
	orcaExecutionErrorNotice = regexp.MustCompile(`^Agent execution error: failed to create Gemini client: [^\n]*$`)
	// Hermes _VENDOR_EXECUTION_PREFIX: exact vendor execution-error sentinel.
	hermesExecutionErrorNotice = regexp.MustCompile(`^Agent execution error: Agent execution terminated due to error\.`)
	// Hermes _VENDOR_CONNECTION_PREFIX (also covers Orca's "Failed to rebuild agent:" detail): exact server.py
	// disconnect prefix, deliberately allowing any single-paragraph reason after the colon.
	agentConnectionLostNotice = regexp.MustCompile(
		`^Agent connection was lost and could not be re-established:(?: |$|\r?\n)`)
	// Hermes _VENDOR_QUOTA_SIGNATURE (ccpa_connection/quota_errors.py): exact two-paragraph digest; any further
	// blank line is prose.
	usageLimitReachedNotice = regexp.MustCompile(
		`^Usage Limit Reached\r?\n\r?\nYou have reached your current quota for this period\.`)
)

// isVendorFaultNotice says text is wholly one of agy's non-"⚠" fault notices (Orca, Hermes).
func isVendorFaultNotice(text string) bool {
	if len(text) > maxNoticeLength {
		return false
	}

	t := strings.TrimSpace(text)
	if t == "" {
		return false
	}

	if t == rejectedKeyNotice {
		return true
	}

	if loc := usageLimitReachedNotice.FindStringIndex(t); loc != nil {
		return !blankLine.MatchString(t[loc[1]:])
	}

	if blankLine.MatchString(t) {
		return false
	}

	return orcaExecutionErrorNotice.MatchString(t) ||
		hermesExecutionErrorNotice.MatchString(t) ||
		agentConnectionLostNotice.MatchString(t)
}

// isReplyNotice says a single reply chunk (or a whole turn's text) is wholly one of agy's fault notices: Orca's
// quota and provider-failure "⚠" notices (shared with the gateway's isAgentDiagnostic), anchored single-line "⚠"
// account/auth/ban banners, or Orca's and Hermes's non-"⚠" vendor notices. Every rule is anchored at the trimmed
// chunk start and bounded by maxNoticeLength and whole-line/blank-line guards so streamed prose never cools an
// account.
func isReplyNotice(text string) bool {
	if len(text) > maxNoticeLength {
		return false
	}

	if isQuotaNotice(text) || isVerificationNotice(text) || isVendorFaultNotice(text) {
		return true
	}

	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, "⚠") {
		return false
	}

	if !strings.Contains(t, "\n") && warningFaultLead.MatchString(t) {
		return true
	}

	return !blankLine.MatchString(t) && (googleRPCStatusError.MatchString(t) || executorOrRequestError.MatchString(t))
}

// isAgentDiagnosticPrefix says held leading text could still become a fault line: empty, the start of "⚠", or a
// short single line after it.
func isAgentDiagnosticPrefix(buf string) bool {
	t := strings.TrimSpace(buf)
	if t == "" {
		return true
	}

	if !strings.HasPrefix(t, "⚠") {
		return strings.HasPrefix("⚠", t)
	}

	if strings.Contains(strings.Trim(buf, " \t\r\n"), "\n") {
		return false
	}

	// A quota notice is held whole, up to its own bound (Orca's MAX_NOTICE_LENGTH).
	return len(t) <= 512 || isQuotaNotice(t)
}

func stopReasonError(stop string) error {
	if strings.EqualFold(stop, "refusal") {
		return ErrRefusal
	}

	return nil
}

// quotaWords are the words of a used-up Antigravity quota (Orca's ANTIGRAVITY_QUOTA_WORDS).
var (
	quotaWords = regexp.MustCompile(`(?i)individual quota reached|exhausted your (?:quota|capacity) on this model|` +
		`RESOURCE_EXHAUSTED|exceeded your current quota|quota exceeded for|usage limit reached`)
	// Word-bounded HTTP status codes so digits inside token counts or request IDs (e.g. 4291234, 401234, 1403000)
	// are not misread as HTTP 401/403/429 (issue #2049).
	httpStatus401 = regexp.MustCompile(`\b401\b`)
	httpStatus403 = regexp.MustCompile(`\b403\b`)
	httpStatus429 = regexp.MustCompile(`\b429\b`)
)

// classifyError gives a failure its kind by its words (9router-go's classifyError; Orca's quota words first).
func classifyError(err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, ErrAuth) || errors.Is(err, ErrQuota) || errors.Is(err, ErrPolicy) ||
		errors.Is(err, ErrVerification) ||
		errors.Is(err, ErrNoModel) || errors.Is(err, ErrBinary) || errors.Is(err, ErrStall) || errors.Is(err, ErrRefusal) ||
		errors.Is(err, ErrRelayAgent) || errors.Is(err, ErrNativeTool) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}

	msg := strings.ToLower(err.Error())

	switch {
	case verificationNotice.MatchString(strings.TrimSpace(strings.TrimPrefix(msg, "agy:"))):
		return fmt.Errorf("%w: %w", ErrVerification, err)
	case quotaWords.MatchString(msg):
		return fmt.Errorf("%w: %w", ErrQuota, err)
	case strings.Contains(msg, "invalid_grant"), strings.Contains(msg, "unauthorized"),
		httpStatus401.MatchString(msg), strings.Contains(msg, "oauth-personal"), strings.Contains(msg, "login"),
		strings.Contains(msg, "sign-in"), strings.Contains(msg, "sign in"), strings.Contains(msg, "authentication"),
		strings.Contains(msg, "unauthenticated"):
		return fmt.Errorf("%w: %w", ErrAuth, err)
	case strings.Contains(msg, "quota"), httpStatus429.MatchString(msg), strings.Contains(msg, "rate_limit"),
		strings.Contains(msg, "rate limit"):
		return fmt.Errorf("%w: %w", ErrQuota, err)
	case httpStatus403.MatchString(msg), strings.Contains(msg, "policy"), strings.Contains(msg, "disabled"),
		strings.Contains(msg, "tos"), strings.Contains(msg, "not have a valid license"),
		strings.Contains(msg, "terms of service"):
		return fmt.Errorf("%w: %w", ErrPolicy, err)
	default:
		return err
	}
}

// commandSpec is how agy is launched for one account's home.
type commandSpec struct {
	bin string
	dir *AccountDir
	env []string
}

// launchSpec is agy's launch for an account's home: the home in HOME and the XDG folders, the file token store
// forced (SSH_CONNECTION), no browser, its updater off, and no inherited Google credential (9router-go's
// buildCommand; Orca's sanitizer removes every GOOGLE_* and AGY_ACP_*).
func launchSpec(bin string, dir *AccountDir) commandSpec {
	home := dir.Root

	env := make([]string, 0, len(os.Environ())+8)

	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if stripped(k) {
			continue
		}

		env = append(env, e)
	}

	return commandSpec{bin: bin, dir: dir, env: append(env, homeEnv(home)...)}
}

// workerHomeEnv are the variables that put a native agy worker on its Conversation's home: HOME, USERPROFILE, and
// the XDG config/data/state folders stay isolated per Conversation so OAuth tokens and crash-recovery stores never
// collide, while XDG_CACHE_HOME is left to the node's shared cache environment.
func workerHomeEnv(home string) []string {
	return []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"SSH_CONNECTION=127.0.0.1 0 127.0.0.1 22",
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"BROWSER=" + noBrowser(),
		"AGY_CLI_DISABLE_AUTO_UPDATE=true",
	}
}

// homeEnv are the variables that put a gateway agy turn on a home: the home in HOME and all XDG folders, the file
// token store forced (SSH_CONNECTION), no browser and its updater off.
func homeEnv(home string) []string {
	return append(workerHomeEnv(home), "XDG_CACHE_HOME="+filepath.Join(home, ".cache"))
}

// acpArgs are `agy acp`'s arguments on a home: its .gemini folder, its app data folder, an optional custom agent
// (only for gateway relay turns; native workers run agy's own agent loop as Orca's antigravity-acp-launch-spec.ts
// does), and no approval asked.
func acpArgs(home, agent string) []string {
	args := []string{"acp", "--gemini-dir", filepath.Join(home, ".gemini"), "--app-data-dir", "antigravity-cli"}
	if agent != "" {
		args = append(args, "--agent", agent)
	}

	return append(args, "--dangerously-skip-permissions")
}

// noBrowser is a command that opens nothing.
func noBrowser() string {
	if runtime.GOOS == "windows" {
		return "rundll32"
	}

	return "/bin/false"
}

// stripped says an inherited variable is replaced or removed before agy starts.
func stripped(key string) bool {
	k := key
	if runtime.GOOS == "windows" {
		k = strings.ToUpper(k)
	}

	switch k {
	case "HOME", "USERPROFILE", "SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
		"XDG_CACHE_HOME", "XDG_STATE_HOME", "BROWSER", "AGY_CLI_DISABLE_AUTO_UPDATE", "GEMINI_API_KEY",
		"GCLOUD_PROJECT", "CLOUDSDK_CORE_PROJECT", "ANTIGRAVITY_APP_DATA_DIR":
		return true
	}

	return strings.HasPrefix(k, "GOOGLE_") || strings.HasPrefix(k, "AGY_ACP_")
}

// acp is `agy acp` on the account's home as the gateway relay agent. The client's tools are served over
// --ide-mcp-port when present (oh-my-pi host.ts:885-894) and approved without a prompt: they run at the client, and
// the bridge only hands their calls back. When extraPathDir is non-empty, it is prepended to PATH so agy finds
// the fallback `nc` wrapper on nodes without system netcat.
func (c commandSpec) acp(ideMCPPort int, extraPathDir string) *exec.Cmd {
	args := append(acpArgs(c.dir.Root, relayAgentName), "--log-file", c.dir.logFile())
	if ideMCPPort > 0 {
		args = append(args, "--ide-mcp-port", strconv.Itoa(ideMCPPort))
	}

	env := c.env
	if extraPathDir != "" {
		env = withPathDir(env, extraPathDir)
	}

	cmd := exec.Command(c.bin, args...) //nolint:gosec,noctx // agy's own path; the pool owns the process.
	cmd.Dir, cmd.Env = c.dir.Root, env

	return cmd
}

// usage is `agy -p /usage` on the account's home, as Orca reads Antigravity's quota: JSON, agy's own deadline, and
// never --disable-slash-commands, which makes /usage a billed prompt (antigravity-usage-command.ts).
func (c commandSpec) usage(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.bin, "-p", "/usage", "--output-format", "json", //nolint:gosec // agy's own path.
		"--print-timeout", "20s")
	cmd.Dir, cmd.Env = c.dir.Root, c.env
	cmd.WaitDelay = time.Second

	return cmd
}
