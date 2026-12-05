package agy

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Ported from 9router-go's internal/acp/agy/translate.go and the tool helpers of internal/acp/agy/mcp_bridge.go and
// internal/proxy/executor/agy_acp.go (MIT).

// ChatRequest is what an agy turn reads of an OpenAI chat completions body.
type ChatRequest struct {
	Model    string          `json:"model"`
	Messages []ChatMessage   `json:"messages"`
	Tools    json.RawMessage `json:"tools,omitempty"`
}

// gatewayPreamble is put before every folded prompt. agy 1.5.x sometimes answers a turn with only a "checking model
// and configuration in the background" line and nothing after it; the preamble asks for the answer in the same
// turn. It is the gateway's instruction, not a user message (9router-go).
const gatewayPreamble = `[Hypomnema gateway instruction]
Answer the request below directly and completely in THIS turn. Do not reply
with a status note such as "checking model and configuration in the
background" and do not defer the answer to a later message. Any progress
notice must be followed in the same turn by the actual answer, or by a tool
call whose result you will use to produce the answer. If you cannot answer,
end the turn with a short error explanation.
`

// ChatMessage is one message of the chat body.
type ChatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

// messageText is a message's text: a string, or the text blocks of an array. Other blocks are left out: the turn
// is text only.
func messageText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}

	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}

	if json.Unmarshal(raw, &blocks) == nil {
		var out strings.Builder

		for _, b := range blocks {
			if b.Type == "text" {
				out.WriteString(b.Text)
			}
		}

		return out.String()
	}

	return ""
}

// PromptBlock is one ACP content block.
type PromptBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

// continuationInstruction ends every folded prompt: the history is a transcript, and agy answers from its end
// (Hermes plugin hermes-plugin-antigravity-agy, transport.py prepare_conversation).
const continuationInstruction = "Continue from its end: respond to the latest user message, " +
	"or use the latest tool results."

// BuildPrompt folds the chat's messages into one labeled ACP prompt, after the gateway's preamble. Earlier tool
// rounds are history only: an assistant's calls are <tool_call id name>{json}</tool_call>, a result is <message
// role="tool" tool_call_id name>, so agy reads a result as data and makes any further call as a new one that goes
// to the client (Hermes plugin design.md 3.5, transport.py:155-184).
func BuildPrompt(req *ChatRequest) []PromptBlock {
	var out strings.Builder

	out.WriteString(gatewayPreamble)
	out.WriteString("\n\n")

	names := toolCallNames(req.Messages)

	for _, m := range req.Messages {
		text := messageText(m.Content)

		if m.Role == "tool" {
			name := m.Name
			if name == "" {
				name = names[m.ToolCallID]
			}

			out.WriteString(fmt.Sprintf("\n\n<message role=\"tool\" tool_call_id=%q name=%q>\n%s\n</message>",
				m.ToolCallID, name, text))

			continue
		}

		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			var calls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			}

			if json.Unmarshal(m.ToolCalls, &calls) == nil {
				for _, c := range calls {
					text += fmt.Sprintf("\n<tool_call id=%q name=%q>%s</tool_call>", c.ID, c.Function.Name,
						c.Function.Arguments)
				}
			}
		}

		if strings.TrimSpace(text) == "" {
			continue
		}

		label := "User"

		switch m.Role {
		case "system", "developer":
			label = "System"
		case "assistant":
			label = "Assistant"
		}

		out.WriteString("\n\n[" + label + "]\n" + text)
	}

	out.WriteString("\n\n" + continuationInstruction)

	return []PromptBlock{{Type: "text", Text: out.String()}}
}

// toolCallNames maps each tool call's id to its tool's name, for a result that does not carry the name.
func toolCallNames(messages []ChatMessage) map[string]string {
	names := map[string]string{}

	for _, m := range messages {
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}

		var calls []struct {
			ID       string `json:"id"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}

		if json.Unmarshal(m.ToolCalls, &calls) == nil {
			for _, c := range calls {
				names[c.ID] = c.Function.Name
			}
		}
	}

	return names
}

// ToolsFromOpenAI turns the chat's tool definitions into MCP tools.
func ToolsFromOpenAI(raw json.RawMessage) []MCPTool {
	if len(raw) == 0 {
		return nil
	}

	var defs []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			Parameters  map[string]any `json:"parameters"`
		} `json:"function"`
	}

	if json.Unmarshal(raw, &defs) != nil {
		return nil
	}

	out := make([]MCPTool, 0, len(defs))

	for _, d := range defs {
		if d.Function.Name == "" {
			continue
		}

		schema := d.Function.Parameters
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}

		out = append(out, MCPTool{Name: d.Function.Name, Description: d.Function.Description, InputSchema: schema})
	}

	return out
}

// sessionUpdate is the part of an ACP session/update the stream needs.
type sessionUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	Content       struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// UpdateKind is what an ACP update is to the turn.
type UpdateKind int

// The kinds of update.
const (
	UpdateIgnore UpdateKind = iota
	UpdateText
	UpdateThinking
	UpdateToolCall
	UpdateDone
	UpdateError
	// UpdateUsage is the turn's consumption, read from the session/prompt answer, never from an update.
	UpdateUsage
)

// ParseUpdate reads a session/update notification, in the flat and the nested (params.update.sessionUpdate) shapes
// seen across ACP versions.
func ParseUpdate(raw json.RawMessage) (UpdateKind, string, error) {
	var outer struct {
		Update  json.RawMessage `json:"update"`
		Type    string          `json:"type"`
		Message string          `json:"message"`
	}

	if err := json.Unmarshal(raw, &outer); err != nil {
		return UpdateIgnore, "", err
	}

	payload := raw
	if len(outer.Update) > 0 {
		payload = outer.Update
	}

	var update sessionUpdate
	if err := json.Unmarshal(payload, &update); err != nil {
		return UpdateIgnore, "", err
	}

	typ := update.SessionUpdate
	if typ == "" {
		typ = outer.Type
	}

	switch typ {
	case "agent_message_chunk", "message_delta", "text_delta", "content_delta":
		return UpdateText, update.Content.Text, nil
	case "agent_thought_chunk", "thought_delta":
		return UpdateThinking, update.Content.Text, nil
	case "tool_call", "tool_call_update":
		return UpdateToolCall, "", nil
	case "message_stop", "stop", "done":
		return UpdateDone, "", nil
	case "error":
		return UpdateError, outer.Message, nil
	default:
		return UpdateIgnore, "", nil
	}
}

// FinalUsage reads the usage of a session/prompt answer: what the turn consumed across agy's own model calls (omp
// step-writer.ts:96-108; Hermes acp-usage-telemetry.md). nil when the answer has none (an older agy).
func FinalUsage(raw json.RawMessage) *nodeproto.Usage {
	var result struct {
		Usage *struct {
			Input      int64 `json:"inputTokens"`
			Output     int64 `json:"outputTokens"`
			CacheRead  int64 `json:"cachedReadTokens"`
			CacheWrite int64 `json:"cachedWriteTokens"`
			Thought    int64 `json:"thoughtTokens"`
		} `json:"usage"`
	}

	if json.Unmarshal(raw, &result) != nil || result.Usage == nil {
		return nil
	}

	u := result.Usage

	return &nodeproto.Usage{
		Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Reasoning: u.Thought,
	}
}

// FinalResult reads the text and the stop reason of a session/prompt answer.
func FinalResult(raw json.RawMessage) (text, stopReason string) {
	var result struct {
		StopReason string `json:"stopReason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}

	if json.Unmarshal(raw, &result) != nil {
		return "", ""
	}

	var out strings.Builder

	for _, c := range result.Content {
		if c.Type == "text" {
			out.WriteString(c.Text)
		}
	}

	return out.String(), result.StopReason
}
