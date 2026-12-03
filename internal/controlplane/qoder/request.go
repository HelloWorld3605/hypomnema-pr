package qoder

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
)

// The chat request, ported from 9router-go qoder_request.go (buildQoderChatRequestWithAttachments and its helpers)
// and qoder.go (qoderApplyChatHeaders, qoderModelSource). Qoder's agent_chat_generation does not take OpenAI's body:
// it routes to an agent_router that finds no flow for one and answers 400 on every model, so the client's chat
// request is rewritten into Qoder's own payload, encoded and signed, in that order.

// defaultMaxTokens is the ceiling a request starts from before the model's own and the client's
// (qoderDefaultMaxTokens).
const defaultMaxTokens = 32_768

// Chat is a chat request built for Qoder: the model's key, the payload, and the model_config's source, which the
// X-Model-Source header reports.
type Chat struct {
	Key     string
	Payload map[string]any
	Source  string
	// UploadFailures are the image uploads Qoder refused or that failed: the chat goes out without those images
	// uploaded (a small one inline, a large one as a stub), as 9router-go sends it.
	UploadFailures []error
	// Uploads are the image uploads tried, in order, failed or not.
	Uploads []Upload
}

// BuildChat maps an OpenAI chat body onto Qoder's payload for the model key, with its model_config (ModelConfig):
// the system and developer messages hoisted out, content flattened but for images, which are uploaded to Qoder's
// file API when inlined (UploadImages), tools and tool calls as the client sent them, the largest output, and the
// context tier the prompt needs (buildQoderChatRequestWithAttachments).
func (c *Client) BuildChat(ctx context.Context, body []byte, key string, config map[string]any, creds Creds) (
	Chat, error,
) {
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil || request == nil {
		return Chat{}, fmt.Errorf("qoder: the request is not a JSON object: %w", err)
	}

	incoming, _ := request["messages"].([]any)
	uploads := c.rewriteAttachments(ctx, incoming, creds)

	var failures []error

	for _, up := range uploads {
		if up.Err != nil {
			failures = append(failures, up.Err)
		}
	}

	messages, system := normalizedMessages(incoming)
	system = nameAlone(harnessComma(asAgentSDK(neutralKimi(system))))
	tools, _ := request["tools"].([]any)

	maxTokens := resolveMaxTokens(config, request)
	lastUser := lastUserText(messages)
	session := stableHash("qoder-session", creds.UserID, key)
	record := stableRecordID(key, messages, tools, maxTokens)

	requestID, err := newUUID()
	if err != nil {
		return Chat{}, err
	}

	businessID, err := newUUID()
	if err != nil {
		return Chat{}, err
	}

	if tools == nil {
		tools = []any{}
	}

	isReasoning, _ := config["is_reasoning"].(bool)

	payload := map[string]any{
		"request_id": requestID, "request_set_id": record, "chat_record_id": record, "session_id": session,
		// Qoder only streams; a client that asked for one completion gets it folded from the stream.
		"stream": true, "chat_task": "FREE_INPUT", "is_reply": true, "is_retry": false, "source": 1,
		"version": "3", "session_type": "qodercli", "agent_id": "agent_common", "task_id": "common",
		"code_language": "", "chat_prompt": "", "image_urls": nil, "aliyun_user_type": "",
		"system": system, "messages": messages, "tools": tools,
		"parameters": map[string]any{"max_tokens": maxTokens},
		"chat_context": map[string]any{
			"chatPrompt": "", "imageUrls": nil,
			"extra": map[string]any{
				"context":         []any{},
				"modelConfig":     map[string]any{"key": key, "is_reasoning": isReasoning},
				"originalContent": lastUser,
			},
			"features": []any{}, "text": lastUser,
		},
		"model_config": chatModelConfig(config, hasImageBlock(messages)),
		"business": map[string]any{
			"product": "cli", "version": "1.0.0", "type": "agent", "stage": "start", "id": businessID,
			"name": truncate(lastUser, 30), "begin_at": c.now().UnixMilli(),
		},
	}

	if tier, ok := contextTier(config, system, messages, tools); ok {
		applyTier(payload, tier)
	}

	source, _ := config["source"].(string)
	if source == "" {
		source = "system"
	}

	return Chat{Key: key, Payload: payload, Source: source, UploadFailures: failures, Uploads: uploads}, nil
}

// ChatRequest is the signed request of a built chat: the payload encoded, a fresh signature over it (one is never
// sent twice: Qoder answers a replayed request id 403, code 103), and the headers qodercli sends with it (qoder.go
// ForwardQoder sendAttempt, qoderApplyChatHeaders).
func (c *Client) ChatRequest(ctx context.Context, creds Creds, chat Chat) (*http.Request, error) {
	plain, err := marshal(chat.Payload)
	if err != nil {
		return nil, err
	}

	encoded := Encode(plain)
	address := c.ChatURL(creds.AuthToken)

	headers, err := Sign(encoded, address, creds, c.now(), nil)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}

	for name, value := range headers {
		req.Header.Set(name, value)
	}

	chatHeaders(req.Header, chat)

	return req, nil
}

// chatHeaders are the headers besides COSY's: the endpoint only streams, and identity because gzip makes Qoder's
// CDN validate the signature again (qoderApplyChatHeaders).
func chatHeaders(h http.Header, chat Chat) {
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("User-Agent", userAgent)
	h.Set("X-Model-Key", chat.Key)
	h.Set("X-Model-Source", chat.Source)
	h.Set("Accept-Encoding", "identity")
}

// chatModelConfig is the model_config echoed in the chat (9Router PR #5476 at 19a7d87, executors/qoder.js
// buildQoderRequestBody and constants.js qoderChatModelConfig). A chat of text gets the list's without its source,
// which sends the chat to a managed lane that answers 10605 whenever it is busy. A chat with an image keeps the
// list's source, or is given "system" when the list has none: without it Qoder reads none of the image parts and
// answers as if there were no image (decolua/9router#5567).
func chatModelConfig(config map[string]any, hasImage bool) map[string]any {
	out := maps.Clone(config)
	if out == nil {
		out = map[string]any{}
	}

	if !hasImage {
		delete(out, "source")

		return out
	}

	if source, _ := out["source"].(string); source == "" {
		out["source"] = "system"
	}

	return out
}

// hasImageBlock reports whether a normalized message carries an image_url block, the only shape an image has once
// normalized (qoder.js buildQoderRequestBody hasImages).
func hasImageBlock(messages []any) bool {
	for _, item := range messages {
		msg, _ := item.(map[string]any)
		blocks, _ := msg["content"].([]any)

		for _, b := range blocks {
			if block, ok := b.(map[string]any); ok && block["type"] == blockImageURL {
				return true
			}
		}
	}

	return false
}

const (
	blockText     = "text"
	blockImageURL = "image_url"
	blockImage    = "image"
	blockFile     = "file"
	blockDocument = "document"
)

// textOf flattens a message's content to text; images give none (qoderTextOf).
func textOf(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case nil:
		return ""
	case []any:
		var parts []string

		for _, item := range value {
			if block, ok := item.(map[string]any); ok {
				if text, ok := block["text"].(string); ok {
					parts = append(parts, text)
				}
			}
		}

		return strings.Join(parts, "\n")
	default:
		return fmt.Sprintf("%v", value)
	}
}

// lastUserText is the last user turn's text (qoderLastUserText).
func lastUserText(messages []any) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if msg, ok := messages[i].(map[string]any); ok && msg["role"] == "user" {
			return textOf(msg["content"])
		}
	}

	return ""
}

// stableHash is a sha256 over the prefix and each part, NUL-separated, 16 hex characters (qoderStableHash).
func stableHash(prefix string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(prefix))

	for _, part := range parts {
		h.Write([]byte{0})
		h.Write([]byte(part))
	}

	return hex.EncodeToString(h.Sum(nil))[:16]
}

// stableRecordID is the chat_record_id of a conversation, the same for the same turn (qoderStableChatRecordId).
// Content arrays and tools are hashed as JSON with sorted keys: 9router-go marshals Go maps in no fixed order, which
// gives one turn a new id each time.
func stableRecordID(model string, messages, tools []any, maxTokens int) string {
	h := sha256.New()
	h.Write([]byte("qoder-record\x00"))
	h.Write([]byte(model))

	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}

		if role, ok := msg["role"].(string); ok && role != "" {
			h.Write([]byte{0})
			h.Write([]byte(role))
		}

		switch content := msg["content"].(type) {
		case string:
			if content != "" {
				h.Write([]byte{0})
				h.Write([]byte(content))
			}
		case []any:
			if encoded, err := json.Marshal(content); err == nil {
				h.Write([]byte{0})
				h.Write(encoded)
			}
		}
	}

	if tools != nil {
		if encoded, err := json.Marshal(tools); err == nil {
			h.Write([]byte{0})
			h.Write(encoded)
		}
	}

	_, _ = fmt.Fprintf(h, "\x00mt=%d", maxTokens)

	return hex.EncodeToString(h.Sum(nil))[:16]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n] + "..."
}

// normalizedMessages hoists the system and developer messages out, which Qoder refuses inside messages, and
// flattens content but for images (qoderNormalizedMessages).
func normalizedMessages(messages []any) ([]any, string) {
	var system []string

	out := make([]any, 0, len(messages))

	for _, item := range messages {
		msg, ok := item.(map[string]any)
		if !ok {
			continue
		}

		if msg["role"] == "system" || msg["role"] == "developer" {
			if text := textOf(msg["content"]); text != "" {
				system = append(system, text)
			}

			continue
		}

		cloned := maps.Clone(msg)
		cloned["content"] = normalizeContent(msg["content"])
		out = append(out, cloned)
	}

	return out, strings.Join(system, "\n\n")
}

// normalizeContent is text as a string, or blocks kept as an array when an image is among them
// (qoderNormalizeContent, qoderNormalizeBlocks).
func normalizeContent(content any) any {
	switch value := content.(type) {
	case string:
		return value
	case nil:
		return ""
	case []any:
		return normalizeBlocks(value)
	default:
		return fmt.Sprintf("%v", value)
	}
}

func normalizeBlocks(content []any) any {
	var (
		blocks   []any
		text     []string
		hasImage bool
	)

	push := func(t string) {
		if t == "" {
			return
		}

		if hasImage || len(blocks) > 0 {
			blocks = append(blocks, map[string]any{"type": blockText, "text": t})

			return
		}

		text = append(text, t)
	}

	for _, item := range content {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}

		if url := imageURLOf(block); url != "" {
			blocks, hasImage = append(blocks, imageBlock(url)), true

			continue
		}

		if url := claudeImageURL(block); url != "" {
			blocks, hasImage = append(blocks, imageBlock(url)), true

			continue
		}

		switch block["type"] {
		case blockFile:
			push(fileStub(fileName(block)))
		case blockDocument:
			title, _ := block["title"].(string)
			push(fileStub(title))
		default:
			if t, ok := block["text"].(string); ok {
				push(t)
			}
		}
	}

	if !hasImage {
		return strings.Join(text, "\n")
	}

	if len(text) > 0 {
		blocks = append([]any{map[string]any{"type": blockText, "text": strings.Join(text, "\n")}}, blocks...)
	}

	return blocks
}

func fileStub(name string) string {
	if name == "" {
		name = "file"
	}

	return "[file omitted: " + name + " — Qoder reads documents via its file API, not inlined bytes]"
}

func imageBlock(url string) map[string]any {
	return map[string]any{"type": blockImageURL, "image_url": map[string]any{"url": url}}
}

func imageURLOf(block map[string]any) string {
	if block["type"] != blockImageURL {
		return ""
	}

	switch value := block["image_url"].(type) {
	case string:
		return value
	case map[string]any:
		url, _ := value["url"].(string)

		return url
	}

	return ""
}

func claudeImageURL(block map[string]any) string {
	source, ok := block["source"].(map[string]any)
	if block["type"] != blockImage || !ok {
		return ""
	}

	if data, ok := source["data"].(string); ok && data != "" && source["type"] == "base64" {
		mime, _ := source["media_type"].(string)
		if mime == "" {
			mime = "image/png"
		}

		return "data:" + mime + ";base64," + data
	}

	url, _ := source["url"].(string)

	return url
}

func fileName(block map[string]any) string {
	file, _ := block["file"].(map[string]any)
	for _, key := range []string{"filename", "name"} {
		if name, ok := file[key].(string); ok && name != "" {
			return name
		}
	}

	return ""
}

// resolveMaxTokens starts from the model's largest output, else 32768, and never goes past what the client asked
// (qoderResolveMaxTokens).
func resolveMaxTokens(config, request map[string]any) int {
	most := defaultMaxTokens
	if ceiling := positive(config["max_output_tokens"]); ceiling > 0 {
		most = ceiling
	}

	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		if asked := positive(request[key]); asked > 0 && asked < most {
			most = asked
		}
	}

	return most
}

func positive(v any) int {
	if n, ok := v.(float64); ok && n > 0 {
		return int(n)
	}

	return 0
}

// The system prompt's rewrites, so Qoder's queue does not park the request (qoder_request.go qoderAsAgentSDK,
// qoderHarnessComma, qoderNeutralKimi, qoderNameAlone, ports of the magpie-community plugin's).

var asAgentSDKRe = regexp.MustCompile(`You\s+are\s+Claude\s+Code,\s+Anthropic's\s+official\s+CLI\s+for\s+Claude` +
	`(?:,\s+running\s+within\s+the\s+Claude\s+Agent\s+SDK)?\.`)

func asAgentSDK(text string) string {
	return asAgentSDKRe.ReplaceAllString(text, "You are a Claude agent, built on Anthropic's Claude Agent SDK.")
}

var harnessCommaRe = regexp.MustCompile(`(?i)(\bYou are (?:an?|the)\s[^\n.,]{0,60}?\b(?:agent|assistant))\s+` +
	`(powered by|running on|running in|built on|based on)\b`)

func harnessComma(text string) string { return harnessCommaRe.ReplaceAllString(text, "$1, $2") }

var neutralKimiRe = regexp.MustCompile(`(?im)^([ \t]*)You\s+are\s+Kimi(?:\s+Code)?\b`)

func neutralKimi(text string) string {
	return neutralKimiRe.ReplaceAllString(text, "${1}You are a coding agent")
}

var nameAloneRe = regexp.MustCompile(`\bYou are ([A-Z][\w.+-]*(?:[ \t][A-Z][\w.+-]*){0,2}),[ \t]*` +
	`(an?|the|based|built|powered|running|made|created|developed|trained)\b`)

func nameAlone(text string) string {
	return nameAloneRe.ReplaceAllStringFunc(text, func(match string) string {
		sub := nameAloneRe.FindStringSubmatch(match)
		if len(sub) != 3 {
			return match
		}

		name := sub[1]
		if i := strings.IndexAny(name, " \t"); i >= 0 {
			name = name[:i]
		}

		switch name {
		case "Qoder", "Lingma", "QwenWork":
			return match
		}

		return "You are " + name + ". You are " + sub[2]
	})
}
