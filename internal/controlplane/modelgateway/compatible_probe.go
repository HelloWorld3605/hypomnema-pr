package modelgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

const (
	probeTimeout       = 15 * time.Second
	maxProbeRespBytes  = 2 << 20
	maxProbeErrorBytes = 4096
)

// ValidateProviderRequest describes a compatible provider connection probe (POST /providers/validate).
type ValidateProviderRequest struct {
	Kind          string
	BaseURL       string
	APIType       string
	APIKey        string
	APIKeyRef     string
	TestModel     string
	CustomHeaders map[string]string
}

// ValidateProviderResult is returned by ValidateCompatibleProvider (From: 9router-go provider_nodes_validate.go).
type ValidateProviderResult struct {
	Valid       bool
	Error       string
	Method      string
	ModelsCount int
}

// WithAllowPrivateProviders permits localhost/private/LAN provider URLs during validation and model discovery
// (cloud metadata IPs remain blocked). Intended for local/dev environments and tests.
func (s *Service) WithAllowPrivateProviders(allow bool) *Service {
	s.allowPrivateProviders = allow

	return s
}

func (s *Service) privateProvidersAllowed() bool {
	if s.allowPrivateProviders {
		return true
	}

	for _, env := range []string{"HYPOMNEMA_ALLOW_PRIVATE_PROVIDERS", "ALLOW_PRIVATE_NETWORKING"} {
		v := strings.TrimSpace(strings.ToLower(os.Getenv(env)))
		if v == "1" || v == "true" || v == "yes" {
			return true
		}
	}

	return false
}

// ValidateCompatibleProvider tests connectivity and credentials for an openai_compatible or anthropic_compatible
// provider (From: 9router-go provider_nodes_validate.go, OmniRoute api/provider-nodes/validate/route.ts).
func (s *Service) ValidateCompatibleProvider(
	ctx context.Context, req ValidateProviderRequest,
) ValidateProviderResult {
	kind := strings.TrimSpace(req.Kind)
	if kind != profilestore.ProviderOpenAICompatible && kind != profilestore.ProviderAnthropicCompatible {
		return ValidateProviderResult{
			Valid: false,
			Error: "kind must be openai_compatible or anthropic_compatible",
		}
	}

	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		return ValidateProviderResult{Valid: false, Error: "base_url is required"}
	}

	allowPrivate := s.privateProvidersAllowed()
	if err := profilestore.ValidateProviderURLWithLookup(ctx, baseURL, allowPrivate, nil); err != nil {
		return ValidateProviderResult{Valid: false, Error: err.Error()}
	}

	if len(req.CustomHeaders) > 0 {
		if err := profilestore.ValidateCustomHeaders(req.CustomHeaders); err != nil {
			return ValidateProviderResult{Valid: false, Error: err.Error()}
		}
	}

	apiKey := strings.TrimSpace(req.APIKey)
	if apiKey == "" && strings.TrimSpace(req.APIKeyRef) != "" {
		if s.secrets == nil {
			return ValidateProviderResult{Valid: false, Error: "secret lookup is unavailable"}
		}

		resolved, err := s.secrets(ctx, strings.TrimSpace(req.APIKeyRef))
		if err != nil {
			return ValidateProviderResult{
				Valid: false,
				Error: fmt.Sprintf("could not read api_key_ref %q: %v", req.APIKeyRef, err),
			}
		}

		apiKey = strings.TrimSpace(resolved)
	}

	client := s.newCompatibleProbeClient()
	defer client.CloseIdleConnections()

	if kind == profilestore.ProviderAnthropicCompatible {
		return validateAnthropicCompatible(ctx, client, baseURL, apiKey, strings.TrimSpace(req.TestModel), req.CustomHeaders)
	}

	return validateOpenAICompatible(
		ctx, client, baseURL, strings.TrimSpace(req.APIType), apiKey, strings.TrimSpace(req.TestModel), req.CustomHeaders,
	)
}

func validateOpenAICompatible(
	ctx context.Context,
	client *http.Client,
	baseURL, apiType, apiKey, testModel string,
	customHeaders map[string]string,
) ValidateProviderResult {
	modelsURL := profilestore.CompatibleModelsURL(profilestore.ProviderOpenAICompatible, baseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return ValidateProviderResult{Valid: false, Error: friendlyProbeError(err), Method: "models"}
	}

	applySanitizedCustomHeaders(req.Header, customHeaders)
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return ValidateProviderResult{Valid: false, Error: friendlyProbeError(err), Method: "models"}
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeRespBytes))
	_ = resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ValidateProviderResult{
			Valid:  false,
			Error:  friendlyStatusError(resp.StatusCode, body),
			Method: "models",
		}
	}

	var listedModels []string
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		listedModels = extractModelIDs(body)
	}

	probeModel := testModel
	if probeModel == "" && len(listedModels) > 0 {
		probeModel = listedModels[0]
	}

	// Run a minimal inference probe when a model is available to prevent false positives on public /models
	// endpoints (From: 9router-go provider_nodes_validate.go:111-173).
	if probeModel != "" {
		laneURL := profilestore.CompatibleLaneURL(profilestore.ProviderOpenAICompatible, apiType, baseURL)
		method := "chat_completions"
		var payload map[string]any

		if apiType == profilestore.APITypeResponses {
			method = "responses"
			payload = map[string]any{
				"model":             probeModel,
				"input":             "ping",
				"max_output_tokens": 1,
			}
		} else {
			payload = map[string]any{
				"model":      probeModel,
				"messages":   []map[string]string{{"role": "user", "content": "ping"}},
				"max_tokens": 1,
			}
		}

		encoded, err := json.Marshal(payload)
		if err != nil {
			return ValidateProviderResult{
				Valid: false, Error: friendlyProbeError(err), Method: method, ModelsCount: len(listedModels),
			}
		}

		infReq, err := http.NewRequestWithContext(ctx, http.MethodPost, laneURL, bytes.NewReader(encoded))
		if err != nil {
			return ValidateProviderResult{
				Valid: false, Error: friendlyProbeError(err), Method: method, ModelsCount: len(listedModels),
			}
		}

		applySanitizedCustomHeaders(infReq.Header, customHeaders)
		infReq.Header.Set("Content-Type", "application/json")
		infReq.Header.Set("Accept", "application/json")
		if apiKey != "" {
			infReq.Header.Set("Authorization", "Bearer "+apiKey)
		}

		infResp, err := client.Do(infReq)
		if err != nil {
			return ValidateProviderResult{
				Valid: false, Error: friendlyProbeError(err), Method: method, ModelsCount: len(listedModels),
			}
		}

		infBody, _ := io.ReadAll(io.LimitReader(infResp.Body, maxProbeErrorBytes))
		_ = infResp.Body.Close()

		if infResp.StatusCode >= http.StatusOK && infResp.StatusCode < http.StatusMultipleChoices {
			return ValidateProviderResult{Valid: true, Method: method, ModelsCount: len(listedModels)}
		}

		return ValidateProviderResult{
			Valid:       false,
			Error:       friendlyStatusError(infResp.StatusCode, infBody),
			Method:      method,
			ModelsCount: len(listedModels),
		}
	}

	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return ValidateProviderResult{Valid: true, Method: "models", ModelsCount: len(listedModels)}
	}

	return ValidateProviderResult{
		Valid:  false,
		Error:  friendlyStatusError(resp.StatusCode, body),
		Method: "models",
	}
}

func validateAnthropicCompatible(
	ctx context.Context,
	client *http.Client,
	baseURL, apiKey, testModel string,
	customHeaders map[string]string,
) ValidateProviderResult {
	modelsURL := profilestore.CompatibleModelsURL(profilestore.ProviderAnthropicCompatible, baseURL)
	u := upstream{BaseURL: baseURL, APIKey: apiKey, CustomHeaders: customHeaders}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return ValidateProviderResult{Valid: false, Error: friendlyProbeError(err), Method: "models"}
	}

	setAnthropicCompatibleHeaders(req.Header, u, "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return ValidateProviderResult{Valid: false, Error: friendlyProbeError(err), Method: "models"}
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeRespBytes))
	_ = resp.Body.Close()

	// Short-circuit auth failures immediately (From: OmniRoute validate/route.ts).
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ValidateProviderResult{
			Valid:  false,
			Error:  friendlyStatusError(resp.StatusCode, body),
			Method: "models",
		}
	}

	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		listed := extractModelIDs(body)

		return ValidateProviderResult{Valid: true, Method: "models", ModelsCount: len(listed)}
	}

	// Fallback to /messages probe when /models is not supported and a test model was provided.
	if testModel != "" {
		laneURL := profilestore.CompatibleLaneURL(profilestore.ProviderAnthropicCompatible, "", baseURL)
		payload, err := json.Marshal(map[string]any{
			"model":      testModel,
			"max_tokens": 1,
			"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		})
		if err != nil {
			return ValidateProviderResult{Valid: false, Error: friendlyProbeError(err), Method: "messages"}
		}

		msgReq, err := http.NewRequestWithContext(ctx, http.MethodPost, laneURL, bytes.NewReader(payload))
		if err != nil {
			return ValidateProviderResult{Valid: false, Error: friendlyProbeError(err), Method: "messages"}
		}

		setAnthropicCompatibleHeaders(msgReq.Header, u, "application/json")

		msgResp, err := client.Do(msgReq)
		if err != nil {
			return ValidateProviderResult{Valid: false, Error: friendlyProbeError(err), Method: "messages"}
		}

		msgBody, _ := io.ReadAll(io.LimitReader(msgResp.Body, maxProbeErrorBytes))
		_ = msgResp.Body.Close()

		if msgResp.StatusCode >= http.StatusOK && msgResp.StatusCode < http.StatusMultipleChoices {
			return ValidateProviderResult{Valid: true, Method: "messages"}
		}

		return ValidateProviderResult{
			Valid:  false,
			Error:  friendlyStatusError(msgResp.StatusCode, msgBody),
			Method: "messages",
		}
	}

	return ValidateProviderResult{
		Valid:  false,
		Error:  friendlyStatusError(resp.StatusCode, body),
		Method: "models",
	}
}

// DiscoverCompatibleModels fetches upstream /models for a saved compatible provider and returns normalized,
// deduplicated, sorted model IDs.
func (s *Service) DiscoverCompatibleModels(ctx context.Context, providerName string) ([]string, error) {
	p, err := s.providers(ctx, providerName)
	if err != nil {
		return nil, err
	}

	switch p.Kind {
	case profilestore.ProviderOpenAICompatible, profilestore.ProviderAnthropicCompatible, profilestore.ProviderAnthropic:
	default:
		return nil, fmt.Errorf("%w: provider %q of kind %s does not support model discovery",
			ErrInvalid, p.Name, p.Kind)
	}

	baseURL := strings.TrimSpace(p.BaseURL)
	if baseURL == "" {
		if p.Kind == profilestore.ProviderAnthropic {
			baseURL = "https://api.anthropic.com/v1"
		} else {
			return nil, fmt.Errorf("%w: provider %q has no base_url", ErrInvalid, p.Name)
		}
	}

	if err := profilestore.ValidateProviderURLWithLookup(ctx, baseURL, s.privateProvidersAllowed(), nil); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	var apiKey string
	if p.APIKeyRef != "" && s.secrets != nil {
		key, err := s.secrets(ctx, p.APIKeyRef)
		if err != nil {
			return nil, fmt.Errorf("reading the key of provider %q: %w", p.Name, err)
		}

		apiKey = strings.TrimSpace(key)
	}

	modelsURL := profilestore.CompatibleModelsURL(p.Kind, baseURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("building discovery request: %w", err)
	}

	if p.Kind == profilestore.ProviderAnthropicCompatible || p.Kind == profilestore.ProviderAnthropic {
		setAnthropicCompatibleHeaders(req.Header, upstream{
			BaseURL: baseURL, APIKey: apiKey, CustomHeaders: p.CustomHeaders,
		}, "application/json")
	} else {
		applySanitizedCustomHeaders(req.Header, p.CustomHeaders)
		req.Header.Set("Accept", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
	}

	client := s.newCompatibleProbeClient()
	defer client.CloseIdleConnections()

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, friendlyProbeError(err))
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeRespBytes))
	_ = resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, friendlyStatusError(resp.StatusCode, body))
	}

	models := extractModelIDs(body)
	slices.Sort(models)

	return models, nil
}

// extractModelIDs parses OpenAI/Anthropic /models JSON shapes: {"data":[{"id":"..."}]} or {"models":[{"id":"..."}]}.
func extractModelIDs(body []byte) []string {
	var envelope struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"data"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}

	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil
	}

	seen := map[string]bool{}
	out := make([]string, 0, len(envelope.Data)+len(envelope.Models))

	add := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			return
		}

		seen[id] = true
		out = append(out, id)
	}

	for _, item := range envelope.Data {
		if item.ID != "" {
			add(item.ID)
		} else {
			add(item.Name)
		}
	}

	for _, item := range envelope.Models {
		if item.ID != "" {
			add(item.ID)
		} else {
			add(item.Name)
		}
	}

	return out
}

func friendlyStatusError(status int, body []byte) string {
	detail := extractUpstreamErrorMessage(body)

	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		if detail != "" {
			return fmt.Sprintf("API key unauthorized (HTTP %d): %s", status, detail)
		}

		return fmt.Sprintf("API key unauthorized (HTTP %d)", status)
	case http.StatusNotFound:
		if detail != "" {
			return fmt.Sprintf("Endpoint or model not found (HTTP 404): %s", detail)
		}

		return "Endpoint or model not found (HTTP 404)"
	case http.StatusTooManyRequests:
		if detail != "" {
			return fmt.Sprintf("Rate limited by provider (HTTP 429): %s", detail)
		}

		return "Rate limited by provider (HTTP 429)"
	default:
		if detail != "" {
			return fmt.Sprintf("Provider returned HTTP %d: %s", status, detail)
		}

		return fmt.Sprintf("Provider returned HTTP %d", status)
	}
}

func extractUpstreamErrorMessage(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}

	if json.Unmarshal(body, &parsed) == nil {
		if msg := strings.TrimSpace(parsed.Error.Message); msg != "" {
			return msg
		}

		if msg := strings.TrimSpace(parsed.Message); msg != "" {
			return msg
		}
	}

	return ""
}

func friendlyProbeError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "Connection timed out while reaching provider"
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return fmt.Sprintf("Could not resolve host %q", dnsErr.Name)
	}

	var tlsErr *tls.CertificateVerificationError
	if errors.As(err, &tlsErr) {
		return fmt.Sprintf("TLS certificate verification failed: %v", tlsErr.Err)
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "Connection timed out while reaching provider"
	}

	if strings.Contains(strings.ToLower(err.Error()), "connection refused") {
		return "Connection refused by provider host"
	}

	return err.Error()
}
