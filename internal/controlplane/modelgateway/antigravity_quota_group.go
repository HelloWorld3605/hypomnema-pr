package modelgateway

import (
	"regexp"
	"strings"
)

// agyQuotaGroup is an Antigravity shared quota bucket (From: Orca f696224dc28,
// src/main/antigravity/agy-quota-group.ts:13-28): Gemini/Gemma/tab models share
// one bucket, third-party (Claude/GPT/o1/o3/o4) models share another, and an
// unknown model cools or checks all groups.
type agyQuotaGroup string

const (
	agyGroupGemini agyQuotaGroup = "gemini"
	agyGroup3P     agyQuotaGroup = "3p"
	agyGroupAll    agyQuotaGroup = "all"
)

var (
	agyGeminiModelPattern = regexp.MustCompile(`(?i)^(?:google/)?(?:gemini|gemma)-|^tab_`)
	agy3PModelPattern     = regexp.MustCompile(`(?i)^(?:anthropic/|openai/)?(?:claude-|gpt-|o[134](?:-|$))`)
)

// antigravityQuotaGroup maps an Antigravity model id to its shared quota group;
// unknown or empty models map to agyGroupAll (From: Orca agy-quota-group.ts:16-28).
func antigravityQuotaGroup(model string) agyQuotaGroup {
	id := strings.TrimSpace(model)
	if id == "" {
		return agyGroupAll
	}

	if agyGeminiModelPattern.MatchString(id) {
		return agyGroupGemini
	}

	if agy3PModelPattern.MatchString(id) {
		return agyGroup3P
	}

	return agyGroupAll
}

func agyCooldownKey(account string, group agyQuotaGroup) string {
	return account + "\x00" + string(group)
}
