package qoder

import (
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The context tier, ported from 9router-go qoder_context_tier.go in its default mode (auto) only: a model's
// model_config lists its windows in context_config (200K, 400K, 1M) while max_input_tokens is only the one the IDE
// has selected, so a long conversation is refused past it although the model takes more. The IDE lets its user pick a
// larger one; qodercli has no picker, so the smallest window that fits the prompt is chosen and written where the IDE
// writes it. The QODER_CONTEXT_TIER override (max, default, a named tier) is left out: nothing here sets it.

// tierHeadroom absorbs the estimate's error (qoderTierHeadroom).
const tierHeadroom = 0.15

// tier is one window a model offers.
type tier struct {
	tokens    int
	isDefault bool
}

// tiers are a model's windows, smallest first (qoderContextTiers).
func tiers(config map[string]any) []tier {
	var list []any

	for _, key := range []string{"context_config", "contextConfig"} {
		if raw, ok := config[key].([]any); ok {
			list = raw

			break
		}
	}

	byCount := map[int]tier{}

	for _, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}

		var count int

		for _, key := range []string{
			"tokenCount", "token_count", "max_input_tokens", "maxInputTokens", "contextLength", "context_length",
		} {
			if count = tierTokens(entry[key]); count > 0 {
				break
			}
		}

		if count == 0 {
			continue
		}

		isDefault := entry["isDefault"] == true || entry["is_default"] == true || entry["default"] == true
		byCount[count] = tier{tokens: count, isDefault: byCount[count].isDefault || isDefault}
	}

	out := make([]tier, 0, len(byCount))
	for _, t := range byCount {
		out = append(out, t)
	}

	slices.SortFunc(out, func(a, b tier) int { return a.tokens - b.tokens })

	return out
}

// tierTokens reads "200K", "1M", "204800" or 204800 (parseQoderTierTokenCount).
func tierTokens(v any) int {
	switch value := v.(type) {
	case float64:
		if value > 0 && !math.IsInf(value, 0) {
			return int(value)
		}
	case string:
		s := strings.ToUpper(strings.TrimSpace(value))
		if s == "" {
			return 0
		}

		scale := 1.0

		switch s[len(s)-1] {
		case 'K':
			s, scale = s[:len(s)-1], 1_000
		case 'M':
			s, scale = s[:len(s)-1], 1_000_000
		}

		n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err == nil && n > 0 && !math.IsInf(n*scale, 0) {
			return int(n * scale)
		}
	}

	return 0
}

// promptTokens estimates the prompt: a CJK character a token, four other characters a token
// (estimateQoderPromptTokens).
func promptTokens(system string, messages, tools []any) int {
	raw, err := json.Marshal(map[string]any{"system": system, "messages": messages, "tools": tools})
	if err != nil {
		return 0
	}

	cjk := 0

	for _, r := range string(raw) {
		if r >= 0x1100 && r <= 0x11ff || r >= 0x2e80 && r <= 0x9fff || r >= 0xac00 && r <= 0xd7af ||
			r >= 0xf900 && r <= 0xfaff || r >= 0xff00 && r <= 0xffef {
			cjk++
		}
	}

	return int(math.Ceil(float64(cjk) + float64(len(raw)-cjk)/4))
}

// contextTier is the window a request needs, ok false to leave the payload as it is: the model offers none, or its
// current one fits (resolveQoderContextTier, auto).
func contextTier(config map[string]any, system string, messages, tools []any) (int, bool) {
	offered := tiers(config)
	if len(offered) == 0 {
		return 0, false
	}

	current := tierTokens(config["max_input_tokens"])
	if current == 0 {
		current = tierTokens(config["maxInputTokens"])
	}

	if current == 0 {
		current = offered[0].tokens
		if i := slices.IndexFunc(offered, func(t tier) bool { return t.isDefault }); i >= 0 {
			current = offered[i].tokens
		}
	}

	need := int(math.Ceil(float64(promptTokens(system, messages, tools)) * (1 + tierHeadroom)))
	if need <= current {
		return 0, false
	}

	for _, t := range offered {
		if t.tokens >= need && t.tokens > current {
			return t.tokens, true
		}
	}

	largest := offered[len(offered)-1].tokens
	if largest <= current {
		return 0, false
	}

	return largest, true
}

// applyTier writes a window where the IDE writes it (applyQoderContextTier).
func applyTier(payload map[string]any, tokens int) {
	if params, ok := payload["parameters"].(map[string]any); ok {
		params["context_length"] = tokens
	}

	if chat, ok := payload["chat_context"].(map[string]any); ok {
		if extra, ok := chat["extra"].(map[string]any); ok {
			extra["ideModelConfigOverride"] = map[string]any{"max_input_tokens": tokens}
		}
	}

	if config, ok := payload["model_config"].(map[string]any); ok {
		config["max_input_tokens"] = tokens
	}
}
