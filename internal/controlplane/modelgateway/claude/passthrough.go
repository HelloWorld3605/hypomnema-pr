package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// PassOptions are what the gateway knows of a Messages request it passes on.
type PassOptions struct {
	// Model is the model's name at Anthropic.
	Model string
	// Token and Session are as in Options.
	Token   string
	Session string
	// AccountID scopes the learned device profile and continuity.
	AccountID string
	// Entrypoint is the client's Claude Code entrypoint, when it named one.
	Entrypoint string
	// Incoming are the client's headers, which a confirmed Claude Code client
	// keeps and which decide its entrypoint.
	Incoming http.Header
	// Disguise dresses the body as Claude Code's, for a client that is not
	// Claude Code: the billing block, the identity and a metadata.user_id
	// (CLIProxyAPI cloaks only a client it does not recognize as Claude Code,
	// claude_executor_cloaking.go). The client's tools keep their names.
	Disguise bool
	// CountTokens prepares "/v1/messages/count_tokens": no metadata,
	// context_management or diagnostics, and the fixed count_tokens beta list.
	CountTokens bool
}

// PassResult is a prepared Messages body and what the request must send.
type PassResult struct {
	Body []byte
	Wire Wire
}

// PassThrough prepares a client's own Messages body for the backend: the
// model becomes the target's, the disguise goes on when asked with the
// gateway's cache breakpoints, and the breakpoints past four go. A confirmed
// Claude Code body keeps its own shape and gets the first-party turn fields it
// omitted.
func PassThrough(raw []byte, opt PassOptions) (PassResult, error) {
	if opt.Model == "" {
		return PassResult{}, errors.New("the model's name is missing")
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var body item
	if err := decoder.Decode(&body); err != nil || body == nil {
		return PassResult{}, errors.New("the request is not a JSON object")
	}

	body["model"] = opt.Model

	extraBetas := ExtractAndRemoveBetas(body)
	requested := RequestedBetas(opt.Incoming.Get("Anthropic-Beta"), extraBetas)

	entrypoint := opt.Entrypoint
	switch {
	case opt.Disguise:
		// A client that is not Claude Code is dressed with the default CLI
		// entrypoint; its own User-Agent says nothing about the disguise.
		entrypoint = "cli"
	case entrypoint == "":
		entrypoint = PassthroughEntrypoint(body, opt.Incoming)
	}

	if opt.CountTokens {
		return passCountTokens(body, opt, entrypoint, requested)
	}

	if opt.Disguise {
		return passDisguised(body, opt, entrypoint, requested)
	}

	return passConfirmed(body, opt, entrypoint, requested, extraBetas)
}

func passCountTokens(body item, opt PassOptions, entrypoint string, requested map[string]bool) (PassResult, error) {
	delete(body, "metadata")
	delete(body, "context_management")
	delete(body, "diagnostics")
	limitBreakpoints(body)

	plan := BillingPlan{Entrypoint: entrypoint}

	encoded, err := json.Marshal(body)
	if err != nil {
		return PassResult{}, fmt.Errorf("encoding the Messages request: %w", err)
	}

	return PassResult{
		Body: encoded,
		Wire: BuildWire(WireOptions{
			Kind: WireCountTokens, AccountID: opt.AccountID, Session: opt.Session, Entrypoint: entrypoint,
			Incoming: opt.Incoming, Body: body, Requested: requested, OAuth: true, Plan: plan,
		}),
	}, nil
}

func passDisguised(body item, opt PassOptions, entrypoint string, requested map[string]bool) (PassResult, error) {
	plan := PlanBilling(opt.AccountID, opt.Session, body, true, entrypoint, opt.Incoming, false)

	caller := cloak(body, opt.Token, opt.Session, plan.Text)

	if !IsProbeOrHelper(body) {
		InjectDiagnostics(body, plan.Continuity.PreviousMessageID())
	}

	// A client that is not Claude Code gets the breakpoints the chat route
	// places, as CLIProxyAPI places its own on a request it disguises
	// (claude_executor_cloaking.go, shouldEnsureCacheControlDoc; issue #524):
	// without them nothing was cached, a second turn included.
	moveTopLevelCache(body)
	applyCache(body, caller)

	unsigned, err := json.Marshal(body)
	if err != nil {
		return PassResult{}, fmt.Errorf("encoding the Messages request: %w", err)
	}

	signed, err := FinalizeCCH(unsigned, "")
	if err != nil {
		return PassResult{}, fmt.Errorf("signing the Messages request: %w", err)
	}

	return PassResult{
		Body: signed,
		Wire: BuildWire(WireOptions{
			Kind: WireCloaked, AccountID: opt.AccountID, Session: opt.Session, Entrypoint: entrypoint,
			Incoming: opt.Incoming, Body: body, ExtraBetas: nil, Requested: requested,
			OAuth: true, Plan: plan,
		}),
	}, nil
}

func passConfirmed(
	body item, opt PassOptions, entrypoint string, requested map[string]bool, extraBetas []string,
) (PassResult, error) {
	// Learn the account's device profile before planning the billing block, so
	// cc_version and the User-Agent agree within the same request.
	LearnDeviceProfile(deviceProfileScope(opt.AccountID, entrypoint), opt.Incoming)

	plan := PlanBilling(opt.AccountID, opt.Session, body, true, entrypoint, opt.Incoming, false)
	isProbeOrHelper := IsProbeOrHelper(body)

	billing := billingTextFromBody(body)
	hasBilling := len(arrayAt(body, "system")) > 0 && strings.HasPrefix(billing, "x-anthropic-billing-header:")

	fallback := ""
	switch {
	case hasBilling:
		if !isProbeOrHelper {
			CompleteBillingTurnFields(body, BillingOptions{
				Signing: true, Version: ResolveDeviceProfile(deviceProfileScope(opt.AccountID, entrypoint)).Version(),
				MessageText: BillingMessageText(body), Entrypoint: entrypoint, IsSubagent: plan.IsSubagent,
				PrevReq: plan.PrevReq, PromptID: plan.PromptID, PromptIndex: plan.Continuity.promptIdx,
				TurnIndex: plan.Continuity.turnIdx, IncludeTurnCounters: !plan.IsSubagent,
			})
		}
	case existsAt(body, "system"):
		// A confirmed client always sends a system prompt; one that reached the
		// gateway without a billing block still needs the block on the wire.
		fallback = plan.Text
	}

	if !isProbeOrHelper && objectAt(body, "diagnostics") == nil {
		InjectDiagnostics(body, plan.Continuity.PreviousMessageID())
	}

	// Anthropic takes at most four breakpoints; a confirmed body keeps its own
	// placement, but the limit still holds (enforceCacheControlLimitDoc).
	limitBreakpoints(body)

	unsigned, err := json.Marshal(body)
	if err != nil {
		return PassResult{}, fmt.Errorf("encoding the Messages request: %w", err)
	}

	signed, err := FinalizeCCH(unsigned, fallback)
	if err != nil {
		return PassResult{}, fmt.Errorf("signing the Messages request: %w", err)
	}

	return PassResult{
		Body: signed,
		Wire: BuildWire(WireOptions{
			Kind: WireConfirmed, AccountID: opt.AccountID, Session: opt.Session, Entrypoint: entrypoint,
			Incoming: opt.Incoming, Body: body, ExtraBetas: extraBetas, Requested: requested,
			OAuth: true, Plan: plan,
		}),
	}, nil
}
