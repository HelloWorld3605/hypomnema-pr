package modelgateway

import (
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

// usageEffort is the effort a usage row stores: the request's, else the level an Antigravity variant's name states.
func usageEffort(requested string, models ...string) string {
	if requested != "" {
		return requested
	}

	for _, m := range models {
		if _, effort, ok := prices.AntigravityVariant(m); ok && effort != "" {
			return effort
		}
	}

	return ""
}

// modelBaseEffort is a model's base name and effort for the usage by model (issue #2174): the recorded effort, else
// the level a variant's name states; the base is the variant's base, else the model itself.
func modelBaseEffort(model, recorded string) (base, effort string) {
	base = model
	if b, level, ok := prices.AntigravityVariant(model); ok {
		base = b
		if recorded == "" {
			recorded = level
		}
	}

	return base, recorded
}
