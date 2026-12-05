package modelgateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/codex"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// POST /v1/chat/completions (issue #20). The client speaks OpenAI's chat
// format and so does the provider, so the request is forwarded as it came,
// following 9router-go (internal/handlers/chat/chat.go): it is read as a map
// of its top-level keys, the model's name is replaced by the provider's, and
// everything else, known or not, goes through. Each value is kept as the
// bytes the client sent, never decoded into a number or a map, because that
// is where Bifrost lost large integers and key order
// (core/schemas/chatcompletions.go, response_format). Tokens are read from
// the answer; a stream is asked for its usage whether or not the client asked,
// as Bifrost, LiteLLM, new-api and Coder's gateway do, and the usage-only
// frame is kept from a client that did not ask, as LiteLLM does.

const (
	// maxRequestBytes bounds a request body at 32 MiB (issue #675): the request limit pi's catalog
	// (ai/catalog/providers/anthropic.ts, maxRequestBytes) and Hermes (agent/image_eviction_policy.py) state for
	// Anthropic, which pi's image eviction (deploy/coordinator/pi-image-eviction.mts) keeps its 24 MB of images under,
	// as Hermes does. Anthropic's docs (platform.claude.com/docs/en/api/overview, read 2026-11-17) give 128 MB for
	// its own API and 32 MB on the cloud platforms it runs; the subscription backends the gateway forwards to state
	// none. It was 10 MiB, 9router-go's, which a chat full of phone screenshots outgrew.
	maxRequestBytes = 32 << 20
	// maxResponseBytes bounds a non-streaming answer.
	maxResponseBytes = 10 << 20
	// maxErrorBytes bounds a provider's error body passed to the client.
	maxErrorBytes = 1 << 20
	// maxLineBytes bounds one line of a stream, as Bifrost's and 9router-go's scanners.
	maxLineBytes = 10 << 20
	// DefaultStreamIdleTimeout ends a stream that sends nothing for this long.
	// The references use 2 to 6 minutes.
	DefaultStreamIdleTimeout = 5 * time.Minute
	// responseHeaderTimeout bounds the wait for a provider's first answer, as 9router-go's.
	responseHeaderTimeout = 2 * time.Minute
	// Whole answers may arrive with their headers only after generation (issue #1559).
	// Bifrost's DefaultRequestTimeoutInSeconds gives them five minutes.
	wholeChatHeaderTimeout = 5 * time.Minute
)

// Secrets returns the key a provider's api_key_ref names.
type Secrets func(ctx context.Context, ref string) (string, error)

// upstream is one place to send a request: a provider with its key and the
// model's name there.
type upstream struct {
	Provider      string
	Kind          string
	BaseURL       string
	Model         string
	APIKey        string
	APIType       string
	CustomHeaders map[string]string
}

// chatCall is one chat request on its way to one upstream.
type chatCall struct {
	upstream upstream
	// req is the client's request.
	req chatRequest
	// keyID is the gateway key the client used.
	keyID string
	// model is the name the client knows the model by.
	model string
	// session is the conversation's session when the route knows it (/v1/responses translated to chat, issue
	// #1144); chatSession reads it from the request otherwise.
	session string
	// optionalSchema sends response_format only to upstreams with known support.
	optionalSchema bool
}

// chatAdapter serves a chat request from one kind of provider and answers in
// OpenAI's chat format, whatever the provider speaks: the status and the body
// of what it returns are what the client gets, a stream as OpenAI's chunks.
// One exists per provider kind. A kind that is data only (openai_compatible)
// passes both ways through; a built-in kind translates and handles what is
// specific to its vendor.
type chatAdapter interface {
	// declared says the provider names a base URL and a key of its own.
	declared() bool
	do(ctx context.Context, s *Server, call chatCall) (*http.Response, error)
}

// chatAdapters are the provider kinds the gateway can serve chat from.
var chatAdapters = map[string]chatAdapter{
	"openai_compatible":        openAICompatible{},
	"anthropic_compatible":     anthropicCompatible{},
	"codex_subscription":       codexSubscription{},
	"antigravity_subscription": antigravitySubscription{},
	"claude_subscription":      claudeSubscription{},
	openCodeGoKind:             openCode{openCodeGoProvider},
	openCodeFreeKind:           openCodeFree{},
	qoderKind:                  qoderChat{},
}

// openAICompatible serves any provider that takes OpenAI's chat format at
// <base URL>/chat/completions (or Responses API at <base URL>/responses when api_type is "responses")
// with a bearer key and optional custom headers.
type openAICompatible struct{}

func (openAICompatible) declared() bool { return true }

func (openAICompatible) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	u := call.upstream

	if u.APIType == profilestore.APITypeResponses {
		return openAICompatibleResponses(ctx, s, call)
	}

	body, err := call.req.forUpstream(u.Model)
	if err != nil {
		return nil, err
	}

	targetURL := profilestore.CompatibleLaneURL(profilestore.ProviderOpenAICompatible, u.APIType, u.BaseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the request to provider %q: %w", u.Provider, err)
	}

	// Custom headers first, then gateway-owned headers so custom headers can never override auth/content-type.
	applySanitizedCustomHeaders(req.Header, u.CustomHeaders)
	// The client's own headers are not forwarded, as in four of the five references.
	req.Header.Set("Authorization", "Bearer "+u.APIKey)
	req.Header.Set("Content-Type", "application/json")

	if call.req.stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}

	resp, err := doChatHTTP(s.compatibleChatClient(call.req.stream), req)
	if err != nil {
		return nil, fmt.Errorf("calling provider %q: %w", u.Provider, err)
	}

	return resp, nil
}

// openAICompatibleResponses translates a /v1/chat/completions request to OpenAI's Responses API for an
// openai_compatible provider configured with api_type: responses.
func openAICompatibleResponses(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	u := call.upstream

	built, err := codex.BuildRequest(call.req.raw, codex.Options{
		Model: u.Model, CacheKey: chatSession(call), Plain: true,
	})
	if err != nil {
		//nolint:nilerr // A request that cannot be translated is the client's to fix: a 400, not a failover.
		return codexRefusal(&codex.Failure{
			Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "invalid_request", Message: err.Error(),
		}, s.svc.clock.Now()), nil
	}

	targetURL := profilestore.CompatibleLaneURL(profilestore.ProviderOpenAICompatible, u.APIType, u.BaseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(built.Body))
	if err != nil {
		return nil, fmt.Errorf("building the request to provider %q: %w", u.Provider, err)
	}

	applySanitizedCustomHeaders(req.Header, u.CustomHeaders)
	req.Header.Set("Authorization", "Bearer "+u.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := doChatHTTP(s.compatibleClient, req)
	if err != nil {
		return nil, fmt.Errorf("calling provider %q: %w", u.Provider, err)
	}

	if resp.StatusCode != http.StatusOK {
		return resp, nil
	}

	now := s.svc.clock.Now()
	stream := codex.NewStream(s.svc.newID("chatcmpl"), now.Unix(), call.model, built.Names)

	return s.translated(ctx, call, resp, translation{
		event: stream.Event, finished: stream.Finished, completion: stream.Completion,
		failed: func() bool { return stream.Failed() != nil },
		refusal: func(_ bool) *http.Response {
			failure := stream.Failed()
			if failure == nil {
				failure = &codex.Failure{
					Status: http.StatusBadGateway, Type: typeServer, Code: "upstream_truncated",
					Message: fmt.Sprintf("provider %q ended its answer early", u.Provider),
				}
			}

			return codexRefusal(failure, now)
		},
	})
}

// chatClient chooses the deadline by the stream sent to the provider.
func (s *Server) chatClient(upstreamStream bool) *http.Client {
	if upstreamStream {
		return s.client
	}

	return s.wholeChatClient
}

// compatibleChatClient chooses the SSRF-hardened client by the stream sent to a compatible provider.
func (s *Server) compatibleChatClient(upstreamStream bool) *http.Client {
	if upstreamStream {
		return s.compatibleClient
	}

	return s.compatibleWholeChatClient
}

// chatRequest is a chat completions body as the client sent it.
type chatRequest struct {
	fields map[string]json.RawMessage
	raw    []byte
	model  string
	stream bool
	// wantsUsage says the client asked for the usage frame of a stream.
	wantsUsage bool
}

func parseChatRequest(raw []byte) (chatRequest, error) {
	req := chatRequest{raw: raw}

	if err := json.Unmarshal(raw, &req.fields); err != nil || req.fields == nil {
		return req, errors.New("the body is not a JSON object")
	}

	if err := json.Unmarshal(req.fields["model"], &req.model); err != nil || req.model == "" {
		return req, errors.New("model is required")
	}

	if v, ok := req.fields["stream"]; ok && json.Unmarshal(v, &req.stream) != nil {
		return req, errors.New("stream is true or false")
	}

	if v, ok := req.fields["stream_options"]; ok && string(v) != "null" {
		var options struct {
			IncludeUsage bool `json:"include_usage"`
		}

		if err := json.Unmarshal(v, &options); err != nil {
			return req, errors.New("stream_options is an object")
		}

		req.wantsUsage = options.IncludeUsage
	}

	return req, nil
}

// forUpstream returns the body to send: the client's, with the provider's
// name for the model and, for a stream, a request for its usage.
func (r chatRequest) forUpstream(model string) ([]byte, error) {
	fields := maps.Clone(r.fields)

	name, err := json.Marshal(model)
	if err != nil {
		return nil, fmt.Errorf("encoding the model's name: %w", err)
	}

	fields["model"] = name

	if r.stream {
		options := map[string]json.RawMessage{}
		if v, ok := fields["stream_options"]; ok && string(v) != "null" {
			if err := json.Unmarshal(v, &options); err != nil {
				return nil, fmt.Errorf("reading stream_options: %w", err)
			}
		}

		options["include_usage"] = json.RawMessage("true")

		if fields["stream_options"], err = json.Marshal(options); err != nil {
			return nil, fmt.Errorf("encoding stream_options: %w", err)
		}
	}

	body, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encoding the request: %w", err)
	}

	return body, nil
}

// codeMovesOn reports whether a target's refusal is tried on the next target, or on the Bot's fallback after the
// model's last (issue #1335, rows 1 and 2): the account or the provider cannot serve now, a plan's window or a
// throttle, a balance spent, a key refused or a provider out of capacity, 5xx and 529 included; not a failure no code
// names, which a refusal of the request itself is (a 400, 413 or 422 without a throttle's words reads unknown), since
// another provider would refuse the same. Bifrost rotates on the same failure classes and not on its caller_fault or
// unknown (docs/features/retries-and-fallbacks.mdx:36-47, read 2026-11-28), OpenClaw by its failover reasons
// (failover-policy.ts), and LiteLLM falls back after a 5xx (router.py).
func codeMovesOn(code CoolingCode) bool {
	switch code {
	case CoolingUsageLimit, CoolingRateLimit, CoolingBilling, CoolingAuth, CoolingOverloaded:
		return true
	default:
		return false
	}
}

// targetMovesOn reads a target's answer: why it refused, and whether that sends the request on (codeMovesOn); an
// answer of 2xx is passed on unread.
func targetMovesOn(resp *http.Response) (CoolingCode, bool) {
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return "", false
	}

	code := refusalCode(resp)

	return code, codeMovesOn(code)
}

// refusalCode is why a target refused, read from its answer as an account's rest is (classifyFailure), or the code
// the gateway's own 429 names when every account of the target rests (accountsCooling). It reads the body, at most
// maxErrorBytes, and puts it back for the client.
func refusalCode(resp *http.Response) CoolingCode {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))

	var own errorBody
	if json.Unmarshal(body, &own) == nil && own.Error.CoolingCode != "" {
		return own.Error.CoolingCode
	}

	return classifyFailure(resp.StatusCode, providerCodes(body), string(body))
}

// upstreamFor resolves a target to its provider, adapter and key.
func (s *Service) upstreamFor(ctx context.Context, t Target) (upstream, chatAdapter, error) {
	p, err := s.providers(ctx, t.Provider)
	if err != nil {
		return upstream{}, nil, fmt.Errorf("reading provider %q: %w", t.Provider, err)
	}

	adapter, ok := chatAdapters[p.Kind]

	switch {
	case !ok:
		return upstream{}, nil, fmt.Errorf("provider %q is of kind %s, which the gateway does not serve", p.Name, p.Kind)
	case p.Kind == openCodeFreeKind && !slices.Contains(p.Models, t.UpstreamModel):
		// OpenCode Free serves only what the free tier's list gives now (issue #1706, decision 2), a gateway name made
		// for a model that left it too (review of PR #1711): as a model no account's list has, the next target, or
		// the Bot's fallback, is tried.
		return upstream{}, nil, fmt.Errorf("%w: %s is not among OpenCode's free models now", ErrModelNotServed,
			t.UpstreamModel)
	case !adapter.declared():
		// A built-in provider has its address in its adapter and its
		// credentials in the accounts logged in on the control plane.
		return upstream{Provider: p.Name, Kind: p.Kind, Model: t.UpstreamModel}, adapter, nil
	case p.BaseURL == "":
		return upstream{}, nil, fmt.Errorf("provider %q has no base_url", p.Name)
	case p.APIKeyRef == "":
		return upstream{}, nil, fmt.Errorf("provider %q has no api_key_ref", p.Name)
	}

	key, err := s.secrets(ctx, p.APIKeyRef)
	if err != nil {
		return upstream{}, nil, fmt.Errorf("reading the key of provider %q: %w", p.Name, err)
	}

	return upstream{
		Provider: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, Model: t.UpstreamModel, APIKey: key,
		APIType: p.APIType, CustomHeaders: p.CustomHeaders,
	}, adapter, nil
}

// chatCompletions answers POST /v1/chat/completions.
func (s *Server) chatCompletions(w http.ResponseWriter, r *http.Request) {
	started := s.svc.clock.Now()

	key, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	raw, err := s.readRequest(w, r, key, started)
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

	req, err := parseChatRequest(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error())

		return
	}

	if !key.Allows(req.model) {
		writeError(w, http.StatusForbidden, typePermission, "model_not_allowed",
			fmt.Sprintf("this key may not use model %q", req.model))

		return
	}

	model, err := s.modelOf(r.Context(), req.model)
	if errors.Is(err, ErrModelNotServed) {
		writeError(w, http.StatusNotFound, typeInvalidRequest, codeModelNotServed, notServedMessage(req.model))

		return
	}

	if errors.Is(err, ErrNotFound) || (err == nil && model.Capability != CapabilityChat) {
		writeError(w, http.StatusBadRequest, typeInvalidRequest, "model_not_found",
			fmt.Sprintf("the gateway does not serve a chat model named %q", req.model))

		return
	}

	if err != nil {
		s.internal(w, r, "modelgateway.model_failed", err)

		return
	}

	if !s.svc.KeyServes(r.Context(), key, model) {
		writeError(w, http.StatusForbidden, typePermission, "model_not_allowed", accountsRefuseMessage(req.model))

		return
	}

	record := Usage{KeyID: key.ID, Model: model.Name, Stream: req.stream, started: started, trackTPM: key.hasTPMLimit()}
	serving, served := withServed(withKey(r, key))
	s.serveChat(w, serving, req, model, key, &record, served)
	served.fill(&record)
	record.Duration = s.svc.clock.Now().Sub(started)

	// The client may be gone by now; the record is kept all the same.
	if err := s.svc.recordUsage(context.WithoutCancel(r.Context()), record); err != nil {
		s.logger.ErrorContext(r.Context(), "recording gateway usage",
			slog.String("event", "modelgateway.usage_failed"), slog.String("error", err.Error()))
	}
}

// serveChat tries the model's targets and then the Bot's fallbacks (issues #870
// and #1550). It selects a reply before writing anything to the client.
func (s *Server) serveChat(
	w http.ResponseWriter, r *http.Request, req chatRequest, model Model, key Key, record *Usage, account *served,
) {
	ctx := r.Context()
	reply := chatReply{account: account, bot: key.ChatID != ""}
	defer reply.close()

	// The fallbacks are read once, when first needed: after the model's targets, or before its last target's attempt
	// for a stream, whose first event deadline depends on whether a later model follows (first_event.go).
	var fallbacks []Model
	read := false
	laterModel := func() bool {
		if !read {
			fallbacks, read = s.botFallbacks(ctx, key, model), true
		}

		return len(fallbacks) > 0
	}
	// If this Bot chat fell back to a fallback model within the cache-warm window,
	// try that fallback first so primary recovery does not bust the prompt cache
	// mid-session (issue #1930; From: 9router-go SessionSticky).
	now := s.svc.clock.Now()
	pinnedIdx := -1
	if reply.bot {
		if pinned, ok := s.fallbackPins.get(key.ID, model.Name, now); ok {
			laterModel()
			pinnedIdx = slices.IndexFunc(fallbacks, func(m Model) bool { return m.Name == pinned })
			if pinnedIdx < 0 {
				s.fallbackPins.clear(key.ID, model.Name)
			}
		}
	}

	if pinnedIdx >= 0 {
		candidates := make([]Model, 0, len(fallbacks)+1)
		candidates = append(candidates, fallbacks[pinnedIdx], model)
		for i, fb := range fallbacks {
			if i != pinnedIdx {
				candidates = append(candidates, fb)
			}
		}

		var code CoolingCode
		for i, cand := range candidates {
			if ctx.Err() != nil {
				break
			}
			record.Model = cand.Name
			if i > 0 {
				record.movedOn(code)
			}
			more := i < len(candidates)-1
			var exhausted bool
			exhausted, code = s.tryChat(ctx, req, cand, key.ID, record, &reply, func() bool { return more })
			if !exhausted {
				if cand.Name != model.Name && ctx.Err() == nil && reply.response != nil &&
					reply.response.StatusCode < http.StatusBadRequest {
					s.fallbackPins.set(key.ID, model.Name, cand.Name, now)
				}
				break
			}
			if i == 0 {
				s.fallbackPins.clear(key.ID, model.Name)
			}
		}
	} else {
		exhausted, code := s.tryChat(ctx, req, model, key.ID, record, &reply, laterModel)
		if exhausted {
			laterModel()
			for i, fallback := range fallbacks {
				if ctx.Err() != nil {
					break
				}
				record.Model = fallback.Name
				record.movedOn(code)
				more := i < len(fallbacks)-1
				exhausted, code = s.tryChat(ctx, req, fallback, key.ID, record, &reply, func() bool { return more })
				if !exhausted {
					if reply.bot && ctx.Err() == nil && reply.response != nil &&
						reply.response.StatusCode < http.StatusBadRequest {
						s.fallbackPins.set(key.ID, model.Name, fallback.Name, now)
					}
					break
				}
			}
		}
	}

	if ctx.Err() != nil {
		record.Outcome, record.Error = OutcomeClientGone, ""

		return
	}

	reply.restore(record)
	if resp := reply.response; resp != nil {
		if record.Outcome == OutcomeNoAccount {
			relayCooling(w, resp)

			return
		}
		s.relay(w, r, req, resp, record)

		return
	}

	record.Outcome = OutcomeTransportError
	message := fmt.Sprintf("no provider of model %q could be reached", record.Model)
	if record.Error != "" {
		message = record.Error
	}
	writeError(w, http.StatusBadGateway, typeServer, "upstream_unavailable", message)
}

// chatReply retains the last provider answer or send error while the remaining
// candidates are tried. A candidate that was skipped cannot replace it.
type chatReply struct {
	response  *http.Response
	usage     Usage
	account   *served
	served    served
	attempted bool
	bot       bool
}

func (r *chatReply) close() {
	if r.response != nil {
		_ = r.response.Body.Close()
	}
}

func (r *chatReply) keep(usage Usage, response *http.Response, attempted bool) {
	if r.bot && r.attempted && !attempted {
		if response != nil {
			_ = response.Body.Close()
		}

		return
	}
	r.close()
	r.response, r.usage, r.served, r.attempted = response, usage, *r.account, attempted
}

func (r *chatReply) restore(record *Usage) {
	r.usage.Attempts = record.Attempts
	r.usage.CoolingCode = record.CoolingCode
	r.usage.MovedOnReason = record.MovedOnReason
	*record, *r.account = r.usage, r.served
}

// botFallbacks are the chat models the Bot of a chat's key falls back to after model, in its order (issue #870).
func (s *Server) botFallbacks(ctx context.Context, key Key, model Model) []Model {
	if key.ChatID == "" || s.chatFallbacks == nil || ctx.Err() != nil {
		return nil
	}

	names, err := s.chatFallbacks(ctx, key.ChatID, model.Name)
	if err != nil {
		s.logger.WarnContext(ctx, "reading Bot fallbacks", slog.String("error", err.Error()))
	}

	models := make([]Model, 0, len(names))
	for _, name := range names {
		fallback, err := s.svc.GetModel(ctx, name)
		if err != nil || fallback.Capability != CapabilityChat {
			continue
		}

		models = append(models, fallback)
	}

	return models
}

// tryChat tries a model's targets in order. It reports whether the last target
// ended on a network failure or a code that moves on, including resting
// accounts, and returns that code (issues #1335, #1550 and #1916). laterModel
// says a Bot fallback follows the model; any streamed attempt that another
// target or fallback follows waits firstEventTimeout for its first event
// (first_event.go).
func (s *Server) tryChat(
	ctx context.Context, req chatRequest, model Model, keyID string, record *Usage, reply *chatReply,
	laterModel func() bool,
) (bool, CoolingCode) {
	var (
		cooling   modelCooling
		exhausted bool
		code      CoolingCode
	)
	record.Outcome, record.Error = "", ""
	for i, target := range model.Targets {
		if ctx.Err() != nil {
			return false, ""
		}
		last := i == len(model.Targets)-1
		noteServed(ctx, "")
		record.failure = ""
		record.Attempts++
		record.Provider, record.UpstreamModel = target.Provider, target.UpstreamModel
		record.Status = 0

		probe, retryAfter, allowed := s.modelBreakers.allow(target.Provider, target.UpstreamModel)
		if !allowed {
			cooling.addCircuitOpen(retryAfter)
			exhausted, code = true, CoolingOverloaded
			if !last {
				record.movedOn(CoolingOverloaded)
			}
			s.logger.WarnContext(ctx, "skipping target: model circuit breaker open",
				slog.String("event", "modelgateway.circuit_open"), slog.String("provider", target.Provider),
				slog.String("model", model.Name), slog.String("upstream_model", target.UpstreamModel),
				slog.Duration("retry_after", retryAfter))

			continue
		}

		attempt, first := ctx, (*firstEvent)(nil)
		if req.stream && (!last || laterModel()) {
			attempt, first = awaitFirstEvent(ctx, firstEventTimeout)
		}

		held := &slotsHeld{}
		attempt = context.WithValue(attempt, slotsHeldKey{}, held)

		resp, err := s.send(attempt, chatCall{req: req, keyID: keyID, model: model.Name}, target)
		if ctx.Err() != nil {
			held.flush()
			if probe {
				s.modelBreakers.releaseProbe(target.Provider, target.UpstreamModel)
			}
			if first != nil {
				first.abandon(resp)
			} else if resp != nil {
				_ = resp.Body.Close()
			}

			return false, ""
		}
		if first != nil {
			resp, err = first.wait(resp, err) //nolint:bodyclose // chatReply owns the body.
		}
		if err != nil {
			s.noteBreakerOutcome(target.Provider, target.UpstreamModel, probe, nil, "", err)
			held.flush()
			if cooling.add(err) {
				// Every account of the target rests, or none serves the model: the next target is tried, as before.
				// A skip that names no code keeps the code of the move before it (review of PR #1342).
				exhausted = true
				if c := restCode(err); c != "" {
					code = c
				}
				if !last {
					record.movedOn(code)
				}

				continue
			}
			network, moves := errors.AsType[*chatTransportError](err)
			exhausted, code = moves, ""
			failed := *record
			failed.Outcome = OutcomeTransportError
			if moves {
				record.failure = fmt.Sprintf("provider of model %q: %s", model.Name, network.reason)
				if reply.bot {
					failed.Error = record.failure
				}
				if !last {
					record.movedOn("")
				}
			}
			reply.keep(failed, nil, true)

			s.logger.WarnContext(ctx, "a gateway target gave no answer",
				slog.String("event", "modelgateway.target_failed"), slog.String("provider", target.Provider),
				slog.String("model", model.Name), slog.String("error", err.Error()))

			continue
		}

		record.Status = resp.StatusCode
		cooling.other = true

		var moves bool
		code, moves = targetMovesOn(resp)
		s.noteBreakerOutcome(target.Provider, target.UpstreamModel, probe, resp, code, nil)
		held.flush()
		reply.keep(*record, resp, true)
		if moves && !last {
			record.movedOn(code)

			continue
		}

		return moves, code
	}

	//nolint:bodyclose // chatReply owns the body.
	resp := s.coolingResponse(ctx, "/v1/chat/completions", cooling, record, len(req.raw))
	reply.keep(*record, resp, false)

	return exhausted, code
}

// slotsHeld holds the account places a failed attempt would free, until tryChat has told the model's circuit
// breaker how the attempt ended: a request waiting for the place then reads the breaker as that outcome left it,
// not as it was before (review of PR #1978). An attempt that must wait for another account's place frees them first
// (freeHeldSlots).
type slotsHeld struct {
	mu  sync.Mutex
	fns []func()
}

type slotsHeldKey struct{}

func (h *slotsHeld) flush() {
	h.mu.Lock()
	fns := h.fns
	h.fns = nil
	h.mu.Unlock()

	for _, fn := range fns {
		fn()
	}
}

// slotsAfterOutcome frees a place once the attempt's breaker outcome is noted, or at once when no attempt waits
// for one.
func slotsAfterOutcome(ctx context.Context, release func()) {
	held, ok := ctx.Value(slotsHeldKey{}).(*slotsHeld)
	if !ok {
		release()

		return
	}

	held.mu.Lock()
	held.fns = append(held.fns, release)
	held.mu.Unlock()
}

// freeHeldSlots frees the places an attempt holds before its breaker outcome is noted. A request calls it before it
// waits for another account's place: a held place it waits beside could be the one the other request waits for.
func freeHeldSlots(ctx context.Context) {
	if held, ok := ctx.Value(slotsHeldKey{}).(*slotsHeld); ok {
		held.flush()
	}
}

// movedOn keeps in the record the code the request moved on for (issue #1335, row 6); a move that names none, such
// as a target with no account at all, keeps the last one (review of PR #1342).
func (u *Usage) movedOn(code CoolingCode) {
	if code != "" {
		u.CoolingCode = code
	}

	// A network failure, a missed first event included, that gave no answer to keep is kept beside it, after the
	// ones moved on from before, in attempt order (issue #1550). The row clips the whole at maxErrorText, so the
	// earliest stay.
	if u.failure != "" {
		if u.MovedOnReason != "" {
			u.MovedOnReason += movedOnSeparator
		}
		u.MovedOnReason += u.failure
		u.failure = ""
	}
}

// movedOnSeparator joins the failures a request moved on from, in attempt order (Usage.MovedOnReason).
const movedOnSeparator = "; "

// restCode is the code a target's resting accounts give (modelCooling.add): why the account free first rests, or
// none for a target no account can serve.
func restCode(err error) CoolingCode {
	var cooling *CoolingError
	if errors.As(err, &cooling) {
		return cooling.Code
	}

	return ""
}

// send makes one attempt at one target and returns the answer in OpenAI's
// chat format.
func (s *Server) send(ctx context.Context, call chatCall, target Target) (*http.Response, error) {
	u, adapter, err := s.svc.upstreamFor(ctx, target)
	if err != nil {
		return nil, err
	}

	call.upstream = u
	if call.optionalSchema && !u.supportsOptionalSchema() {
		call.req, err = call.req.withoutResponseFormat()
		if err != nil {
			return nil, err
		}
	}

	return adapter.do(ctx, s, call)
}

// relay passes a provider's answer to the client and fills the record.
func (s *Server) relay(w http.ResponseWriter, r *http.Request, req chatRequest, resp *http.Response, record *Usage) {
	contentType := resp.Header.Get("Content-Type")

	switch {
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		// The provider's own status and body, as 9router-go passes them.
		record.Outcome = OutcomeUpstreamError

		if retry := resp.Header.Get("Retry-After"); retry != "" {
			w.Header().Set("Retry-After", retry)
		}

		recordRefusal(r.Context(), record, copyBody(w, resp, contentType, maxErrorBytes), len(req.raw))
	case req.stream && strings.HasPrefix(contentType, "text/event-stream"):
		s.relayStream(w, r, req, resp, record)
	default:
		// A plain answer, also when a stream was asked for and the provider
		// sent JSON instead.
		body := copyBody(w, resp, contentType, maxResponseBytes)

		var answer struct {
			Usage json.RawMessage `json:"usage"`
		}

		if json.Unmarshal(body, &answer) == nil && record.Tokens.merge(answer.Usage) {
			noteTokened(r.Context())
		}

		record.Tokens.estimate(len(req.raw), len(body))
		record.Outcome = OutcomeOK
	}
}

// copyBody writes a provider's status and body to the client, up to limit
// bytes, and returns the provider's body, which the usage row reads, also when
// the client is told another (forClient).
func copyBody(w http.ResponseWriter, resp *http.Response, contentType string, limit int64) []byte {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, limit))

	shown, own := forClient(resp, body)
	if contentType == "" || own {
		contentType = "application/json"
	}

	// Content-Length and Transfer-Encoding are the server's to set for what
	// it writes; copying the provider's makes them disagree with the body
	// (9router-go, handlers/chat/chat.go).
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(resp.StatusCode)
	// The client went away when it fails; nothing is left to tell it. The gateway's own body is JSON it encoded,
	// served as application/json, not a page.
	_, _ = w.Write(shown) //nolint:gosec // G705: an API's JSON body, never HTML

	return body
}

// clientBodyHeader names the header of a provider's refusal, inside the gateway, that holds the body its client is
// told in place of the provider's (hideCodex402, issue #1485). It is never sent: a refusal is written to the client
// with its Content-Type and Retry-After only (copyBody, passMessagesRefusal). Every decision the gateway takes from
// the refusal (the next account or target, the usage row, a policy refusal) reads the provider's own body.
const clientBodyHeader = "X-Hypomnema-Client-Body"

// forClient is the body of a refusal as its client is told it, and whether the gateway made it (clientBodyHeader).
func forClient(resp *http.Response, body []byte) ([]byte, bool) {
	if own := resp.Header.Get(clientBodyHeader); own != "" {
		return []byte(own), true
	}

	return body, false
}

// streamChunk is what the gateway reads of a chunk; the chunk itself is
// passed on as the provider sent it, since a re-encoded chunk gains or loses
// fields that strict clients trip on (Coder's gateway,
// intercept/chatcompletions/streaming.go).
type streamChunk struct {
	Usage   json.RawMessage `json:"usage"`
	Choices []struct {
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

// relayStream passes a provider's event stream to the client line by line.
func (s *Server) relayStream(
	w http.ResponseWriter, r *http.Request, req chatRequest, resp *http.Response, record *Usage,
) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}

	flush()

	// A scanner blocks in Read and takes no deadline, so a silent provider is
	// ended by closing its body, as 9router-go and Bifrost do.
	idle := watchStreamIdle(resp.Body, s.idleTimeout)
	defer idle.timer.Stop()

	scanBuf := getSSEScannerBuf()
	defer putSSEScannerBuf(scanBuf)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(*scanBuf, maxLineBytes)

	var (
		done, finished, clientGone bool
		sent                       int
		failure                    string
	)

	for scanner.Scan() {
		idle.reset()

		// Only data lines are passed on; comments and event names are not, as
		// in new-api and Bifrost.
		payload, isData := bytes.CutPrefix(scanner.Bytes(), []byte("data:"))
		if !isData {
			continue
		}

		payload = bytes.TrimSpace(payload)
		noteStreamFailure(&failure, payload)
		notePolicyRefusal(record, payload)
		if string(payload) == "[DONE]" {
			done = true

			break
		}

		var chunk streamChunk

		usageOnly := false

		if json.Unmarshal(payload, &chunk) == nil {
			hasUsage := record.Tokens.merge(chunk.Usage)
			if hasUsage {
				noteTokened(r.Context())
			}

			usageOnly = hasUsage && len(chunk.Choices) == 0
			finished = finished || slices.ContainsFunc(chunk.Choices, func(c struct {
				FinishReason *string `json:"finish_reason"`
			}) bool {
				return c.FinishReason != nil
			})
		}

		// The usage frame was asked for by the gateway; a client that did not
		// ask does not get it.
		if usageOnly && !req.wantsUsage {
			continue
		}

		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			clientGone = true

			break
		}

		sent += len(payload)

		flush()
		record.firstChunk(s.svc.clock.Now())

		if finished && failure == "" && delivered(w) {
			// The frame of the chunk with the finish reason reached the client whole (issue #1621).
			answerEnded(resp.Body)
		}
	}

	switch {
	case failure != "":
		record.Outcome, record.Error = OutcomeTruncated, failure
	case clientGone || r.Context().Err() != nil:
		record.Outcome = OutcomeClientGone
	case done || finished:
		// A provider that closes after its finish reason has finished
		// (Bifrost); the end mark is the gateway's to send.
		record.Outcome = OutcomeOK

		if _, err := io.WriteString(w, "data: [DONE]\n\n"); err == nil && delivered(w) {
			answerEnded(resp.Body)
		}
	default:
		// A provider that died looks like a clean end of the body, so only an
		// end mark or a finish reason says the answer is whole (Bifrost).
		record.Outcome, record.Error = OutcomeTruncated, idle.endReason(scanner.Err(), "a finish reason or [DONE]")

		_, _ = io.WriteString(w, `data: {"error":{"message":"the provider's answer ended early",`+
			`"type":"server_error","code":"upstream_truncated"}}`+"\n\n")
	}

	flush()
	record.Tokens.estimate(len(req.raw), sent)
}
