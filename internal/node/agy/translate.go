package agy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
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

// nonVisionImageMarker is omp's placeholder when the target does not accept images
// (packages/ai/src/providers/vision-guard.ts:4).
const nonVisionImageMarker = "[image omitted: model does not support vision]"

type partKind int

const (
	partText partKind = iota
	partImage
)

type contentPart struct {
	kind     partKind
	text     string
	mimeType string
	data     string
	hasData  bool
}

// messageParts reads a message's content into ordered text and image parts: a string becomes one text part; an array
// preserves text blocks, OpenAI image_url / input_image data URLs, MCP/omp image blocks, and Anthropic base64 image
// blocks.
func messageParts(raw json.RawMessage) []contentPart {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []contentPart{{kind: partText, text: s}}
	}

	var blocks []struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		ImageURL json.RawMessage `json:"image_url"`
		Data     string          `json:"data"`
		MimeType string          `json:"mimeType"`
		MIME     string          `json:"mime_type"`
		Source   *struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		} `json:"source"`
	}

	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}

	out := make([]contentPart, 0, len(blocks))

	for _, b := range blocks {
		switch b.Type {
		case "text":
			out = append(out, contentPart{kind: partText, text: b.Text})
		case "image_url", "input_image":
			out = append(out, parseImageURLPart(b.ImageURL))
		case "image":
			out = append(out, parseImageBlockPart(b.MimeType, b.MIME, b.Data, b.Source))
		}
	}

	return out
}

func parseImageURLPart(raw json.RawMessage) contentPart {
	url := extractImageURL(raw)
	if mime, data, ok := parseBase64DataURL(url); ok {
		return contentPart{kind: partImage, mimeType: mime, data: data, hasData: true}
	}

	return contentPart{kind: partImage}
}

func extractImageURL(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}

	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}

	var obj struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return strings.TrimSpace(obj.URL)
	}

	return ""
}

func parseImageBlockPart(mimeType, mimeSnake, data string, source *struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
},
) contentPart {
	if source != nil {
		if source.Type == "base64" && strings.TrimSpace(source.Data) != "" {
			return contentPart{
				kind:     partImage,
				mimeType: strings.ToLower(strings.TrimSpace(source.MediaType)),
				data:     strings.TrimSpace(source.Data),
				hasData:  true,
			}
		}

		return contentPart{kind: partImage}
	}

	mime := mimeType
	if mime == "" {
		mime = mimeSnake
	}

	if strings.TrimSpace(data) != "" {
		return contentPart{
			kind:     partImage,
			mimeType: strings.ToLower(strings.TrimSpace(mime)),
			data:     strings.TrimSpace(data),
			hasData:  true,
		}
	}

	return contentPart{kind: partImage}
}

// parseBase64DataURL splits a base64 data URL (data:<mime>[;...];base64,<data>) into its lowercase MIME type and
// base64 payload.
func parseBase64DataURL(url string) (mime, data string, ok bool) {
	rest, isData := strings.CutPrefix(url, "data:")
	if !isData {
		return "", "", false
	}

	head, payload, found := strings.Cut(rest, ",")
	if !found {
		return "", "", false
	}

	meta, isBase64 := strings.CutSuffix(strings.ToLower(strings.TrimSpace(head)), ";base64")
	if !isBase64 {
		return "", "", false
	}

	mime, _, _ = strings.Cut(meta, ";")
	mime = strings.TrimSpace(mime)
	payload = strings.TrimSpace(payload)

	return mime, payload, mime != "" && payload != ""
}

// supportedInlineImageMIME matches the raster types ACP agents and providers accept inline
// (Orca agent-inline-image-types.ts:4-10, omp anthropic.ts:587, agentapi/messaging_tools.go:473-478).
func supportedInlineImageMIME(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	default:
		return false
	}
}

// resolveImage turns an image part into an ACP image PromptBlock when agy declared promptCapabilities.image and the
// image is valid and within agenttool.MaxInlineImage; otherwise it returns a short text marker so no image is ever
// dropped silently.
func resolveImage(p contentPart, acceptsImages bool) (PromptBlock, string) {
	if !acceptsImages {
		return PromptBlock{}, nonVisionImageMarker
	}

	if !p.hasData {
		return PromptBlock{}, "[image omitted: inline base64 data URL required]"
	}

	if !supportedInlineImageMIME(p.mimeType) {
		if p.mimeType == "" {
			return PromptBlock{}, "[image omitted: missing image media type]"
		}

		// omp packages/ai/src/providers/anthropic.ts:590.
		return PromptBlock{}, fmt.Sprintf("[unsupported image: %s]", p.mimeType)
	}

	if len(p.data) > base64.StdEncoding.EncodedLen(agenttool.MaxInlineImage) {
		return PromptBlock{}, fmt.Sprintf("[image omitted: larger than %d MiB]", agenttool.MaxInlineImage>>20)
	}

	raw, err := base64.StdEncoding.DecodeString(p.data)
	if err != nil || len(raw) == 0 {
		return PromptBlock{}, "[image omitted: invalid base64 image data]"
	}

	if len(raw) > agenttool.MaxInlineImage {
		return PromptBlock{}, fmt.Sprintf("[image omitted: larger than %d MiB]", agenttool.MaxInlineImage>>20)
	}

	return PromptBlock{Type: "image", Data: p.data, MimeType: p.mimeType}, ""
}

// PromptBlock is one ACP content block: text, or an inline base64 image (ACP ImageContent).
type PromptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// continuationInstruction ends every folded prompt: the history is a transcript, and agy answers from its end
// (Hermes plugin hermes-plugin-antigravity-agy, transport.py prepare_conversation).
const continuationInstruction = "Continue from its end: respond to the latest user message, " +
	"or use the latest tool results."

type promptBuilder struct {
	blocks []PromptBlock
	text   strings.Builder
}

func (b *promptBuilder) writeText(s string) {
	b.text.WriteString(s)
}

func (b *promptBuilder) endsWithNewline() bool {
	s := b.text.String()

	return len(s) > 0 && s[len(s)-1] == '\n'
}

func (b *promptBuilder) addImage(img PromptBlock) {
	if b.text.Len() > 0 {
		b.blocks = append(b.blocks, PromptBlock{Type: "text", Text: b.text.String()})
		b.text.Reset()
	}

	b.blocks = append(b.blocks, img)
}

func (b *promptBuilder) finish() []PromptBlock {
	if b.text.Len() > 0 || len(b.blocks) == 0 {
		b.blocks = append(b.blocks, PromptBlock{Type: "text", Text: b.text.String()})
		b.text.Reset()
	}

	return b.blocks
}

// appendMarker appends a placeholder line to sb, separating it with a newline when preceding text does not end in one
// (omp packages/ai/src/providers/vision-guard.ts:22-31, joinTextWithImagePlaceholder).
func appendMarker(sb *strings.Builder, marker string) {
	if sb.Len() > 0 {
		s := sb.String()
		if s[len(s)-1] != '\n' {
			sb.WriteByte('\n')
		}
	}

	sb.WriteString(marker)
}

// BuildPrompt folds the chat's messages into labeled ACP prompt blocks, after the gateway's preamble. Earlier tool
// rounds are history only: an assistant's calls are <tool_call id name>{json}</tool_call>, a result is <message
// role="tool" tool_call_id name>, so agy reads a result as data and makes any further call as a new one that goes
// to the client (Hermes plugin design.md 3.5, transport.py:155-184).
//
// When acceptsImages is true (agy declared agentCapabilities.promptCapabilities.image), valid inline images within
// agenttool.MaxInlineImage become ACP image blocks at their place in the transcript, with tool-result images framed
// using omp's tool-result-image-reference.md and tool-result-images.md wording (can1357/oh-my-pi@142a6b6). When
// acceptsImages is false or an image is invalid or oversized, a short text marker is emitted instead. Text-only chats
// produce a single text block byte-identical to before image support (issue #2056).
func BuildPrompt(req *ChatRequest, acceptsImages bool) []PromptBlock {
	var pb promptBuilder

	pb.writeText(gatewayPreamble)
	pb.writeText("\n\n")

	names := toolCallNames(req.Messages)

	for _, m := range req.Messages {
		parts := messageParts(m.Content)

		if m.Role == "tool" {
			name := m.Name
			if name == "" {
				name = names[m.ToolCallID]
			}

			var (
				body          strings.Builder
				images        []PromptBlock
				lastWasMarker bool
			)

			for _, part := range parts {
				if part.kind == partText {
					if part.text == "" {
						continue
					}

					if lastWasMarker && !strings.HasPrefix(part.text, "\n") {
						body.WriteByte('\n')
					}

					body.WriteString(part.text)
					lastWasMarker = false

					continue
				}

				blk, marker := resolveImage(part, acceptsImages)
				if marker != "" {
					appendMarker(&body, marker)
					lastWasMarker = true

					continue
				}

				images = append(images, blk)
			}

			if len(images) > 0 {
				// omp packages/ai/src/providers/antigravity-cli/tool-result-image-reference.md:1.
				ref := fmt.Sprintf("[Images delivered in the matching <tool_result id=%q name=%q> prompt block]",
					m.ToolCallID, name)
				appendMarker(&body, ref)
			}

			pb.writeText(fmt.Sprintf("\n\n<message role=\"tool\" tool_call_id=%q name=%q>\n%s\n</message>",
				m.ToolCallID, name, body.String()))

			if len(images) > 0 {
				// omp packages/ai/src/providers/antigravity-cli/tool-result-images.md:1 and reconcile.ts:171-187.
				pb.writeText(fmt.Sprintf("\n\n<tool_result id=%q name=%q>", m.ToolCallID, name))
				for _, img := range images {
					pb.addImage(img)
				}
				pb.writeText("</tool_result>")
			}

			continue
		}

		var toolCallSuffix strings.Builder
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
					fmt.Fprintf(&toolCallSuffix, "\n<tool_call id=%q name=%q>%s</tool_call>", c.ID, c.Function.Name,
						c.Function.Arguments)
				}
			}
		}

		hasContent := toolCallSuffix.Len() > 0
		for _, part := range parts {
			if part.kind == partImage || strings.TrimSpace(part.text) != "" {
				hasContent = true

				break
			}
		}

		if !hasContent {
			continue
		}

		label := "User"

		switch m.Role {
		case "system", "developer":
			label = "System"
		case "assistant":
			label = "Assistant"
		}

		pb.writeText("\n\n[" + label + "]\n")

		wroteInMessage := false
		lastWasMarker := false

		for _, part := range parts {
			if part.kind == partText {
				if part.text == "" {
					continue
				}

				if lastWasMarker && !strings.HasPrefix(part.text, "\n") {
					pb.writeText("\n")
				}

				pb.writeText(part.text)
				wroteInMessage = true
				lastWasMarker = false

				continue
			}

			blk, marker := resolveImage(part, acceptsImages)
			if marker != "" {
				if wroteInMessage && !pb.endsWithNewline() {
					pb.writeText("\n")
				}

				pb.writeText(marker)
				wroteInMessage = true
				lastWasMarker = true

				continue
			}

			pb.addImage(blk)
			wroteInMessage = false
			lastWasMarker = false
		}

		if toolCallSuffix.Len() > 0 {
			pb.writeText(toolCallSuffix.String())
		}
	}

	pb.writeText("\n\n" + continuationInstruction)

	return pb.finish()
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
