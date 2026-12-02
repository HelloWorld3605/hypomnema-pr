package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// POST /v1/systemone (issue #1216): a decision model answers a bounded question, a shared `state` and a map of
// typed `questions` (choice, score, yes or no) or, for an extraction model, of `fields`, with calibrated answers and
// their probabilities. The gateway passes the request and the answer through as the upstream speaks them, System
// One's {model, answers, usage}, with no chat translation (9Router src/app/api/v1/systemone/route.js and
// open-sse/handlers/systemoneCore.js; 9router-go internal/handlers/media/media_systemone.go; OmniRoute
// open-sse/handlers/systemOne.ts). What it does is learned from them:
//
//   - it checks only that the state is there, that questions (or fields) are a map and that the model is a decision
//     model; the question's own schema is the upstream's to check (9Router validateSystemonePayload: an unregistered
//     model takes either map);
//   - a decision model is "<provider>/<model>", the provider one of a decisions kind (decisionProviders): OpenRouter,
//     whose models are asked on https://openrouter.ai/api/v1/systemone under the OpenRouter keys the owner added as
//     accounts (9Router providers/registry/openrouter.js systemoneConfig; OmniRoute config/systemOneRegistry.ts, where
//     openrouter/<vendor>/<model> picks OpenRouter's decisions and forwards the model verbatim). A decision model is
//     never chat: the provider lists no chat models and no chat adapter serves its kind (OmniRoute
//     config/decisionsProviders.ts);
//   - a request that names no model is asked of decisionOrder in turn, the next when the one before is limited or
//     fails (the design's decision 8a; OmniRoute answers a request without a model with its default decision model);
//   - a caller uses its own gateway key, of a kind that may make decisions (EndpointDecisions; OmniRoute
//     endpointCategories.ts "decisions"), whatever chat models it may use, as an image or a search is asked;
//   - each request is one usage row, with the tokens and the cost of the answer's own usage, never the text (9Router
//     handleSystemoneCore saves the answer's usage; OpenMausBot server/decider/log.ts logs one row per call);
//   - an upstream refusal keeps its status and words (9Router parseUpstreamError), and rests the account as a chat
//     call's refusal does (cool): a spent balance an hour, a limit until its reset. A free model's own limit rests that
//     model of the key alone, as a free OpenCode Go model's does (issue #1424; OmniRoute lockModel), so the paid model
//     after it is still asked on the same key.

const (
	// openRouterKind is the provider kind (profilestore.ProviderOpenRouter).
	openRouterKind = "openrouter"
	// openRouterRuntime is the runtime of an OpenRouter key's account.
	openRouterRuntime = "openrouter"
	// openRouterBaseURL is OpenRouter's API root; decisions are at /systemone under it (9Router openrouter.js
	// systemoneConfig.baseUrl; the design's live check of 2026-12-02).
	openRouterBaseURL = "https://openrouter.ai/api/v1"
	// systemOnePath is where a decision is asked under a provider's root.
	systemOnePath = "/systemone"
	// maxDecisionAnswer bounds a decision's answer: a few answers and their probabilities.
	maxDecisionAnswer = 1 << 20
	// freeModelSuffix ends the id of an OpenRouter model given free, whose limits are its own
	// (openrouter.ai/docs/api-reference/limits: free model variants, :free).
	freeModelSuffix = ":free"
)

// decisionOrder is the order of the decision models a request without a model is asked of (issue #1216, decision
// 8a): the free Perplexity decider, then TypeSafe's Jev, paid, each when the one before is limited or fails. The
// design puts OpenCode's free Jev first, once its keyless provider is on main (#1706).
var decisionOrder = []string{"openrouter/perplexity/pplx-decider-v1.3:free", "openrouter/typesafe/jev-1.13"}

// decisionProvider is a provider kind whose models are decision models, and where they are asked.
type decisionProvider struct {
	runtime string
	// name is what the provider is called in what the gateway says.
	name string
}

// decisionProviders are the kinds of provider asked on /v1/systemone.
var decisionProviders = map[string]decisionProvider{
	openRouterKind: {runtime: openRouterRuntime, name: "OpenRouter"},
}

// decisionTarget is one decision model as the request names it, and where it is asked.
type decisionTarget struct {
	// name is "<provider>/<model>", as the caller names it and its usage is recorded.
	name, provider, upstream string
	p                        decisionProvider
}

// decisionRequest is what the gateway reads of a request; the rest goes upstream as it came.
type decisionRequest struct {
	Model     json.RawMessage `json:"model"`
	State     json.RawMessage `json:"state"`
	Questions json.RawMessage `json:"questions"`
	Fields    json.RawMessage `json:"fields"`
}

// decisionUsage is what an answer says it used (System One's usage; OmniRoute SystemOneUpstreamResponse).
type decisionUsage struct {
	Model string `json:"model"`
	Usage struct {
		InputTokens  int64    `json:"input_tokens"`
		OutputTokens int64    `json:"output_tokens"`
		Cost         *float64 `json:"cost"`
	} `json:"usage"`
}

// checkDecision reads a request and says what is wrong with it: the model it names (empty for none), or an error
// for the caller to fix.
func checkDecision(raw []byte) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return "", errors.New("the body is a JSON object: {\"model\": ..., \"state\": ..., \"questions\": {...}}")
	}

	var req decisionRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return "", fmt.Errorf("the body cannot be read: %w", err)
	}

	var model string
	if len(req.Model) > 0 && string(req.Model) != "null" {
		if err := json.Unmarshal(req.Model, &model); err != nil {
			return "", errors.New("model is a string: \"<provider>/<model>\"")
		}
	}

	switch {
	case len(req.State) == 0 || string(req.State) == "null":
		return "", errors.New("missing required field: state")
	case !isObject(req.Questions) && !isObject(req.Fields):
		return "", errors.New("missing required field: questions, a map of questions (or fields, for an extraction model)")
	}

	return model, nil
}

// isObject says a JSON value is an object.
func isObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage

	return len(raw) > 0 && json.Unmarshal(raw, &object) == nil && object != nil
}

// decisionTargetOf resolves a decision model's name to where it is asked; an error names why it is not one.
func (s *Server) decisionTargetOf(ctx context.Context, name string) (decisionTarget, error) {
	provider, upstream, _ := strings.Cut(name, "/")
	if provider == "" || upstream == "" {
		return decisionTarget{}, fmt.Errorf("%w: a decision model is named \"<provider>/<model>\", such as %s",
			ErrInvalid, decisionOrder[len(decisionOrder)-1])
	}

	p, err := s.svc.providers(ctx, provider)
	if errors.Is(err, ErrNotFound) {
		return decisionTarget{}, fmt.Errorf("%w: no provider %q", ErrInvalid, provider)
	}

	if err != nil {
		return decisionTarget{}, fmt.Errorf("reading provider %q: %w", provider, err)
	}

	dp, ok := decisionProviders[p.Kind]
	if !ok {
		return decisionTarget{}, fmt.Errorf("%w: %q is not a decision model: provider %q (%s) serves no decisions",
			ErrInvalid, name, provider, p.Kind)
	}

	return decisionTarget{name: name, provider: provider, upstream: upstream, p: dp}, nil
}

// decisionTry is what one decision model ended with: an answer or a refusal, or an error before either.
type decisionTry struct {
	target decisionTarget
	// account is the account of its last attempt; empty when none was tried.
	account string
	resp    *http.Response
	err     error
}

// systemOne answers POST /v1/systemone.
func (s *Server) systemOne(w http.ResponseWriter, r *http.Request) {
	k, ok := s.authenticateFor(w, r, EndpointDecisions)
	if !ok {
		return
	}

	started := s.svc.clock.Now()

	raw, err := s.readRequest(w, r, k, started)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, typeInvalidRequest, "request_too_large",
				fmt.Sprintf("the request is over %d bytes", maxRequestBytes))

			return
		}

		writeError(w, http.StatusBadRequest, typeInvalidRequest, "invalid_request", "the request body could not be read")

		return
	}

	model, err := checkDecision(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error())

		return
	}

	names := decisionOrder
	if model != "" {
		if _, err := s.decisionTargetOf(r.Context(), model); err != nil {
			s.decisionInvalid(w, r, err)

			return
		}

		names = []string{model}
	}

	record := Usage{KeyID: k.ID, started: started}
	serving, servedBy := withServed(withKey(r, k))
	s.decide(w, serving, names, raw, &record, servedBy)
	record.Duration = s.svc.clock.Now().Sub(started)

	if record.Model == "" {
		return
	}

	// The client may be gone by now; the record is kept all the same.
	if err := s.svc.recordUsage(context.WithoutCancel(r.Context()), record); err != nil {
		s.logger.ErrorContext(r.Context(), "recording a decision",
			slog.String("event", "modelgateway.decision_usage_failed"), slog.String("error", err.Error()))
	}
}

// decide asks the decision models of names in turn, the next when one is limited or fails (decisionMovesOn), and
// answers with the first answer, else with what the last one ended with; record is filled for its usage row.
func (s *Server) decide(
	w http.ResponseWriter, r *http.Request, names []string, raw []byte, record *Usage, servedBy *served,
) {
	ctx := r.Context()

	var last, refused *decisionTry

	for i, name := range names {
		target, err := s.decisionTargetOf(ctx, name)
		if err != nil {
			// A model of the order whose provider is gone or renamed is passed over.
			continue
		}

		record.Attempts++
		noteServed(ctx, "")

		resp, err := s.decideUnder(ctx, target, raw) //nolint:bodyclose // Answered or drained below.
		try := &decisionTry{target: target, account: servedBy.id, resp: resp, err: err}

		if last != nil && last != refused && last.resp != nil {
			drain(last.resp)
		}

		last = try

		if err == nil && resp.StatusCode == http.StatusOK {
			break
		}

		code, moves := decisionMovesOn(try)
		if !moves || i == len(names)-1 {
			break
		}

		// Why the request moved on to the next model (issue #1335, row 6).
		record.CoolingCode = code

		if resp != nil {
			if refused != nil {
				drain(refused.resp)
			}

			refused = try
		}
	}

	if last == nil {
		writeError(w, http.StatusServiceUnavailable, typeServer, "no_account",
			"no decision model can be asked: no provider of the order is there")

		return
	}

	// An upstream's own refusal answers rather than an order's later model with no account free to ask it, as one
	// model's accounts keep the refusal over the last pick's want of an account (tryAccounts).
	if last.err != nil && refused != nil && (errors.Is(last.err, ErrNoAccount) || isCooling(last.err)) {
		last = refused
	} else if refused != nil && refused != last {
		drain(refused.resp)
	}

	s.answerDecision(w, r, last, record)
}

// isCooling says an error is every account resting.
func isCooling(err error) bool {
	var cooling *CoolingError

	return errors.As(err, &cooling)
}

// decisionMovesOn says why a decision model failed and whether the next one is asked: it is limited, its accounts
// rest or are missing, it is out of capacity or its transport failed, as a chat target moves on (codeMovesOn); not a
// refusal of the request itself, which the next would refuse the same.
func decisionMovesOn(try *decisionTry) (CoolingCode, bool) {
	var cooling *CoolingError

	switch {
	case try.err == nil:
		return targetMovesOn(try.resp)
	case errors.As(try.err, &cooling):
		return cooling.Code, true
	case errors.Is(try.err, ErrNoAccount):
		return "", true
	case errors.Is(try.err, context.Canceled), errors.Is(try.err, context.DeadlineExceeded):
		return "", false
	default:
		return CoolingOverloaded, true
	}
}

// decisionInvalid answers a model that is no decision model, or a failure to read its provider.
func (s *Server) decisionInvalid(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, ErrInvalid) {
		writeError(w, http.StatusBadRequest, typeInvalidRequest, "invalid_model", err.Error())

		return
	}

	s.internal(w, r, "modelgateway.decision_failed", err)
}

// decideUnder asks one decision model under its provider's accounts in turn (tryAccounts): a key refused, limited or
// out of credit rests and the next key is asked; the answer, or the last refusal, is returned.
func (s *Server) decideUnder(ctx context.Context, target decisionTarget, raw []byte) (*http.Response, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: %s has no accounts", ErrNoAccount, target.p.name)
	}

	body, err := withModel(raw, target.upstream, nil)
	if err != nil {
		return nil, err
	}

	free := strings.HasSuffix(target.upstream, freeModelSuffix)

	attempt := func(token AccountToken) (*http.Response, error) {
		if free {
			if resting := s.decisionModelResting(target, token); resting != nil {
				return resting, nil
			}
		}

		resp, err := s.postDecision(ctx, target, token, body)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			return s.decisionRefused(ctx, target, token, resp, free), nil
		}

		s.accountState.served(token.AccountID)

		return resp, nil
	}

	return s.tryAccounts(ctx, target.p.runtime, forModel{}, "", nil, attempt, nil)
}

// postDecision sends a decision to the provider under a key, with the gateway's own name (owner, 2026-11-20: it
// never names itself another client).
func (s *Server) postDecision(
	ctx context.Context, target decisionTarget, token AccountToken, body []byte,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.openRouterURL+systemOnePath,
		bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the decision to %s: %w", target.p.name, err)
	}

	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hypomnema/"+platform.Version)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling %s: %w", target.p.name, err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		s.markTokenRefused(ctx, token)
	}

	return resp, nil
}

// decisionModelResting is the answer of a key whose free decision model rests (decisionRefused): a 429 the provider
// is not asked for, as a resting free Go model answers (openCodeModelResting); nil when it does not rest.
func (s *Server) decisionModelResting(target decisionTarget, token AccountToken) *http.Response {
	now := s.svc.clock.Now()

	until := s.accountState.restsUntil(token.AccountID, target.name, now)
	if until.IsZero() {
		return nil
	}

	return openAIError(http.StatusTooManyRequests, "rate_limit_error", "model_resting",
		fmt.Sprintf("the %s key rests for model %s after %s refused it", target.p.name, target.upstream,
			target.p.name), until.Sub(now))
}

// decisionRefused passes on a decision the provider refused, its status and its body, and rests the key for as long
// as the refusal calls for: a free model's own limit that model of the key alone (restFreeModel), anything else the
// key, as every built-in provider's account rests (cool); a refusal of the request itself rests nothing.
func (s *Server) decisionRefused(
	ctx context.Context, target decisionTarget, token AccountToken, resp *http.Response, free bool,
) *http.Response {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()

	now := s.svc.clock.Now()
	code := classifyFailure(resp.StatusCode, providerCodes(body), string(body))
	reset := providerReset(resp.Header, body, now)
	usedUp := code == CoolingUsageLimit

	if free && !ownersToFix(code) {
		s.restFreeModel(ctx, token, target.name, resp.StatusCode, usedUp, reset, code)
	} else {
		s.cool(ctx, target.p.runtime, token, resp.StatusCode, usedUp, reset, code, providerMessage(body))
	}

	out := &http.Response{
		StatusCode: resp.StatusCode, Header: http.Header{"Content-Type": {resp.Header.Get("Content-Type")}},
		Body: io.NopCloser(bytes.NewReader(body)),
	}

	if out.Header.Get("Content-Type") == "" {
		out.Header.Set("Content-Type", "application/json")
	}

	if retry := resp.Header.Get("Retry-After"); retry != "" {
		out.Header.Set("Retry-After", retry)
	}

	return out
}

// answerDecision answers the request with what its last decision model ended with, and records it.
func (s *Server) answerDecision(w http.ResponseWriter, r *http.Request, try *decisionTry, record *Usage) {
	record.Model, record.Provider, record.UpstreamModel = try.target.name, try.target.provider, try.target.upstream
	record.AccountID = try.account

	var cooling *CoolingError

	switch {
	case errors.As(try.err, &cooling):
		record.Status, record.Outcome, record.Error = http.StatusTooManyRequests, OutcomeNoAccount, accountsCoolingMessage
		resp := accountsCooling(cooling.Until.Sub(s.svc.clock.Now()), cooling.Code) //nolint:bodyclose // copyDecision.
		copyDecision(w, resp)

		return
	case errors.Is(try.err, ErrNoAccount):
		message := fmt.Sprintf("no %s account can be used: add an API key on the Models page", try.target.p.name)
		record.Status, record.Outcome, record.Error = http.StatusServiceUnavailable, OutcomeNoAccount, message
		writeError(w, http.StatusServiceUnavailable, typeServer, "no_account", message)

		return
	case try.err != nil && r.Context().Err() != nil:
		record.Outcome, record.Error = OutcomeClientGone, try.err.Error()

		return
	case try.err != nil:
		record.Outcome, record.Error = OutcomeTransportError, try.err.Error()
		writeError(w, http.StatusBadGateway, typeServer, "upstream_failed", try.err.Error())

		return
	}

	resp := try.resp
	record.Status = resp.StatusCode

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))

		record.Outcome, record.Error = OutcomeUpstreamError, errorText(body)
		if refusedForPolicy(body) {
			record.Refusal = RefusalPolicy
		}

		copyDecision(w, resp)

		return
	}

	defer resp.Body.Close() //nolint:errcheck // Read whole below; closing adds nothing.

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxDecisionAnswer+1))

	switch {
	case err != nil && r.Context().Err() != nil:
		record.Outcome, record.Error = OutcomeClientGone, err.Error()

		return
	case err != nil:
		record.Outcome, record.Error = OutcomeTransportError, err.Error()
		writeError(w, http.StatusBadGateway, typeServer, "upstream_failed", "reading the decision: "+err.Error())

		return
	case len(answer) > maxDecisionAnswer:
		record.Outcome, record.Error = OutcomeUpstreamError, "the decision's answer is too large"
		writeError(w, http.StatusBadGateway, typeServer, "upstream_failed",
			fmt.Sprintf("the decision's answer is larger than %d bytes", maxDecisionAnswer))

		return
	}

	record.Outcome = OutcomeOK
	noteDecisionUsage(record, answer)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer) // The client went away; the call is recorded all the same.
}

// noteDecisionUsage puts what an answer says it used on its record: the tokens and the cost in dollars, the
// provider's own bill (OpenRouter's usage.cost), priced as the model the answer names.
func noteDecisionUsage(record *Usage, answer []byte) {
	var used decisionUsage
	if json.Unmarshal(answer, &used) != nil {
		return
	}

	record.Tokens.Prompt, record.Tokens.Completion = used.Usage.InputTokens, used.Usage.OutputTokens

	if c := used.Usage.Cost; c != nil && !math.IsNaN(*c) && !math.IsInf(*c, 0) && *c >= 0 {
		micros := int64(math.Round(*c * 1e6))
		record.CostMicros, record.PricedModel = &micros, used.Model

		if record.PricedModel == "" {
			record.PricedModel = record.UpstreamModel
		}
	}
}

// copyDecision writes a refusal as it came: its status, its type, its wait and its body.
func copyDecision(w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close() //nolint:errcheck // Made here or read; closing adds nothing.

	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))

	if retry := resp.Header.Get("Retry-After"); retry != "" {
		w.Header().Set("Retry-After", retry)
	}

	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body) // The client went away; nothing is left to tell it.
}
