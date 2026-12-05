package modelgateway

import (
	"bytes"
	"context"
	"fmt"
	"net/http"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

const anthropicCompatibleVersion = "2023-06-01"

// anthropicCompatible serves any provider speaking Anthropic's Messages API at <base URL>/messages
// (From: 9router-go CompatibleNodeWires, OmniRoute open-sse/executors/default.ts).
type anthropicCompatible struct{}

func (anthropicCompatible) declared() bool { return true }

func (anthropicCompatible) do(ctx context.Context, s *Server, call chatCall) (*http.Response, error) {
	u := call.upstream

	built, err := claude.BuildRequest(call.req.raw, claude.Options{Model: u.Model, Plain: true})
	if err != nil {
		//nolint:nilerr // A request that cannot be translated is the client's to fix: a 400, not a failover.
		return claudeRefusal(&claude.Failure{
			Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "invalid_request", Message: err.Error(),
		}, s.svc.clock.Now()), nil
	}

	targetURL := profilestore.CompatibleLaneURL(profilestore.ProviderAnthropicCompatible, "", u.BaseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(built.Body))
	if err != nil {
		return nil, fmt.Errorf("building the request to provider %q: %w", u.Provider, err)
	}

	setAnthropicCompatibleHeaders(req.Header, u, "text/event-stream")

	resp, err := doChatHTTP(s.compatibleClient, req)
	if err != nil {
		return nil, fmt.Errorf("calling provider %q: %w", u.Provider, err)
	}

	if resp.StatusCode != http.StatusOK {
		return resp, nil
	}

	now := s.svc.clock.Now()
	stream := claude.NewStream(s.svc.newID("chatcmpl"), now.Unix(), call.model, built.Names)

	return s.translated(ctx, call, resp, translation{
		event: stream.Event, finished: stream.Finished, completion: stream.Completion,
		failed: func() bool { return stream.Failed() != nil },
		refusal: func(_ bool) *http.Response {
			failure := stream.Failed()
			if failure == nil {
				failure = &claude.Failure{
					Status: http.StatusBadGateway, Type: typeServer, Code: "upstream_truncated",
					Message: fmt.Sprintf("provider %q ended its answer early", u.Provider),
				}
			}

			return claudeRefusal(failure, now)
		},
	})
}

// anthropicCompatibleMessages passes a /v1/messages request directly to an anthropic_compatible upstream
// without translating through OpenAI chat completions.
func (s *Server) anthropicCompatibleMessages(
	ctx context.Context, call messagesCall, u upstream,
) (*http.Response, error) {
	body, err := withModel(call.raw, u.Model, nil)
	if err != nil {
		return nil, &badMessagesError{err: err}
	}

	targetURL := profilestore.CompatibleLaneURL(profilestore.ProviderAnthropicCompatible, "", u.BaseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building the request to provider %q: %w", u.Provider, err)
	}

	accept := "application/json"
	if call.req.Stream {
		accept = "text/event-stream"
	}

	setAnthropicCompatibleHeaders(req.Header, u, accept)

	resp, err := doChatHTTP(s.compatibleChatClient(call.req.Stream), req)
	if err != nil {
		return nil, fmt.Errorf("calling provider %q: %w", u.Provider, err)
	}

	return resp, nil
}

// setAnthropicCompatibleHeaders applies Anthropic-compatible auth, version, content, and sanitized custom headers
// (From: OmniRoute open-sse/executors/default.ts buildHeaders).
func setAnthropicCompatibleHeaders(h http.Header, u upstream, accept string) {
	applySanitizedCustomHeaders(h, u.CustomHeaders)

	h.Set("Content-Type", "application/json")
	h.Set("Accept", accept)
	if h.Get("Anthropic-Version") == "" {
		h.Set("Anthropic-Version", anthropicCompatibleVersion)
	}

	if u.APIKey != "" {
		h.Set("X-Api-Key", u.APIKey)
		// Non-official Anthropic-compatible gateways frequently expect Bearer auth alongside x-api-key.
		if !profilestore.IsOfficialAnthropicBaseURL(u.BaseURL) {
			h.Set("Authorization", "Bearer "+u.APIKey)
		}
	}
}

// applySanitizedCustomHeaders applies user-defined custom headers after dropping gateway-owned/hop-by-hop headers
// and control characters (From: OmniRoute customHeaders.ts, 9router-go applyProviderOverrides).
func applySanitizedCustomHeaders(h http.Header, custom map[string]string) {
	for k, v := range profilestore.SanitizeCustomHeaders(custom) {
		h.Set(k, v)
	}
}
