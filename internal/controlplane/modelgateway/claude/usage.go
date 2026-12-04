package claude

import "encoding/json"

// PassUsage counts the tokens of a Messages answer passed on as it came.
// CacheCreation1h is the part of CacheCreation written for an hour
// (usage.cache_creation.ephemeral_1h_input_tokens; issue #448); WebSearches
// are the model's own web searches (usage.server_tool_use.web_search_requests;
// issue #723).
type PassUsage struct {
	Input, Output, CacheRead, CacheCreation, CacheCreation1h, WebSearches int64
}

// Note reads the usage an event, or a whole answer, carries: message_start
// has it under message, message_delta and an answer that is not a stream at
// the top (9router usageTracking.js). A later count replaces an earlier one.
func (u *PassUsage) Note(data []byte) {
	var event struct {
		Message struct {
			Usage *rawUsage `json:"usage"`
		} `json:"message"`
		Usage *rawUsage `json:"usage"`
	}

	if json.Unmarshal(data, &event) != nil {
		return
	}

	for _, got := range []*rawUsage{event.Message.Usage, event.Usage} {
		if got == nil {
			continue
		}

		if got.InputTokens > 0 {
			u.Input = got.InputTokens
		}

		if got.OutputTokens > 0 {
			u.Output = got.OutputTokens
		}

		if got.CacheReadInput > 0 {
			u.CacheRead = got.CacheReadInput
		}

		if got.CacheCreationInput > 0 {
			u.CacheCreation = got.CacheCreationInput
		}

		if got.CacheCreation.Ephemeral1hInput > 0 {
			u.CacheCreation1h = got.CacheCreation.Ephemeral1hInput
		}

		if got.ServerToolUse.WebSearchRequests > 0 {
			u.WebSearches = got.ServerToolUse.WebSearchRequests
		}
	}
}
