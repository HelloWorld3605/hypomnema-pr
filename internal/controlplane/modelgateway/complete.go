package modelgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
)

// Complete asks one of the gateway's chat models from inside the control plane (issue #721: a meeting's notes),
// as the gateway serves POST /v1/chat/completions to a client: the model's targets in order, the next one asked
// while a target gives no answer or a retriable one, the answer in OpenAI's chat format, and the call recorded on
// the key keyID names as a client's request is recorded on its key. body is a chat completion request without
// stream. An answer that is not a success is a *CompletionError.
func (s *Server) Complete(ctx context.Context, keyID string, body []byte) ([]byte, error) {
	return s.completeRequest(ctx, keyID, body, false)
}

// CompleteWithOptionalSchema is Complete with response_format sent only to targets known to support it.
// The caller includes its format instructions in the prompt for the other targets.
func (s *Server) CompleteWithOptionalSchema(ctx context.Context, keyID string, body []byte) ([]byte, error) {
	return s.completeRequest(ctx, keyID, body, true)
}

func (s *Server) completeRequest(ctx context.Context, keyID string, body []byte, optionalSchema bool) ([]byte, error) {
	started := s.svc.clock.Now()

	req, err := parseChatRequest(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if req.stream {
		return nil, fmt.Errorf("%w: an in-process completion is not streamed", ErrInvalid)
	}

	model, err := s.svc.GetModel(ctx, req.model)
	if errors.Is(err, ErrNotFound) || (err == nil && model.Capability != CapabilityChat) {
		return nil, fmt.Errorf("%w: the gateway does not serve a chat model named %q", ErrNotFound, req.model)
	}

	if err != nil {
		return nil, err
	}

	record := Usage{KeyID: keyID, Model: model.Name}
	ctx = withCaller(context.WithValue(ctx, servedKey{}, &served{}))

	call := chatCall{req: req, keyID: keyID, model: model.Name, optionalSchema: optionalSchema}
	answer, err := s.complete(ctx, call, model, &record)

	if sv, ok := ctx.Value(servedKey{}).(*served); ok {
		sv.fill(&record)
	}

	record.Duration = s.svc.clock.Now().Sub(started)

	if rerr := s.svc.recordUsage(context.WithoutCancel(ctx), record); rerr != nil {
		s.logger.ErrorContext(ctx, "recording gateway usage",
			slog.String("event", "modelgateway.usage_failed"), slog.String("error", rerr.Error()))
	}

	return answer, err
}

// Check the provider as well as the upstream model. A compatible wire or translator
// alone does not establish that a provider accepts a strict schema.
func (u upstream) supportsOptionalSchema() bool {
	return u.Kind == "claude_subscription" && claude.SupportsJSONSchema(u.Model)
}

func (r chatRequest) withoutResponseFormat() (chatRequest, error) {
	if _, ok := r.fields["response_format"]; !ok {
		return r, nil
	}

	fields := maps.Clone(r.fields)
	delete(fields, "response_format")

	raw, err := json.Marshal(fields)
	if err != nil {
		return chatRequest{}, fmt.Errorf("encoding the request without response_format: %w", err)
	}

	r.fields, r.raw = fields, raw

	return r, nil
}

// CompletionError is a chat answer that is not a success: the provider's status and message, or no provider
// reached (Status 0).
type CompletionError struct {
	Status  int
	Message string
}

func (e *CompletionError) Error() string {
	if e.Status == 0 {
		return e.Message
	}

	return "the model answered " + strconv.Itoa(e.Status) + ": " + e.Message
}

// complete is serveChat without a client to relay to. Once the caller has left, nothing more is tried, and the call
// is recorded as client_gone with the caller's context error, as serveChat records a client that left (issue #1620).
func (s *Server) complete(ctx context.Context, call chatCall, model Model, record *Usage) ([]byte, error) {
	var cooling modelCooling
	for i, target := range model.Targets {
		if i > 0 && ctx.Err() != nil {
			return nil, callerGone(ctx, record)
		}

		last := i == len(model.Targets)-1
		noteServed(ctx, "")
		record.Attempts, record.Provider, record.UpstreamModel = i+1, target.Provider, target.UpstreamModel
		record.Status = 0

		resp, err := s.send(ctx, call, target)
		if err != nil {
			if cooling.add(err) {
				// The code of a target whose accounts all rest is kept as a move's (issue #1335, row 6).
				if !last {
					record.movedOn(restCode(err))
				}

				continue
			}
			if ctx.Err() != nil {
				return nil, callerGone(ctx, record)
			}

			s.logger.WarnContext(ctx, "a gateway target gave no answer",
				slog.String("event", "modelgateway.target_failed"), slog.String("provider", target.Provider),
				slog.String("model", model.Name), slog.String("error", persistedUpstreamText(ctx, err.Error())))

			continue
		}

		record.Status = resp.StatusCode
		cooling.other = true

		// The code decides whether the next target is tried, and the record keeps it (issue #1335, rows 1 and 6).
		if code, moves := targetMovesOn(resp); moves && !last {
			record.movedOn(code)
			drain(resp)

			continue
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close()

		if err != nil {
			// A read the caller's leaving ended is not the provider's failure (issue #1620).
			if ctx.Err() != nil {
				return nil, callerGone(ctx, record)
			}

			record.Outcome = OutcomeTransportError

			return nil, &CompletionError{Message: "reading the model's answer: " + err.Error()}
		}

		if resp.StatusCode < http.StatusOK || resp.StatusCode > 299 {
			record.Outcome = OutcomeUpstreamError
			recordRefusal(ctx, record, body, len(call.req.raw))

			return nil, &CompletionError{Status: resp.StatusCode, Message: record.Error}
		}

		var answer struct {
			Usage json.RawMessage `json:"usage"`
		}

		if json.Unmarshal(body, &answer) == nil && record.Tokens.merge(answer.Usage) {
			noteTokened(ctx)
		}

		record.Tokens.estimate(len(call.req.raw), len(body))
		record.Outcome = OutcomeOK

		return body, nil
	}

	if resp := s.coolingResponse(ctx, "/v1/chat/completions", cooling, record, len(call.req.raw)); resp != nil {
		_ = resp.Body.Close()
		return nil, &CompletionError{Status: resp.StatusCode, Message: record.Error}
	}
	record.Outcome = OutcomeTransportError

	return nil, &CompletionError{Message: fmt.Sprintf("no provider of model %q could be reached", model.Name)}
}

// callerGone records a call of Complete whose caller left, as serveChat does (chat.go): client_gone, no provider
// error; it returns the caller's context error.
func callerGone(ctx context.Context, record *Usage) error {
	record.Outcome, record.Error = OutcomeClientGone, ""

	return ctx.Err()
}

// meetingsKeyName names the key a meeting's speech and notes are recorded on.
const meetingsKeyName = "meetings"

// MeetingsKey returns the id of the key the meetings' calls are recorded on (issue #721), as a Bot's are on its
// chat's key: the one named meetings that still works, made the first time with no secret kept, since nothing
// outside calls with it.
func (s *Service) MeetingsKey(ctx context.Context) (string, error) {
	return s.ownerKey(ctx, meetingsKeyName, EndpointAudio)
}

// LookAroundKey returns the id of the key a Bot's Look around asks its model on (issue #1811), made the first time
// as the meetings' is: the looks' cost is read apart from every chat's.
func (s *Service) LookAroundKey(ctx context.Context) (string, error) {
	return s.ownerKey(ctx, "look-around")
}

func (s *Service) VideosKey(ctx context.Context) (string, error) {
	return s.ownerKey(ctx, "videos", EndpointAudio)
}

// reachesAll says the key reaches every one of the endpoints.
func reachesAll(k Key, endpoints []Endpoint) bool {
	for _, e := range endpoints {
		if !k.Reaches(e) {
			return false
		}
	}

	return true
}

// ownerKey is the id of the key the control plane's own calls of a kind are recorded on: the one named prefix (or
// prefix-N) that still works, made the first time, reaching chat and the endpoints named, with no secret kept.
func (s *Service) ownerKey(ctx context.Context, prefix string, endpoints ...Endpoint) (string, error) {
	s.ownerKeyMu.Lock()
	defer s.ownerKeyMu.Unlock()

	keys, err := s.ListKeys(ctx)
	if err != nil {
		return "", err
	}

	taken := map[string]bool{}

	for _, k := range keys {
		taken[k.Name] = true

		if k.RevokedAt == nil && k.DispatchID == "" && k.ChatID == "" && reachesAll(k, endpoints) &&
			(k.Name == prefix || strings.HasPrefix(k.Name, prefix+"-")) {
			return k.ID, nil
		}
	}

	name := prefix
	for n := 2; taken[name]; n++ {
		name = prefix + "-" + strconv.Itoa(n)
	}

	k, _, err := s.addKey(ctx, name, []string{AllModels}, keyOwner{endpoints: endpoints})
	if err != nil {
		return "", err
	}

	return k.ID, nil
}
