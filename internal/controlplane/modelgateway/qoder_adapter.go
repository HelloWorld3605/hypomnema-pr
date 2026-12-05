package modelgateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/qoder"
)

// Qoder (issue #1736): Qoder's models (Qwen, DeepSeek, GLM, Kimi, MiniMax, its own Sonus and Cantus), a built-in
// provider served as qoder/<model> under the Personal Access Tokens the owner pastes, each an account of runtime
// qoder. Qoder has no public chat API; this does what 9router-go's executor does (internal/proxy/executor/qoder.go
// ForwardQoder, ported in internal/controlplane/qoder):
//
//   - the PAT is exchanged for a job token, kept until it ends (qoder.Client.Credentials);
//   - the model's model_config comes from the account's own list, Sonus's and Cantus's from static rows when the list
//     leaves them out (ModelConfig);
//   - the chat request is rewritten into Qoder's payload, encoded and COSY-signed, a fresh signature each time
//     (BuildChat, ChatRequest), and Qoder's stream, every frame of which wraps an OpenAI chunk, is read back as
//     OpenAI's chunks, tool calls both ways (qoder.Stream);
//   - a refusal Qoder puts in a 200 envelope gets a real status (qoder.ReadRefusal): the 10605 queue is a 503 that
//     rests that model of the account for Qoder's wait, never the account (OmniRoute #18572, #3510; 9router-go: "the
//     timeout locks the model alone and never the connection"); a billing block a 429 that rests the account as a
//     used-up allowance (OmniRoute qoder_billing_block); a refused login is first taken for a job token that ended,
//     forgotten and exchanged once more (OmniRoute invalidateQoderJobToken), then rests the account as auth.
//
// 9router-go's queue wait, which holds a request up to ten minutes polling Qoder's queue status, is left out: the
// gateway moves the request on to the next account, target or Bot fallback instead (codeMovesOn). The provider is in
// no default role routing or fallback order (issue #1736): it is picked by hand.

const (
	// qoderKind is the provider kind (profilestore.ProviderQoder), and qoderRuntime its accounts' runtime.
	qoderKind    = "qoder"
	qoderRuntime = "qoder"
)

// qoderChat serves chat from Qoder.
type qoderChat struct{}

func (qoderChat) declared() bool { return false }

func (qoderChat) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	if s.accounts == nil {
		return nil, fmt.Errorf("%w: provider %q has no accounts to run under", ErrNoAccount, call.upstream.Provider)
	}

	model := call.upstream.Model

	attempt := func(token AccountToken) (*http.Response, error) {
		if resting := s.qoderModelResting(token, model); resting != nil {
			return resting, nil
		}

		return s.qoderAttempt(ctx, call, token, true)
	}

	resp, err := s.underModelAccounts(ctx, qoderRuntime, forModel{}, chatSession(call), nil, s.modelReset(model),
		attempt)
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", call.upstream.Provider, err)
	}

	return resp, nil
}

// qoderModelResting is the answer of an account whose model rests after Qoder queued it: a 429 Qoder is not asked
// for, so the request goes on to the next account, as openCodeModelResting answers; nil when it does not rest.
func (s *Server) qoderModelResting(token AccountToken, model string) *http.Response {
	now := s.svc.clock.Now()

	until := s.accountState.restsUntil(token.AccountID, model, now)
	if until.IsZero() {
		return nil
	}

	return openAIError(http.StatusTooManyRequests, "rate_limit_error", "model_resting",
		fmt.Sprintf("the Qoder account rests for model %s after Qoder queued it", model), until.Sub(now))
}

// qoderAttempt serves the chat under one account. retry says a refused login may still be a job token that ended:
// it is forgotten and the chat asked once more with a new one.
func (s *Server) qoderAttempt(ctx context.Context, call chatCall, token AccountToken, retry bool) (
	*http.Response, error,
) {
	model := call.upstream.Model

	creds, err := s.qoder.Credentials(ctx, token.AccessToken)
	if err != nil {
		return s.qoderUnusable(ctx, token, err, "exchanging the account's PAT", true)
	}

	key, config, err := s.qoder.ModelConfig(ctx, creds, model)

	var refused *qoder.RefusedError

	switch {
	case errors.Is(err, qoder.ErrUnknownModel):
		return openAIError(http.StatusNotFound, typeInvalidRequest, codeModelNotServed,
			fmt.Sprintf("the Qoder account's model list has no %q", model), 0), nil
	case errors.As(err, &refused) && retry:
		s.qoder.Forget(token.AccessToken)

		return s.qoderAttempt(ctx, call, token, false)
	case err != nil:
		return s.qoderUnusable(ctx, token, err, "reading the account's model list", false)
	}

	chat, err := s.qoder.BuildChat(ctx, call.req.raw, key, config, creds)
	if err != nil {
		return openAIError(http.StatusBadRequest, typeInvalidRequest, "invalid_request", err.Error(), 0), nil
	}

	for _, failed := range chat.UploadFailures {
		words := failed.Error()
		if creds.AuthToken != "" {
			words = strings.ReplaceAll(words, creds.AuthToken, "[token]")
		}

		// 9Router warns of each (attachments.js uploadImageData "image upload failed"): the image is sent inline or
		// as a stub, and a model may answer as if it saw none.
		s.logger.WarnContext(ctx, "an image's upload to Qoder failed; the chat goes on without it uploaded",
			slog.String("event", "modelgateway.qoder_image_upload_failed"),
			slog.String("account_id", token.AccountID), slog.String("model", model),
			slog.String("error", persistedUpstreamText(ctx, words)))
	}

	if report, ok := chat.ImageReport(); ok {
		uploads := strings.Join(report.Uploads, "; ")
		if creds.AuthToken != "" {
			uploads = strings.ReplaceAll(uploads, creds.AuthToken, "[token]")
		}

		// What the chat sent of its images, for a live check (issue #1752): whether each was uploaded and where to,
		// the user turn's blocks, the payload's image URL fields and model_config's source. No byte of an image, no
		// URL's path, no token.
		s.logger.DebugContext(ctx, "a Qoder chat with an image",
			slog.String("event", "modelgateway.qoder_image_request"),
			slog.String("account_id", token.AccountID), slog.String("model", model),
			slog.String("uploads", uploads), slog.String("content", report.Content),
			slog.String("image_urls", report.ImageURLs),
			slog.String("chat_context_image_urls", report.ContextImageURLs),
			slog.String("model_config_source", report.ModelConfigSource))
	}

	req, err := s.qoder.ChatRequest(ctx, creds, chat)
	if err != nil {
		return nil, fmt.Errorf("building the request to Qoder: %w", err)
	}

	// Qoder only streams, whatever the client asked (qoder_request.go "stream": true).
	resp, err := doChatHTTP(s.chatClient(true), req)
	if err != nil {
		return nil, fmt.Errorf("calling Qoder: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return s.qoderHTTPRefused(ctx, token, model, resp), nil
	}

	stream := qoder.NewStream(call.model)
	again := false

	answer, err := s.translated(ctx, call, resp, translation{
		event: stream.Event, finished: stream.Finished, failed: stream.Failed, completion: stream.Completion,
		opened: func() { s.accountState.served(token.AccountID) },
		refusal: func(rest bool) *http.Response {
			refusal := stream.Refusal()
			if refusal == nil {
				refusal = &qoder.Refusal{
					Status: http.StatusBadGateway, Type: typeServer, Code: "upstream_truncated",
					Message: "Qoder ended its answer early",
				}
			}

			if rest && retry && qoderLoginRefused(*refusal) {
				// Asked again with a new job token before anything rests (OmniRoute invalidateQoderJobToken).
				again = true
			} else if rest {
				s.qoderCool(ctx, token, model, *refusal)
			}

			return qoderRefusal(*refusal)
		},
	})

	if again && err == nil && answer != nil && answer.StatusCode != http.StatusOK {
		drain(answer)
		s.qoder.Forget(token.AccessToken)

		return s.qoderAttempt(ctx, call, token, false)
	}

	return answer, err
}

// qoderLoginRefused says Qoder refused the account's login, not the request: a 401 or 403 that is neither the queue
// nor a billing block.
func qoderLoginRefused(r qoder.Refusal) bool {
	return (r.Status == http.StatusUnauthorized || r.Status == http.StatusForbidden) && !r.Busy &&
		r.Code != qoder.CodeBilling
}

// qoderRefusal is the answer a refusal is given as.
func qoderRefusal(r qoder.Refusal) *http.Response {
	resp := &http.Response{
		StatusCode: r.Status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(r.Body())),
	}

	if r.RetryAfter > 0 {
		resp.Header.Set("Retry-After", strconv.Itoa(int(r.RetryAfter.Seconds())))
	}

	return resp
}

// qoderCool does what a refusal calls for: a queued model rests on that account for Qoder's wait, the account
// serving its other models meanwhile (accountState.rest, issue #1147, as OmniRoute keeps Qoder's throttle
// per model, #18572); a billing block rests the account as a used-up allowance, an hour when Qoder names no end
// (quotaCooldown); anything else rests it as any provider's refusal does (classifyFailure, cool).
func (s *Server) qoderCool(ctx context.Context, token AccountToken, model string, r qoder.Refusal) {
	switch {
	case r.Busy:
		until := s.svc.clock.Now().Add(r.RetryAfter)
		s.accountState.rest(token.AccountID, model, until, CoolingOverloaded, persistedUpstreamText(ctx, r.Message))
		s.logger.WarnContext(ctx, "a Qoder model rests on an account while Qoder queues it",
			slog.String("event", "modelgateway.model_rests"), slog.String("account_id", token.AccountID),
			slog.String("model", model), slog.Time("until", until), slog.String("code", string(CoolingOverloaded)))
	case r.Code == qoder.CodeBilling:
		s.cool(ctx, qoderRuntime, token, r.Status, true, time.Time{}, CoolingUsageLimit, r.Message)
	default:
		body := r.Body()
		s.cool(ctx, qoderRuntime, token, r.Status, false, time.Time{},
			classifyFailure(r.Status, providerCodes(body), string(body)), r.Message)
	}
}

// qoderUnusable answers an account whose PAT could not be exchanged or whose list could not be read: a refusal rests
// the account as auth, and a PAT Qoder refuses at the exchange (pat) is marked refused, as a refused key is
// (openCodePost); another failure is Qoder's, a 502 that rests the account briefly. A caller that left rests nothing.
func (s *Server) qoderUnusable(ctx context.Context, token AccountToken, err error, doing string, pat bool) (
	*http.Response, error,
) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var refused *qoder.RefusedError
	if errors.As(err, &refused) {
		if pat {
			s.markTokenRefused(ctx, token)
		}

		s.cool(ctx, qoderRuntime, token, http.StatusUnauthorized, false, time.Time{}, CoolingAuth, refused.Message)

		return openAIError(http.StatusUnauthorized, "authentication_error", "invalid_api_key",
			fmt.Sprintf("Qoder refused the account's PAT (%d) %s", refused.Status, doing), 0), nil
	}

	message := fmt.Sprintf("%s: %v", doing, err)
	s.cool(ctx, qoderRuntime, token, http.StatusBadGateway, false, time.Time{}, CoolingOverloaded, message)

	return openAIError(http.StatusBadGateway, typeServer, "upstream_error", "Qoder: "+message, 0), nil
}

// qoderHTTPRefused passes on a chat Qoder refused with an HTTP status rather than an envelope, its words as an
// OpenAI error, and rests the account as the refusal calls for.
func (s *Server) qoderHTTPRefused(
	ctx context.Context, token AccountToken, model string, resp *http.Response,
) *http.Response {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	_ = resp.Body.Close()

	refusal := qoder.ReadRefusal(resp.StatusCode, string(body))
	s.qoderCool(ctx, token, model, refusal)

	return qoderRefusal(refusal)
}
