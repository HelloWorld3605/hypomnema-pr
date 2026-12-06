package modelgateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
)

// requestEffort is the reasoning effort a request body asks for (issue #2174), lower case: reasoning_effort on
// /v1/chat/completions, reasoning.effort on /v1/responses and output_config.effort on /v1/messages. It is "" when the
// body gives none, which the usage row stores as NULL.
func requestEffort(raw []byte) string {
	var body struct {
		ReasoningEffort string `json:"reasoning_effort"`
		Reasoning       struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
		OutputConfig struct {
			Effort string `json:"effort"`
		} `json:"output_config"`
	}

	// A body whose shape differs (a string where an object is expected) gives no effort rather than an error: the
	// request is parsed for its own route elsewhere.
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}

	for _, v := range []string{body.ReasoningEffort, body.Reasoning.Effort, body.OutputConfig.Effort} {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			return v
		}
	}

	return ""
}

func nullableText(v string) sql.NullString { return sql.NullString{String: v, Valid: v != ""} }

// usageEffort is the effort a usage row stores (issue #2174): for a known Antigravity variant, the level its name
// states wins over any request body field; otherwise the request's effort.
func usageEffort(kind, requested string, models ...string) string {
	for _, m := range models {
		if _, effort, ok := prices.AntigravityVariant(kind, m); ok && effort != "" {
			return effort
		}
	}

	return requested
}

// modelBaseEffort is a model's base name and effort for the usage by model (issue #2174): an Antigravity variant
// takes its base and level from its name (with any provider/ prefix stripped); any other model keeps itself and its
// recorded effort.
func modelBaseEffort(kind, model, recorded string) (base, effort string) {
	if b, level, ok := prices.AntigravityVariant(kind, model); ok {
		return b, level
	}

	return model, recorded
}

const (
	// defaultAntigravityProvider is the seeded Antigravity subscription provider name (migration 00027,
	// internal/controlplane/workerusage.go). When the provider is no longer in the store, historical usage rows under
	// this name still resolve as antigravity_subscription so variants keep their base and effort.
	defaultAntigravityProvider = "antigravity-subscription"
	antigravityKind            = "antigravity_subscription"
)

// providerKindFor returns the provider's kind for a usage row, falling back to the provider/ prefix of model when
// provider is empty (e.g. a request that failed before selecting a target), and to antigravity_subscription when the
// seeded antigravity-subscription provider has been deleted from the store.
func (s *Service) providerKindFor(ctx context.Context, cache map[string]string, provider, model string) string {
	if provider == "" {
		if p, _, ok := strings.Cut(model, "/"); ok {
			provider = p
		}
	}

	if provider == "" {
		return ""
	}

	if cache != nil {
		if kind, ok := cache[provider]; ok {
			return kind
		}
	}

	kind := ""
	if s.providers != nil {
		if p, err := s.providers(ctx, provider); err == nil {
			kind = p.Kind
		}
	}

	if kind == "" && provider == defaultAntigravityProvider {
		kind = antigravityKind
	}

	if cache != nil {
		cache[provider] = kind
	}

	return kind
}
