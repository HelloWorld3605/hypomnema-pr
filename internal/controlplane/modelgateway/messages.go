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
	"net/http"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// POST /v1/messages and /v1/messages/count_tokens (issue #273): for a client
// that speaks Anthropic's Messages format, Claude Code above all. The request
// is passed to Anthropic under a Claude subscription account logged in on the
// control plane, and the answer goes back as it comes, as /v1/responses does
// for Codex. It follows CLIProxyAPI: a client that is Claude Code is passed
// unchanged with its own headers (claude_client_detection.go,
// claude_executor_request.go), any other is disguised as the chat route
// disguises; the gateway's own errors in Anthropic's shape (code_handlers.go);
// count_tokens asked of Anthropic (claude_executor_tokens.go). The usage is
// read from message_start and message_delta (9router usageTracking.js).
//
// Native Messages targets (Claude subscriptions, anthropic_compatible and
// OpenCode Go Messages models) are passed through directly; other providers
// are asked in chat's format and translated back (package claude,
// ChatFromMessages), as CLIProxyAPI, 9router-go and 9router do. Left out:
// renaming a client's tools, which 9router-go and 9router do always.

type messagesRequest struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Metadata struct {
		UserID string `json:"user_id"`
	} `json:"metadata"`
}

// messagesCall is one request on its way to Anthropic.
type messagesCall struct {
	path       string
	keyID      string
	raw        []byte
	req        messagesRequest
	claudeCode bool
	detection  claude.Detection
	session    string
	header     http.Header
	wire       claude.Wire
	// generates says the call makes an answer: it is disguised for a client
	// that is not Claude Code, and its usage is recorded. count_tokens does not.
	generates bool
}

func (s *Server) messages(w http.ResponseWriter, r *http.Request) {
	s.serveMessages(w, r, "/v1/messages", true)
}

func (s *Server) countTokens(w http.ResponseWriter, r *http.Request) {
	s.serveMessages(w, r, "/v1/messages/count_tokens", false)
}

func (s *Server) serveMessages(w http.ResponseWriter, r *http.Request, path string, generates bool) {
	started := s.svc.clock.Now()

	key, ok := s.authenticateAs(w, r, writeAnthropicError)
	if !ok {
		return
	}

	raw, err := s.readRequest(w, r, key, started)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeAnthropicError(w, http.StatusRequestEntityTooLarge, typeInvalidRequest, "",
				fmt.Sprintf("the request is over %d bytes", maxRequestBytes))

			return
		}

		writeAnthropicError(w, http.StatusBadRequest, typeInvalidRequest, "", "the request body could not be read")

		return
	}

	call := messagesCall{path: path, keyID: key.ID, raw: raw, header: r.Header, generates: generates}
	if err := json.Unmarshal(raw, &call.req); err != nil || call.req.Model == "" {
		writeAnthropicError(w, http.StatusBadRequest, typeInvalidRequest, "",
			"the request is a JSON object that names a model")

		return
	}

	if !key.Allows(call.req.Model) {
		writeAnthropicError(w, http.StatusForbidden, typePermission, "",
			fmt.Sprintf("this key may not use model %q", call.req.Model))

		return
	}

	model, err := s.modelOf(r.Context(), call.req.Model)
	if errors.Is(err, ErrModelNotServed) {
		writeAnthropicError(w, http.StatusNotFound, "not_found_error", "", notServedMessage(call.req.Model))

		return
	}

	if errors.Is(err, ErrNotFound) || (err == nil && model.Capability != CapabilityChat) {
		writeAnthropicError(w, http.StatusNotFound, "not_found_error", "",
			fmt.Sprintf("the gateway does not serve a chat model named %q", call.req.Model))

		return
	}

	if err != nil {
		s.logger.ErrorContext(r.Context(), "the model gateway failed",
			slog.String("event", "modelgateway.model_failed"), slog.String("error", err.Error()))
		writeAnthropicError(w, http.StatusInternalServerError, typeServer, "", "internal error")

		return
	}

	if !s.svc.KeyServes(r.Context(), key, model) {
		writeAnthropicError(w, http.StatusForbidden, typePermission, "model_not_allowed",
			accountsRefuseMessage(call.req.Model))

		return
	}

	call.detection = claude.DetectBytes(r.Header, call.raw, !generates)
	call.claudeCode = call.detection.Confirmed

	call.session = r.Header.Get("X-Claude-Code-Session-Id")
	if call.session == "" {
		call.session = claudeSession(key.ID)
	}

	record := Usage{
		KeyID: key.ID, Model: model.Name, Stream: call.req.Stream, started: started,
		trackTPM: key.hasTPMLimit(), omitErrorText: key.OmitErrorText, Effort: requestEffort(call.raw),
	}
	serving, served := withServed(withKey(r, key))
	s.passMessages(w, serving, call, model, &record)
	served.fill(&record)

	if !generates {
		return
	}

	if record.Attempts == 0 {
		// Refused before any target was tried (a model served on chat completions only, issue #1706): nothing was
		// served, so nothing is recorded, as /v1/responses records nothing then (issue #1147).
		return
	}

	record.Duration = s.svc.clock.Now().Sub(started)

	// The client may be gone by now; the record is kept all the same.
	if err := s.svc.recordUsage(context.WithoutCancel(r.Context()), record); err != nil {
		s.logger.ErrorContext(r.Context(), "recording gateway usage",
			slog.String("event", "modelgateway.usage_failed"), slog.String("error", err.Error()))
	}
}

// passMessages tries the model's targets in order, as serveChat does, and
// fills the record. A Claude subscription is passed the request as it is; any
// other target is asked in chat's format and its answer turned back into
// Messages (9router-go chat.go). count_tokens is asked of a Claude target only,
// and estimated without one, as 9router-go and 9router estimate it.
func (s *Server) passMessages(w http.ResponseWriter, r *http.Request, call messagesCall, model Model, record *Usage) {
	ctx := r.Context()

	attempts, chatOnly := s.messagesAttempts(ctx, call, model)
	if len(attempts) == 0 {
		if chatOnly && call.generates {
			// OpenCode Free's models are served on chat completions alone (issue #1706, decision 3): a request the
			// client can send there, not a provider out of reach.
			writeAnthropicError(w, http.StatusBadRequest, typeInvalidRequest, "",
				fmt.Sprintf("model %q is served on /v1/chat/completions only", model.Name))

			return
		}

		if !call.generates {
			writeJSON(w, http.StatusOK, map[string]int{"input_tokens": max(len(call.raw)/4, 1)})

			return
		}

		// Every target was counted and none could be used, as the chat route counts a target it cannot use
		// (tryChat): the row names the last, and is one the table takes (attempts > 0, issue #1147).
		if n := len(model.Targets); n > 0 {
			last := model.Targets[n-1]
			record.Attempts, record.Provider, record.UpstreamModel = n, last.Provider, last.UpstreamModel
		}

		record.Outcome = OutcomeTransportError

		writeAnthropicError(w, http.StatusBadGateway, typeServer, "",
			fmt.Sprintf("no provider of model %q could be reached", model.Name))

		return
	}

	var (
		chat          *chatRequest
		agyChat       *chatRequest
		imagesOmitted bool
		cooling       modelCooling
	)

	for i := 0; i < len(attempts); i++ {
		a := attempts[i]
		last := i == len(attempts)-1
		noteServed(ctx, "")
		record.Attempts, record.Provider, record.UpstreamModel = i+1, a.upstream.Provider, a.upstream.Model
		record.Status = 0

		probe, retryAfter, allowed := s.modelBreakers.allow(a.upstream.Provider, a.upstream.Model)
		if !allowed {
			cooling.addCircuitOpen(retryAfter)
			if !last {
				record.movedOn(CoolingOverloaded)
			}
			s.logger.WarnContext(ctx, "skipping target: model circuit breaker open",
				slog.String("event", "modelgateway.circuit_open"), slog.String("provider", a.upstream.Provider),
				slog.String("model", model.Name), slog.String("upstream_model", a.upstream.Model),
				slog.Duration("retry_after", retryAfter))

			continue
		}

		var (
			resp *http.Response
			err  error
		)

		attempt, first := ctx, (*firstEvent)(nil)
		if call.req.Stream && !last {
			attempt, first = awaitFirstEvent(ctx, firstEventTimeout)
		}

		switch {
		case a.openCode != nil:
			resp, err = s.openCodeMessages(attempt, *a.openCode, call, a.upstream.Model)
		case a.anthropicCompat:
			resp, err = s.anthropicCompatibleMessages(attempt, call, a.upstream)
		case a.claude:
			resp, err = s.claudeMessages(attempt, &call, a.upstream.Model)
		default:
			inlineToolImages := a.upstream.Kind == "antigravity_subscription" && s.usesAgy(ctx, a.upstream.Provider)

			chosen := &chat
			if inlineToolImages {
				chosen = &agyChat
			}

			if *chosen == nil {
				translated, terr := chatFromMessages(call.raw, inlineToolImages)
				if terr != nil {
					if probe {
						s.modelBreakers.releaseProbe(a.upstream.Provider, a.upstream.Model)
					}
					if first != nil {
						first.abandon(nil)
					}
					writeAnthropicError(w, http.StatusBadRequest, typeInvalidRequest, "", terr.Error())

					return
				}

				*chosen = &translated
			}

			resp, err = s.send(attempt, chatCall{req: **chosen, keyID: call.keyID, model: model.Name}, a.target)
		}

		if first != nil {
			if ctx.Err() != nil {
				if probe {
					s.modelBreakers.releaseProbe(a.upstream.Provider, a.upstream.Model)
				}
				if resp != nil {
					_ = resp.Body.Close()
				}
				first.abandon(nil)
				record.Outcome = OutcomeClientGone

				return
			}
			resp, err = first.wait(resp, err)
		}

		if err != nil {
			if ctx.Err() != nil {
				if probe {
					s.modelBreakers.releaseProbe(a.upstream.Provider, a.upstream.Model)
				}
				record.Outcome = OutcomeClientGone

				return
			}
			var bad *badMessagesError
			if errors.As(err, &bad) {
				if probe {
					s.modelBreakers.releaseProbe(a.upstream.Provider, a.upstream.Model)
				}
				writeAnthropicError(w, http.StatusBadRequest, typeInvalidRequest, "", bad.Error())

				return
			}
			s.noteBreakerOutcome(a.upstream.Provider, a.upstream.Model, probe, nil, "", err)
			if cooling.add(err) {
				// The code of a target whose accounts all rest is kept as a move's (issue #1335, row 6).
				if !last {
					record.movedOn(restCode(err))
				}

				continue
			}
			if network, ok := errors.AsType[*chatTransportError](err); ok && !last {
				record.failure = fmt.Sprintf("provider of model %q: %s", model.Name, network.reason)
				record.movedOn("")
			}

			s.logger.WarnContext(ctx, "a gateway target gave no answer",
				slog.String("event", "modelgateway.target_failed"), slog.String("provider", a.upstream.Provider),
				slog.String("model", model.Name), slog.String("error", persistedUpstreamText(ctx, err.Error())))

			continue
		}

		record.Status = resp.StatusCode
		cooling.other = true

		if !imagesOmitted && s.omitRefusedImages(ctx, resp, &call) {
			if probe {
				s.modelBreakers.releaseProbe(a.upstream.Provider, a.upstream.Model)
			}
			// The same target is asked again, without the images (issue #796).
			drain(resp)

			chat, agyChat, imagesOmitted = nil, nil, true
			i--

			continue
		}

		// The code decides whether the next target is tried, and the record keeps it (issue #1335, rows 1 and 6).
		code, moves := targetMovesOn(resp)
		s.noteBreakerOutcome(a.upstream.Provider, a.upstream.Model, probe, resp, code, nil)
		if moves && !last {
			record.movedOn(code)
			drain(resp)

			continue
		}

		switch {
		case resp.StatusCode < 200 || resp.StatusCode > 299:
			record.Outcome = OutcomeUpstreamError

			record.Error = errorText(passMessagesRefusal(w, resp))
		case !a.claude:
			s.relayFromChat(w, r, call, model.Name, resp, record)
		case call.req.Stream && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"):
			s.relayMessages(w, r, len(call.raw), resp, record, &call.wire)
		default:
			passMessagesAnswer(w, len(call.raw), resp, record, &call.wire)
		}

		_ = resp.Body.Close()

		return
	}

	if resp := s.coolingResponse(ctx, r.URL.Path, cooling, record, len(call.raw)); resp != nil {
		relayCooling(w, resp)
		_ = resp.Body.Close()
		return
	}
	record.Outcome = OutcomeTransportError

	writeAnthropicError(w, http.StatusBadGateway, typeServer, "",
		fmt.Sprintf("no provider of model %q could be reached", model.Name))
}

// omitRefusedImages takes the images out of a call whose target answered that
// it could not process an image, and says whether it did (issue #796). The
// image stays in the client's history and is sent on each turn, so the
// request is asked again without it, as Hermes retries a corrupt image's call
// (agent/turn_recovery.py, _strip_request_images_and_retry). A refusal of any
// other kind is left readable as it came.
func (s *Server) omitRefusedImages(ctx context.Context, resp *http.Response, call *messagesCall) bool {
	if resp.StatusCode != http.StatusBadRequest {
		return false
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))

	if !claude.RefusesImage(body) {
		return false
	}

	raw, ok := claude.WithoutImages(call.raw)
	if !ok {
		return false
	}

	call.raw = raw

	s.logger.WarnContext(ctx, "a provider could not process an image; asking again without the images",
		slog.String("event", "modelgateway.image_omitted"))

	return true
}

// messagesAttempt is one target a Messages request may go to.
type messagesAttempt struct {
	target   Target
	upstream upstream
	// claude says the target answers in Messages' own format: a Claude
	// subscription, an OpenCode Go model served on Messages, or an
	// anthropic_compatible provider.
	claude          bool
	anthropicCompat bool
	openCode        *openCodeProvider
}

// messagesAttempts are the targets of a model a call can be sent to, in order.
// chatOnly says a target was left out because its provider serves chat completions only (OpenCode Free, issue
// #1706: OmniRoute's relay contract serves the chat format alone, prepareRelayRequest).
func (s *Server) messagesAttempts(
	ctx context.Context, call messagesCall, model Model,
) (attempts []messagesAttempt, chatOnly bool) {

	for _, target := range model.Targets {
		u, _, err := s.svc.upstreamFor(ctx, target)
		if err != nil {
			s.logger.WarnContext(ctx, "a gateway target cannot be used",
				slog.String("event", "modelgateway.target_failed"), slog.String("provider", target.Provider),
				slog.String("model", model.Name), slog.String("error", err.Error()))

			continue
		}

		if u.Kind == openCodeFreeKind {
			chatOnly = true

			continue
		}

		claudeTarget := u.Kind == "claude_subscription"
		anthropicCompatTarget := u.Kind == profilestore.ProviderAnthropicCompatible && call.generates
		// An OpenCode Go (issue #854) model served on Messages is passed the request as it is.
		var openCode *openCodeProvider
		if p, ok := openCodeOf(u.Kind); ok && call.generates && s.accounts != nil &&
			s.svc.openCodeWire(ctx, u.Kind, u.Model) == goWireMessages {
			openCode = &p
		}

		if (claudeTarget && s.accounts == nil) || (!claudeTarget && !call.generates) {
			continue
		}

		attempts = append(attempts, messagesAttempt{
			target: target, upstream: u,
			claude:          claudeTarget || openCode != nil || anthropicCompatTarget,
			anthropicCompat: anthropicCompatTarget,
			openCode:        openCode,
		})
	}

	return attempts, chatOnly
}

// openCodeMessages passes a request to an OpenCode Go model served on
// Messages under the provider's keys: the client's body with the model's name
// at OpenCode (issues #854, #965).
func (s *Server) openCodeMessages(
	ctx context.Context, p openCodeProvider, call messagesCall, upstreamModel string,
) (*http.Response, error) {
	body, err := withModel(call.raw, upstreamModel, nil)
	if err != nil {
		return nil, &badMessagesError{err: err}
	}

	accept := "application/json"
	if call.req.Stream {
		accept = "text/event-stream"
	}

	return s.underOpenCode(ctx, p, upstreamModel, openCodeGoSession(call.session), goWireMessages, body, accept, nil)
}

// chatFromMessages is a Messages request as the chat route reads one. When inlineToolImages is true (the agy path,
// issue #2056), each tool_result's images stay inside its own role="tool" message rather than being lifted into a
// trailing user message.
func chatFromMessages(raw []byte, inlineToolImages bool) (chatRequest, error) {
	var (
		body []byte
		err  error
	)

	if inlineToolImages {
		body, err = claude.ChatFromMessagesWithInlineToolImages(raw)
	} else {
		body, err = claude.ChatFromMessages(raw)
	}

	if err != nil {
		return chatRequest{}, fmt.Errorf("translating the request: %w", err)
	}

	return parseChatRequest(body)
}

// claudeMessages passes a request to a Claude subscription under its accounts.
func (s *Server) claudeMessages(ctx context.Context, call *messagesCall, upstreamModel string) (*http.Response, error) {
	return s.underModelAccounts(ctx, claudeAccountRuntime, unlistedModel(upstreamModel), call.session, nil, nil,
		func(token AccountToken) (*http.Response, error) {
			resp, stood, err := s.messagesCall(ctx, "", &token, call, upstreamModel)
			if err != nil {
				return nil, err
			}

			if resp.StatusCode != http.StatusOK {
				return s.claudeRefused(ctx, token, resp, stood), nil
			}

			// The account's failures in a row are forgotten once the answer is over, unless its client left first
			// (issue #1621).
			return whenOpened(ctx, resp, func() { s.accountState.served(token.AccountID) }), nil
		})
}

// relayFromChat turns a chat answer into a Messages answer: a stream event by
// event, a whole answer at once.
func (s *Server) relayFromChat(
	w http.ResponseWriter, r *http.Request, call messagesCall, model string, resp *http.Response, record *Usage,
) {
	id := s.svc.newID("msg")

	if !call.req.Stream || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))

		answer, usage, err := claude.MessageFromChat(body, model, id)
		if err != nil {
			record.Outcome = OutcomeUpstreamError

			writeAnthropicError(w, http.StatusBadGateway, typeServer, "", "the provider's answer could not be read")

			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(answer) // The client went away; nothing is left to tell it.

		record.Outcome = OutcomeOK
		if usage != nil {
			noteTokened(r.Context())
		}

		record.Tokens = chatTokens(usage)
		record.Tokens.estimate(len(call.raw), len(body))

		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)

	idle := watchStreamIdle(resp.Body, s.idleTimeout)
	defer idle.timer.Stop()

	scanBuf := getSSEScannerBuf()
	defer putSSEScannerBuf(scanBuf)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(*scanBuf, maxEventBytes)

	stream := claude.NewFromChatStream(id, model)
	sent := 0

	write := func(frames []byte) bool {
		if len(frames) == 0 {
			return true
		}

		if _, err := w.Write(frames); err != nil {
			return false
		}

		sent += len(frames)

		if flusher != nil {
			flusher.Flush()
		}

		record.firstChunk(s.svc.clock.Now())

		return true
	}

	clientGone := false
	var failure string

	for scanner.Scan() {
		idle.reset()

		payload, isData := bytes.CutPrefix(scanner.Bytes(), []byte("data:"))
		if isData {
			noteStreamFailure(&failure, payload)
			notePolicyRefusal(record, payload)

			if !write(stream.Chunk(payload)) {
				clientGone = true

				break
			}

			if stream.Ended() && failure == "" && delivered(w) {
				// The translated end, message_stop, reached the client whole (issue #1621).
				answerEnded(resp.Body)
			}
		}
	}

	ended := stream.Ended()
	finished := !ended && scanner.Err() == nil && !idle.expired.Load() && stream.Finished()

	if !clientGone && !ended && r.Context().Err() == nil {
		// The provider's stream stopped without [DONE]: the message is closed
		// so the client is not left waiting. A stream that sent finish_reason
		// and closed cleanly finished (chat.go, Bifrost); one cut before
		// finish_reason is recorded as truncated.
		clientGone = !write(stream.Close())
		if !clientGone && finished {
			ended = true

			if failure == "" && delivered(w) {
				answerEnded(resp.Body)
			}
		}
	}

	switch {
	case failure != "":
		record.Outcome, record.Error = OutcomeTruncated, failure
	case clientGone || r.Context().Err() != nil:
		record.Outcome = OutcomeClientGone
	case ended:
		record.Outcome = OutcomeOK
	default:
		record.Outcome, record.Error = OutcomeTruncated, idle.endReason(scanner.Err(), "the chat stream's end marker")
	}

	usage := stream.Usage()
	if usage != nil {
		noteTokened(r.Context())
	}

	record.Tokens = chatTokens(usage)
	record.Tokens.estimate(len(call.raw), sent)
}

func chatTokens(u *claude.ChatUsage) Tokens {
	if u == nil {
		return Tokens{}
	}

	return Tokens{
		Prompt: u.PromptTokens, Completion: u.CompletionTokens, Cached: u.Cached(),
		CacheWrite: u.CacheCreationInputTokens, CacheWrite1h: u.CacheWrite1h(), Reasoning: u.Reasoning(),
	}
}

// badMessagesError is a body that cannot be passed on: the client's to fix.
type badMessagesError struct{ err error }

func (e *badMessagesError) Error() string { return e.err.Error() }

// messagesCall sends a request under an account. A token Anthropic refuses is
// refreshed once and the request sent again; token is then the new one. stood
// says a 401 stood after the refresh (retryRefused).
func (s *Server) messagesCall(
	ctx context.Context, provider string, token *AccountToken, call *messagesCall, upstreamModel string,
) (*http.Response, bool, error) {
	send := func(token AccountToken) (*http.Response, error) {
		result, err := claude.PassThrough(call.raw, claude.PassOptions{
			Model: upstreamModel, Token: token.AccessToken, AccountID: token.AccountID, Session: call.session,
			Entrypoint: call.detection.Entrypoint, Incoming: call.header,
			Disguise: call.generates && !call.claudeCode, CountTokens: !call.generates,
		})
		if err != nil {
			return nil, &badMessagesError{err: err}
		}

		call.wire = result.Wire

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.claudeURL+call.path+"?beta=true",
			bytes.NewReader(result.Body))
		if err != nil {
			return nil, fmt.Errorf("building the request to Claude: %w", err)
		}

		// The wire is the ported request: identity, the per-request beta list,
		// the first-party completion headers and transport negotiation.
		for name, value := range result.Wire.Headers {
			req.Header.Set(name, value)
		}

		req.Header.Set("Authorization", "Bearer "+token.AccessToken)
		req.Header.Set("Content-Type", "application/json")

		return s.claudeDo(ctx, provider, token, req, s.chatClient(call.req.Stream || !call.generates))
	}

	resp, err := send(*token)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, false, err
	}

	return s.retryRefused(ctx, resp, token, forModel{}, false, send)
}

// mergeBetas joins comma-separated beta lists, each beta once, in order.
func mergeBetas(lists ...string) string {
	var out []string

	seen := map[string]bool{}

	for _, list := range lists {
		for beta := range strings.SplitSeq(list, ",") {
			beta = strings.TrimSpace(beta)
			if beta != "" && !seen[beta] {
				seen[beta] = true
				out = append(out, beta)
			}
		}
	}

	return strings.Join(out, ",")
}

// relayMessages copies Anthropic's event stream to the client line for line,
// and reads the usage on the way.
func (s *Server) relayMessages(
	w http.ResponseWriter, r *http.Request, asked int, resp *http.Response, record *Usage, wire *claude.Wire,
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

	// A scanner blocks in Read and takes no deadline, so a silent backend is
	// ended by closing its body, as in the other routes.
	idle := watchStreamIdle(resp.Body, s.idleTimeout)
	defer idle.timer.Stop()

	scanBuf := getSSEScannerBuf()
	defer putSSEScannerBuf(scanBuf)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(*scanBuf, maxEventBytes)

	var (
		usage                 claude.PassUsage
		completed, clientGone bool
		// stopped says the event passed on is message_stop, by its type.
		stopped bool
		// messageID is the upstream message id from message_start.
		messageID string
		// answered is when the event that completes the answer was passed on (issue #635).
		answered bool
		sent     int
		failure  string
	)

	for scanner.Scan() {
		idle.reset()

		line := scanner.Bytes()

		if payload, isData := bytes.CutPrefix(line, []byte("data:")); isData {
			noteStreamFailure(&failure, payload)
			notePolicyRefusal(record, payload)

			switch {
			case bytes.Contains(payload, []byte(`"message_start"`)), bytes.Contains(payload, []byte(`"message_delta"`)):
				usage.Note(payload)
				if id := messageIDOf(payload); id != "" {
					messageID = id
				}
			case bytes.Contains(payload, []byte(`"message_stop"`)):
				completed = true
				// The end is known by the event's type, not by words a text may hold (issue #1621).
				stopped = eventType(payload) == "message_stop"
			}
		}

		if _, err := w.Write(append(line, '\n')); err != nil {
			clientGone = true

			break
		}

		answered = completed
		sent += len(line)

		// An empty line ends an event; the first event passed on is the first chunk (issue #856).
		if len(line) == 0 {
			flush()
			record.firstChunk(s.svc.clock.Now())

			if stopped && failure == "" && delivered(w) {
				// The frame of message_stop reached the client whole (issue #1621).
				answerEnded(resp.Body)
				wire.Commit(messageID, resp.Header.Get("Request-Id"))
			}
		}
	}

	flush()

	switch {
	case answered:
		// The whole answer was passed on; a client that closes once it has read message_stop was answered
		// (issue #635).
		record.Outcome = OutcomeOK
	case failure != "":
		record.Outcome, record.Error = OutcomeTruncated, failure
	case clientGone || r.Context().Err() != nil:
		record.Outcome = OutcomeClientGone
	default:
		record.Outcome, record.Error = OutcomeTruncated, idle.endReason(scanner.Err(), "message_stop")
	}

	record.Tokens = messagesTokens(usage)
	record.Tokens.estimate(asked, sent)
	record.WebSearches = usage.WebSearches
}

// passMessagesAnswer copies an answer that is not a stream, and reads its usage.
func passMessagesAnswer(w http.ResponseWriter, asked int, resp *http.Response, record *Usage, wire *claude.Wire) {
	body := copyBody(w, resp, resp.Header.Get("Content-Type"), maxResponseBytes)

	if wire != nil {
		wire.Commit(messageIDOf(body), resp.Header.Get("Request-Id"))
	}

	var usage claude.PassUsage
	usage.Note(body)

	record.Outcome = OutcomeOK
	record.Tokens = messagesTokens(usage)
	record.Tokens.estimate(asked, len(body))
	record.WebSearches = usage.WebSearches
}

// messageIDOf reads a Messages answer's id.
func messageIDOf(data []byte) string {
	var answer struct {
		ID      string `json:"id"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}

	if json.Unmarshal(data, &answer) != nil {
		return ""
	}

	if answer.Message.ID != "" {
		return answer.Message.ID
	}

	return answer.ID
}

// messagesTokens counts as the chat route counts a Claude answer: the prompt
// is the input with what was read from and written to the cache.
func messagesTokens(u claude.PassUsage) Tokens {
	return Tokens{
		Prompt: u.Input + u.CacheRead + u.CacheCreation, Completion: u.Output, Cached: u.CacheRead,
		CacheWrite: u.CacheCreation, CacheWrite1h: u.CacheCreation1h,
	}
}

// passMessagesRefusal passes a refusal on with its status, Retry-After and
// body. A refusal the gateway made itself in OpenAI's shape (every account
// resting) is put in Anthropic's, and so is the body the client is told in
// place of the provider's (forClient); the provider's is returned.
func passMessagesRefusal(w http.ResponseWriter, resp *http.Response) []byte {
	if retry := resp.Header.Get("Retry-After"); retry != "" {
		w.Header().Set("Retry-After", retry)
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	shown, _ := forClient(resp, body)

	var shape struct {
		Type  string `json:"type"`
		Error *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}

	if json.Unmarshal(shown, &shape) == nil && shape.Type == "" && shape.Error != nil && shape.Error.Message != "" {
		writeAnthropicError(w, resp.StatusCode, shape.Error.Type, "", shape.Error.Message)

		return body
	}

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}

	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(shown) // The client went away; nothing is left to tell it.

	return body
}

// writeAnthropicError answers with an error in Anthropic's shape, which its
// clients read (CLIProxyAPI code_handlers.go). OpenAI's server_error is
// Anthropic's api_error; the other types have the same names.
func writeAnthropicError(w http.ResponseWriter, status int, kind, _, message string) {
	if kind == "" || kind == typeServer {
		kind = "api_error"
	}

	writeJSON(w, status, map[string]any{
		"type":  "error",
		"error": map[string]string{"type": kind, "message": message},
	})
}
