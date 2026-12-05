package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// POST /v1/systemone (issue #1216): a decision model answers a bounded question, a shared `state` and a map of
// typed `questions` (choice, score, yes or no) or, for an extraction model, of `fields`, with calibrated answers and
// their probabilities. The gateway passes the request and the answer through as the upstream speaks them, System
// One's {model, answers, usage}, with no chat translation (9Router src/app/api/v1/systemone/route.js and
// open-sse/handlers/systemoneCore.js; 9router-go internal/handlers/media/media_systemone.go; OmniRoute
// open-sse/handlers/systemOne.ts). What it does is learned from them:
//
//   - it checks that the state is there, that the model is one of its provider's decision models and that the
//     request carries the map that model takes, questions or fields; the question's own schema is the upstream's to
//     check (9Router validateSystemonePayload, a registered model's payloadShape; OmniRoute's route answers 400
//     "Unknown decisions model" for one its registry cannot place);
//   - a decision model is "<provider>/<model>", the provider one of a decisions kind (decisionProviders): OpenRouter,
//     whose models are asked on https://openrouter.ai/api/v1/systemone under the OpenRouter keys the owner added as
//     accounts (9Router providers/registry/openrouter.js systemoneConfig; OmniRoute config/systemOneRegistry.ts, where
//     openrouter/<vendor>/<model> picks OpenRouter's decisions and forwards the model verbatim). A decision model is
//     never chat: the provider lists no chat models and no chat adapter serves its kind (OmniRoute
//     config/decisionsProviders.ts);
//   - a request that names no model is asked of decisionOrder in turn, the next when the one before is limited, has
//     no endpoint (404) or fails, a 200 that breaks off or is no answer included, which is read whole before anything
//     of it is answered; never after a refusal for the provider's safety policy (the design's decision 8a; OmniRoute
//     answers a request without a model with its default decision model);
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

// decisionOrder is the default order of the decision models a request without a model is asked of (issue #1216,
// decision 8a): OpenCode's free Jev, with no key, then OpenRouter's free Perplexity decider, then TypeSafe's Jev on
// OpenRouter, paid, each when the one before is limited or fails. The owner's order replaces it once set
// (DecisionOrder, issue #1751).
var decisionOrder = []string{
	"opencode-free/jev-1.13-free", "openrouter/perplexity/pplx-decider-v1.3:free", "openrouter/typesafe/jev-1.13",
}

// The map a decision model takes beside the state: a decision model's typed questions, or an extraction model's
// fields (9Router validateSystemonePayload, payloadShape "questions" or "fields").
const (
	shapeQuestions = "questions"
	shapeFields    = "fields"
)

// openRouterDecisionModels are the decision models OpenRouter is asked for, each with the map it takes: the
// decision models of OpenRouter's catalog (GET /api/v1/models?output_modalities=decisions) the design's live check
// of 2026-12-02 names (issue #1216), Jev as 9Router lists it (open-sse/providers/registry/openrouter.js, kind
// systemone). OpenRouter's /systemone takes questions (its DecisionsRequest requires them,
// openrouter.ai/docs/api/api-reference/systemone): none is an extraction model. Any other model of OpenRouter's,
// such as a chat model, is no decision model and is refused before anything is sent (review round 1 of PR #1713).
//
// Each has its full name as OpenRouter's catalog names it (GET /api/v1/models?output_modalities=decisions, read on
// 2026-12-02 for issue #1751), for the Decisions page.
var openRouterDecisionModels = map[string]decisionModel{
	"typesafe/jev-1.13":                       {shape: shapeQuestions, name: "TypeSafe: Jev 1.13"},
	"perplexity/pplx-decider-v1.3:free":       {shape: shapeQuestions, name: "Perplexity: Decider V1.3 (free)"},
	"perplexity/pplx-decider-flash-v1.3:free": {shape: shapeQuestions, name: "Perplexity: Decider Flash V1.3 (free)"},
	"antdigital/lingdt-decision-fast-1.0:free": {
		shape: shapeQuestions, name: "Ant Digital: LingDT Decision Fast 1.0 (free)",
	},
	"respan/span-01-lite:free": {shape: shapeQuestions, name: "Respan: Span-01 Lite (free)"},
}

// decisionModel is one decision model of a provider: the map it takes (shapeQuestions, shapeFields) and its full
// name.
type decisionModel struct{ shape, name string }

// decisionProvider is a provider kind whose models are decision models, and where they are asked.
type decisionProvider struct {
	runtime string
	// keyless says the provider is asked with no account (OpenCode Free, issue #1706).
	keyless bool
	// name is what the provider is called in what the gateway says.
	name string
	// models are its decision models, by its own id.
	models map[string]decisionModel
}

// decisionProviders are the kinds of provider asked on /v1/systemone.
var decisionProviders = map[string]decisionProvider{
	openRouterKind: {runtime: openRouterRuntime, name: "OpenRouter", models: openRouterDecisionModels},
	// OpenCode's free Jev, on #1706's keyless provider opencode-free (9Router providers/registry/opencode.js: OpenCode
	// Free, noAuth, jev-1.13-free of kind systemone on /zen/v1/systemone, named "Jev 1.13 Free").
	openCodeFreeKind: {name: "OpenCode Free", keyless: true, models: map[string]decisionModel{
		"jev-1.13-free": {shape: shapeQuestions, name: "Jev 1.13 Free"},
	}},
}

// openCodeFreeDecisionURL is where OpenCode's free decision model is asked, under /systemone (9Router
// providers/registry/opencode.js systemoneConfig.baseUrl; the design's live check of 2026-12-02 answered there with
// Bearer public and an honest User-Agent).
const openCodeFreeDecisionURL = "https://opencode.ai/zen/v1"

// decisionTarget is one decision model as the request names it, and where it is asked.
type decisionTarget struct {
	// name is "<provider>/<model>", as the caller names it and its usage is recorded; kind is the provider's kind.
	name, provider, kind, upstream string
	// shape is the map the model takes (shapeQuestions, shapeFields); fullName is the model's own full name.
	shape, fullName string
	p               decisionProvider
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

// decisionMaps are the maps a request carries beside its state.
type decisionMaps struct{ questions, fields bool }

// takes says whether a request carries the map a model takes, or why not.
func (m decisionMaps) takes(t decisionTarget) error {
	switch {
	case t.shape == shapeFields && !m.fields:
		return fmt.Errorf("%w: %s is an extraction model: it takes fields, a map of what to extract", ErrInvalid, t.name)
	case t.shape != shapeFields && !m.questions:
		return fmt.Errorf("%w: %s is a decision model: it takes questions, a map of typed questions (fields are an "+
			"extraction model's)", ErrInvalid, t.name)
	}

	return nil
}

// checkDecision reads a request and says what is wrong with it: the model it names (empty for none) and the maps it
// carries, or an error for the caller to fix.
func checkDecision(raw []byte) (string, decisionMaps, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return "", decisionMaps{}, errors.New(
			"the body is a JSON object: {\"model\": ..., \"state\": ..., \"questions\": {...}}")
	}

	var req decisionRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return "", decisionMaps{}, fmt.Errorf("the body cannot be read: %w", err)
	}

	var model string
	if len(req.Model) > 0 && string(req.Model) != "null" {
		if err := json.Unmarshal(req.Model, &model); err != nil {
			return "", decisionMaps{}, errors.New("model is a string: \"<provider>/<model>\"")
		}
	}

	maps := decisionMaps{questions: isObject(req.Questions), fields: isObject(req.Fields)}

	switch {
	case len(req.State) == 0 || string(req.State) == "null":
		return "", maps, errors.New("missing required field: state")
	case !maps.questions && !maps.fields:
		return "", maps, errors.New(
			"missing required field: questions, a map of questions (or fields, for an extraction model)")
	}

	return model, maps, nil
}

// isObject says a JSON value is an object.
func isObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage

	return len(raw) > 0 && json.Unmarshal(raw, &object) == nil && object != nil
}

// decisionTargetOf resolves a decision model's name to where it is asked; an error names why it is not one.
func (s *Server) decisionTargetOf(ctx context.Context, name string) (decisionTarget, error) {
	return s.svc.decisionTargetOf(ctx, name)
}

// decisionTargetOf resolves a decision model's name to where it is asked, the gateway's decision catalog: a model
// of decisionProviders under a provider of its kind. An error wrapping ErrInvalid names why it is not one.
func (s *Service) decisionTargetOf(ctx context.Context, name string) (decisionTarget, error) {
	provider, upstream, _ := strings.Cut(name, "/")
	if provider == "" || upstream == "" {
		return decisionTarget{}, fmt.Errorf("%w: a decision model is named \"<provider>/<model>\", such as %s",
			ErrInvalid, decisionOrder[len(decisionOrder)-1])
	}

	p, err := s.providers(ctx, provider)
	if errors.Is(err, ErrNotFound) {
		return decisionTarget{}, fmt.Errorf("%w: no provider %q", ErrInvalid, provider)
	}

	if err != nil {
		return decisionTarget{}, fmt.Errorf("reading provider %q: %w", provider, err)
	}

	dp, ok := decisionProviders[p.Kind]
	if !ok {
		return decisionTarget{}, fmt.Errorf("%w: %q is not a decision model: provider %q is of kind %s, which serves "+
			"no decisions", ErrInvalid, name, provider, p.Kind)
	}

	m, ok := dp.models[upstream]
	if !ok {
		return decisionTarget{}, fmt.Errorf("%w: %q is not a decision model of %s; its decision models are %s",
			ErrInvalid, name, dp.name, strings.Join(slices.Sorted(maps.Keys(dp.models)), ", "))
	}

	return decisionTarget{
		name: name, provider: provider, kind: p.Kind, upstream: upstream, shape: m.shape, fullName: m.name, p: dp,
	}, nil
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

	s.serveDecision(w, r, k, raw, started)
}

// serveDecision answers a decision request of a key, its body read: the model it names, else the decision order the
// owner set (DecisionOrder), asked in turn, and the request recorded on the key.
func (s *Server) serveDecision(w http.ResponseWriter, r *http.Request, k Key, raw []byte, started time.Time) {
	model, carried, err := checkDecision(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error())

		return
	}

	names := []string{model}
	if model == "" {
		if names, err = s.svc.DecisionOrder(r.Context()); err != nil {
			s.internal(w, r, "modelgateway.decision_order_failed", err)

			return
		}
	}

	for _, name := range names {
		target, err := s.decisionTargetOf(r.Context(), name)

		switch {
		case err != nil && model != "":
			s.decisionInvalid(w, r, err)

			return
		case err != nil:
			// A model of the order whose provider is gone or of another kind is passed over when asked (decide).
			continue
		}

		if err := carried.takes(target); err != nil {
			writeError(w, http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error())

			return
		}
	}

	record := Usage{KeyID: k.ID, started: started, trackTPM: k.hasTPMLimit(), omitErrorText: k.OmitErrorText}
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

	var (
		last, refused *decisionTry
		passed        error
	)

	for i, name := range names {
		target, err := s.decisionTargetOf(ctx, name)
		if err != nil {
			// A model of the order whose provider is gone, or whose name a provider of another kind holds (one the
			// owner named openrouter before the built-in provider was seeded), is passed over, and said.
			passed = err
			s.logger.WarnContext(ctx, "a decision model of the order cannot be asked",
				slog.String("event", "modelgateway.decision_model_passed_over"), slog.String("model", name),
				slog.String("error", err.Error()))

			continue
		}

		record.Attempts++
		noteServed(ctx, "")

		resp, resting, err := s.decideUnder(ctx, target, raw) //nolint:bodyclose // Answered or drained below.
		try := &decisionTry{target: target, account: servedBy.id, resp: resp, err: err}

		if last != nil && last != refused && last.resp != nil {
			drain(last.resp)
		}

		last = try

		if err == nil && resp.StatusCode == http.StatusOK {
			break
		}

		code, moves := decisionMovesOn(ctx, try)
		if !moves || i == len(names)-1 {
			break
		}

		// Why the request moved on to the next model (issue #1335, row 6).
		record.CoolingCode = code

		// Keep only an upstream's own refusal; the gateway's own rest answer must not hide a later model's missing
		// account (issue #1717).
		if resp != nil && !resting {
			if refused != nil {
				drain(refused.resp)
			}

			refused = try
		}
	}

	if last == nil {
		message := "no decision model can be asked: no provider of the order is there"
		if passed != nil {
			message = "no decision model can be asked: " + strings.TrimPrefix(passed.Error(), ErrInvalid.Error()+": ")
		}

		writeError(w, http.StatusServiceUnavailable, typeServer, "no_account", message)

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
//
// Only the caller's own context ends the order (review round 4 of PR #1713): a deadline or a cancel the upstream's
// call meets while the caller still waits, such as the gateway's wait for response headers, is that model's failure
// and the next model is asked, as the chat route stops its fallbacks only when ctx.Err() is set (chat.go).
func decisionMovesOn(ctx context.Context, try *decisionTry) (CoolingCode, bool) {
	var cooling *CoolingError

	switch {
	case try.err != nil && ctx.Err() != nil:
		return "", false
	case try.err == nil && try.resp.StatusCode != http.StatusOK && safetyRefusal(peekBody(try.resp)):
		// A refusal for the provider's safety policy is the request's, on any status: it moves nowhere (issue #1413).
		return CoolingUnknown, false
	case try.err == nil:
		code, moves := targetMovesOn(try.resp)
		if !moves && try.resp.StatusCode == http.StatusNotFound {
			// The provider has no endpoint for the model now ("No endpoints found", the design's live check): the
			// next model may serve the request. A refusal for the provider's safety policy is the request's and
			// moves nowhere (issue #1413).
			return code, true
		}

		return code, moves
	case errors.As(try.err, &cooling):
		return cooling.Code, true
	case errors.Is(try.err, ErrNoAccount):
		return "", true
	default:
		return CoolingOverloaded, true
	}
}

// readDecisionAnswer reads a 200 whole and checks it is a System One answer before anything of it reaches the
// caller: an object with its model, its answers (a map) and its usage, the three OpenRouter's DecisionsResponse
// requires (openrouter.ai/docs/api/api-reference/systemone). A 200 that carries only an error is the refusal it
// carries: its status is the error's code, as OpenRouter's errors name their HTTP status in error.code
// (openrouter.ai/docs/api_reference/errors-and-debugging), else 502, for refused to answer it as any refusal is. An
// answer that breaks off or is anything else is the model's failure, and the next model of the order is asked
// (review rounds 1 and 2 of PR #1713).
func readDecisionAnswer(resp *http.Response, name string) (answer []byte, refused int, err error) {
	defer resp.Body.Close() //nolint:errcheck // Read whole here; closing adds nothing.

	answer, err = io.ReadAll(io.LimitReader(resp.Body, maxDecisionAnswer+1))

	switch {
	case err != nil:
		return nil, 0, fmt.Errorf("reading the decision: %w", err)
	case len(answer) > maxDecisionAnswer:
		return nil, 0, fmt.Errorf("the decision's answer is larger than %d bytes", maxDecisionAnswer)
	}

	var shape struct {
		Model   string          `json:"model"`
		Answers json.RawMessage `json:"answers"`
		Usage   json.RawMessage `json:"usage"`
		Error   json.RawMessage `json:"error"`
	}

	if json.Unmarshal(answer, &shape) != nil {
		return nil, 0, fmt.Errorf("%s answered 200 with no System One answer", name)
	}

	switch {
	case shape.Model != "" && isObject(shape.Answers) && isObject(shape.Usage):
		return answer, 0, nil
	case len(shape.Answers) == 0 && len(shape.Error) > 0 && string(shape.Error) != "null":
		return answer, errorStatus(shape.Error), nil
	default:
		return nil, 0, fmt.Errorf("%s answered 200 with no System One answer (model, answers and usage)", name)
	}
}

// errorStatus is the HTTP status an error object names in its code, 400 to 599, else 502.
func errorStatus(raw json.RawMessage) int {
	var e struct {
		Code json.Number `json:"code"`
	}

	if json.Unmarshal(raw, &e) == nil {
		if code, err := e.Code.Int64(); err == nil && code >= http.StatusBadRequest && code < 600 {
			return int(code)
		}
	}

	return http.StatusBadGateway
}

// safetyRefusal says a refusal is one for the provider's safety policy, whatever its status: the codes and words the
// gateway already reads as one (classifyFailure's contentCodes and contentText; policyrefusal, issue #1413). It is
// the request's, and never moves to the next model (review round 2 of PR #1713).
func safetyRefusal(body []byte) bool {
	return refusedForPolicy(body) || hasCode(providerCodes(body), contentCodes) || contentText.Match(body)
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
// out of credit rests and the next key is asked; the answer, or the last refusal, is returned. resting is true when
// resp is the gateway's own model_resting answer rather than an upstream refusal.
func (s *Server) decideUnder(ctx context.Context, target decisionTarget, raw []byte) (*http.Response, bool, error) {
	if target.p.keyless {
		return s.decideKeyless(ctx, target, raw)
	}

	if s.accounts == nil {
		return nil, false, fmt.Errorf("%w: %s has no accounts", ErrNoAccount, target.p.name)
	}

	body, err := withModel(raw, target.upstream, nil)
	if err != nil {
		return nil, false, err
	}

	free := strings.HasSuffix(target.upstream, freeModelSuffix)

	var restingResp *http.Response

	attempt := func(token AccountToken) (*http.Response, error) {
		if free {
			if resting := s.decisionModelResting(target, token); resting != nil {
				restingResp = resting

				return resting, nil
			}
		}

		resp, err := s.postDecision(ctx, target, token, body)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			return s.decisionRefused(ctx, target, token, resp, free)
		}

		answer, refused, err := readDecisionAnswer(resp, target.p.name)
		if err != nil {
			return nil, err
		}

		if refused != 0 {
			carried := &http.Response{
				StatusCode: refused, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(answer)),
			}

			return s.decisionRefused(ctx, target, token, carried, free)
		}

		s.accountState.served(token.AccountID)
		resp.Body = io.NopCloser(bytes.NewReader(answer))

		return resp, nil
	}

	resp, err := s.tryAccounts(ctx, target.p.runtime, forModel{}, "", nil, attempt, nil)

	return resp, resp != nil && resp == restingResp, err
}

// decideKeyless asks OpenCode's free Jev (decision 8a of issue #1216), with no account: on OpenCode's
// /zen/v1/systemone directly, with Bearer public, the gateway's own User-Agent and no OpenCode client header, never
// through #1706's Bun relay or its CLI contract, which only its chat needs (the design's live check: 200 so). A
// refusal is passed on as #1706's free chat passes one on, and a free-tier refusal rests the model, there being no
// account to rest (openCodeFreeRefused); while it rests it is passed over as a model whose accounts all rest.
func (s *Server) decideKeyless(ctx context.Context, target decisionTarget, raw []byte) (*http.Response, bool, error) {
	now := s.svc.clock.Now()
	if rest := s.freeRests.of(target.upstream, now); !rest.Until.IsZero() {
		// The model rests, not an account, there being none: said as a resting model is, with why and until when
		// (decisionModelResting; review round 4 of PR #1713), which moves the order on as the rest's code does.
		resting := openAIError(http.StatusTooManyRequests, "rate_limit_error", "model_resting",
			fmt.Sprintf("model %s rests after %s refused it", target.upstream, target.p.name), rest.Until.Sub(now))

		return withCoolingCode(resting, rest.Code), true, nil
	}

	body, err := withModel(raw, target.upstream, nil)
	if err != nil {
		return nil, false, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.freeDecisionURL+systemOnePath,
		bytes.NewReader(body))
	if err != nil {
		return nil, false, fmt.Errorf("building the decision to %s: %w", target.p.name, err)
	}

	req.Header.Set("Authorization", "Bearer public")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hypomnema/"+platform.Version)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("calling %s: %w", target.p.name, err)
	}

	if resp.StatusCode != http.StatusOK {
		errBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
		_ = resp.Body.Close()

		if readErr != nil && ctx.Err() != nil {
			return nil, false, fmt.Errorf("reading %s refusal: %w", target.p.name, readErr)
		}

		resp.Body = io.NopCloser(bytes.NewReader(errBody))

		return s.openCodeFreeRefused(ctx, target.upstream, resp), false, nil
	}

	answer, refused, err := readDecisionAnswer(resp, target.p.name)
	if err != nil {
		return nil, false, err
	}

	if refused != 0 {
		carried := &http.Response{
			StatusCode: refused, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(answer)),
		}

		return s.openCodeFreeRefused(ctx, target.upstream, carried), false, nil
	}

	resp.Body = io.NopCloser(bytes.NewReader(answer))

	return resp, false, nil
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
) (*http.Response, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()

	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("reading %s refusal: %w", target.p.name, err)
	}

	body = withoutKey(body, token.AccessToken)

	now := s.svc.clock.Now()
	code := classifyFailure(resp.StatusCode, providerCodes(body), string(body))
	reset := providerReset(resp.Header, body, now)
	usedUp := code == CoolingUsageLimit

	if free && !ownersToFix(code) {
		s.restFreeModel(ctx, token, target.name, resp.StatusCode, usedUp, reset, code, providerMessage(body))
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

	return out, nil
}

// withoutKey is a refusal's body with the key it was asked with taken out, wherever the provider echoed it, before it
// reaches the caller, the usage row or the account's rest (OmniRoute open-sse/handlers/systemOne.ts
// redactConnectionSecrets: the whole configured value is always removed; review round 1 of PR #1713).
//
// The key is also found escaped (review round 2 of PR #1713): JSON's \u escapes are decoded by reading the body as
// JSON and every string of it (keys too) is cleaned, the body written again; a text's URL escapes (%61) are decoded
// where they hide the key.
func withoutKey(body []byte, key string) []byte {
	if key == "" {
		return body
	}

	var value any

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()

	if dec.Decode(&value) == nil && !dec.More() {
		if cleaned, changed := keyOutOfJSON(value, key); changed {
			var out bytes.Buffer

			enc := json.NewEncoder(&out)
			enc.SetEscapeHTML(false)

			if err := enc.Encode(cleaned); err == nil {
				return bytes.TrimRight(out.Bytes(), "\n")
			}
		}
	}

	return []byte(keyOutOfText(string(body), key))
}

// redactedKey stands where a key was.
const redactedKey = "[redacted]"

// keyOutOfText is a text without the key, as written or behind URL escapes.
func keyOutOfText(text, key string) string {
	text = strings.ReplaceAll(text, key, redactedKey)

	if decoded := unescapePercent(text); strings.Contains(decoded, key) {
		text = strings.ReplaceAll(decoded, key, redactedKey)
	}

	return text
}

// unescapePercent decodes every valid %XX escape in text and leaves any stray % as written, so a literal % (such as
// "100%") never stops a URL-escaped key elsewhere in the same string from being found (issue #1717).
func unescapePercent(text string) string {
	if !strings.ContainsRune(text, '%') {
		return text
	}

	var out strings.Builder
	out.Grow(len(text))

	for i := 0; i < len(text); i++ {
		if text[i] == '%' && i+2 < len(text) {
			if hi, ok := fromHex(text[i+1]); ok {
				if lo, ok := fromHex(text[i+2]); ok {
					out.WriteByte(hi<<4 | lo)
					i += 2

					continue
				}
			}
		}

		out.WriteByte(text[i])
	}

	return out.String()
}

func fromHex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// keyOutOfJSON is a decoded JSON value with the key taken out of every string, and whether it held one.
func keyOutOfJSON(value any, key string) (any, bool) {
	switch v := value.(type) {
	case string:
		cleaned := keyOutOfText(v, key)

		return cleaned, cleaned != v
	case []any:
		changed := false

		for i, item := range v {
			var c bool
			v[i], c = keyOutOfJSON(item, key)
			changed = changed || c
		}

		return v, changed
	case map[string]any:
		out, changed := make(map[string]any, len(v)), false

		for name, item := range v {
			cleanedName := keyOutOfText(name, key)
			cleaned, c := keyOutOfJSON(item, key)
			out[cleanedName] = cleaned
			changed = changed || c || cleanedName != name
		}

		return out, changed
	default:
		return value, false
	}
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
