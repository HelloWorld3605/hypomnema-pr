package opencodefree

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"
)

// Body is a caller's chat completions request brought up to what OpenCode's free tier answers, and the names of the
// CLI tools it declares that the caller did not (decision 3 of issue #1706, from OmniRoute
// opencodeFreeTierContract.ts applyCanonicalRelayContract): messages[0] is the CLI's build-agent system prompt, the
// caller's own messages, its system messages included, after it; the caller's tools keep their shape and place, and
// every CLI tool the caller did not declare by name follows them; the answer is a stream, with its usage. The model is
// named as upstream knows it. The upstream answers 429 to anything shorter (OmniRoute, measured 2026-11-05; issue
// #1706's live check of 2026-12-02).
func Body(raw []byte, model string, now time.Time) (body []byte, injected []string, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, nil, errors.New("the body is not a JSON object")
	}

	var messages []json.RawMessage
	if err := json.Unmarshal(fields["messages"], &messages); err != nil || messages == nil {
		return nil, nil, errors.New("messages is a list")
	}

	var tools []json.RawMessage
	if raw, ok := fields["tools"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, nil, errors.New("tools is a list")
		}
	}

	prompt := Prompt(model, now)
	if !startsWithPrompt(messages, prompt) {
		system, err := json.Marshal(map[string]string{"role": "system", "content": prompt})
		if err != nil {
			return nil, nil, fmt.Errorf("encoding the system prompt: %w", err)
		}

		messages = append([]json.RawMessage{system}, messages...)
	}

	declared := map[string]bool{}
	for _, tool := range tools {
		if name := toolName(tool); name != "" {
			declared[name] = true
		}
	}

	for _, tool := range cliTools {
		if !declared[tool.name] {
			tools = append(tools, tool.raw)
			injected = append(injected, tool.name)
		}
	}

	out := maps.Clone(fields)
	set := map[string]any{
		"model": model, "messages": messages, "tools": tools, "stream": true,
	}

	for key, value := range set {
		if out[key], err = json.Marshal(value); err != nil {
			return nil, nil, fmt.Errorf("encoding %s: %w", key, err)
		}
	}

	options := map[string]json.RawMessage{}
	if v, ok := fields["stream_options"]; ok && string(v) != "null" {
		if err := json.Unmarshal(v, &options); err != nil {
			return nil, nil, errors.New("stream_options is an object")
		}
	}

	// The CLI's own SDK asks for the usage of a stream (@ai-sdk/openai-compatible includeUsage), as the gateway
	// asks of every stream it meters (chatRequest.forUpstream).
	options["include_usage"] = json.RawMessage("true")
	if out["stream_options"], err = json.Marshal(options); err != nil {
		return nil, nil, fmt.Errorf("encoding stream_options: %w", err)
	}

	if body, err = json.Marshal(out); err != nil {
		return nil, nil, fmt.Errorf("encoding the request: %w", err)
	}

	return body, injected, nil
}

// startsWithPrompt says messages[0] is already the CLI's system prompt, so it is not sent twice (OmniRoute's
// `already`).
func startsWithPrompt(messages []json.RawMessage, prompt string) bool {
	if len(messages) == 0 {
		return false
	}

	var first struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}

	if json.Unmarshal(messages[0], &first) != nil || first.Role != "system" {
		return false
	}

	var content string

	return json.Unmarshal(first.Content, &content) == nil && content == prompt
}

// toolName is a declared tool's name: chat's function.name, or a flat name (OmniRoute clientToolOf).
func toolName(raw json.RawMessage) string {
	var tool struct {
		Name     string `json:"name"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}

	if json.Unmarshal(raw, &tool) != nil {
		return ""
	}

	if tool.Name != "" {
		return tool.Name
	}

	return tool.Function.Name
}
