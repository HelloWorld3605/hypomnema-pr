package qoder

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Qoder's answer, ported from 9router-go qoder_sse.go (the coalescer, qoderIsBillingBlock, qoderCanonicalUsage) and
// qoder_queue.go (ParseQoderQueueInfo), with OmniRoute's statuses for a refusal (open-sse/executors/qoder.ts
// unwrapQoderEnvelope: 429 for a billing block, 503 upstream_busy for the 10605 queue, #3510). Every frame of Qoder's
// stream is an envelope whose body is the OpenAI chunk as a JSON string, and a refusal is an envelope whose
// statusCodeValue is not 200, on an HTTP 200:
//
//	data: {"headers":{…},"body":"{\"choices\":[{\"delta\":{…}}]}","statusCodeValue":200,"statusCode":"OK"}

// Stream reads one answer of Qoder's into OpenAI's chat chunks. A chunk with a finish reason is held until the usage
// that follows it, or the stream's end, so the client gets both on one terminal chunk (qoderCoalescer). Tool calls
// pass as Qoder sends them, OpenAI's tool_calls deltas. Completion is the whole answer as one chat completion, for a
// client that did not ask for a stream (Qoder always streams).
type Stream struct {
	model string

	held   map[string]any
	done   bool
	failed *Refusal

	// What Completion is made of.
	id      string
	created int64
	text    strings.Builder
	reason  strings.Builder
	calls   []*toolCall
	finish  string
	usage   *Usage
	emitted bool
}

type toolCall struct {
	index    int
	id, name string
	args     strings.Builder
}

// NewStream starts reading an answer for a client that knows the model as model; every chunk names it, as Qoder
// names "auto" whichever model answered (qoderCoalescer.model).
func NewStream(model string) *Stream { return &Stream{model: model} }

// Finished says the answer ended: its terminal chunk was given, or Qoder's end mark read.
func (s *Stream) Finished() bool { return s.done }

// Failed says Qoder refused or failed inside the stream.
func (s *Stream) Failed() bool { return s.failed != nil }

// Refusal is what Qoder refused with; nil when it did not.
func (s *Stream) Refusal() *Refusal { return s.failed }

// Event takes one event's data and returns the chunks to give the client.
func (s *Stream) Event(data []byte) [][]byte {
	text := strings.TrimSpace(string(data))
	if text == "" || text == "[DONE]" {
		return s.end()
	}

	var envelope struct {
		Body            json.RawMessage `json:"body"`
		StatusCodeValue int             `json:"statusCodeValue"`
	}

	if json.Unmarshal([]byte(text), &envelope) != nil {
		return nil
	}

	inner := envelopeBody(envelope.Body)

	if status := envelope.StatusCodeValue; status != 0 && status != http.StatusOK {
		refusal := ReadRefusal(status, inner)
		s.failed = &refusal

		return nil
	}

	if inner == "" {
		return nil
	}

	if inner == "[DONE]" {
		return s.end()
	}

	var chunk map[string]any
	if json.Unmarshal([]byte(inner), &chunk) != nil || chunk == nil {
		return nil
	}

	return s.chunk(chunk)
}

// envelopeBody is the envelope's body as text: a JSON string's value, else the JSON as it is (qoderEnvelopeBody).
func envelopeBody(body json.RawMessage) string {
	if len(body) == 0 {
		return ""
	}

	var text string
	if json.Unmarshal(body, &text) != nil {
		return string(body)
	}

	return text
}

func (s *Stream) chunk(chunk map[string]any) [][]byte {
	if id, ok := chunk["id"].(string); ok && id != "" {
		s.id = id
	}

	if created, ok := chunk["created"].(float64); ok {
		s.created = int64(created)
	}

	usage := canonicalUsage(chunk["usage"])
	if usage != nil {
		s.usage = usage
	}

	finish := finishReason(chunk)
	valuable := s.note(chunk)

	var out [][]byte

	switch {
	case finish != "":
		// A finish waits for its usage; the content beside it goes with it.
		s.finish = finish
		s.held = s.stamped(chunk, finish)
	case valuable:
		out = append(out, s.encode(s.stamped(chunk, "")))
	}

	if s.held != nil && s.usage != nil {
		s.held["usage"] = s.usage
		out = append(out, s.encode(s.held))
		s.held, s.done = nil, true
	}

	return out
}

// end is Qoder's end mark: the held finish goes out with what usage there is.
func (s *Stream) end() [][]byte {
	if s.done {
		return nil
	}

	s.done = true

	if s.held == nil {
		if s.usage == nil || s.finish == "" && !s.emitted {
			return nil
		}

		// A usage after a finish that already went with content: a usage-only chunk, as OpenAI ends a stream.
		return [][]byte{s.encode(map[string]any{
			"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model,
			"choices": []any{}, "usage": s.usage,
		})}
	}

	if s.usage != nil {
		s.held["usage"] = s.usage
	}

	out := s.encode(s.held)
	s.held = nil

	return [][]byte{out}
}

// stamped is a chunk in OpenAI's shape with the client's model name, its finish reason on the choice.
func (s *Stream) stamped(chunk map[string]any, finish string) map[string]any {
	out := maps.Clone(chunk)
	out["model"] = s.model
	out["object"] = "chat.completion.chunk"
	delete(out, "usage")

	choices, _ := out["choices"].([]any)
	if len(choices) == 0 {
		choices = []any{map[string]any{"index": 0, "delta": map[string]any{}}}
	}

	first, _ := choices[0].(map[string]any)
	first = maps.Clone(first)

	if delta, ok := first["delta"].(map[string]any); ok {
		delta = maps.Clone(delta)
		delete(delta, "finish_reason")
		first["delta"] = delta
	}

	if finish != "" {
		first["finish_reason"] = finish
	}

	out["choices"] = append([]any{first}, choices[1:]...)

	return out
}

func (s *Stream) encode(chunk map[string]any) []byte {
	raw, err := json.Marshal(chunk)
	if err != nil {
		return nil
	}

	s.emitted = true

	return raw
}

// note keeps what Completion needs of a chunk and says whether it carries anything a client sees
// (qoderHasValuableDelta).
func (s *Stream) note(chunk map[string]any) bool {
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return false
	}

	choice, _ := choices[0].(map[string]any)
	delta, _ := choice["delta"].(map[string]any)

	if delta == nil {
		return false
	}

	valuable := false

	if text, ok := delta["content"].(string); ok && text != "" {
		s.text.WriteString(text)

		valuable = true
	}

	if text, ok := delta["reasoning_content"].(string); ok && text != "" {
		s.reason.WriteString(text)

		valuable = true
	}

	if calls, ok := delta["tool_calls"].([]any); ok && len(calls) > 0 {
		for _, raw := range calls {
			s.noteCall(raw)
		}

		valuable = true
	}

	if role, ok := delta["role"].(string); ok && role != "" {
		valuable = true
	}

	return valuable
}

func (s *Stream) noteCall(raw any) {
	call, ok := raw.(map[string]any)
	if !ok {
		return
	}

	index := len(s.calls)
	if n, ok := call["index"].(float64); ok {
		index = int(n)
	}

	i := slices.IndexFunc(s.calls, func(c *toolCall) bool { return c.index == index })
	if i < 0 {
		s.calls = append(s.calls, &toolCall{index: index})
		i = len(s.calls) - 1
	}

	held := s.calls[i]

	if id, ok := call["id"].(string); ok && id != "" {
		held.id = id
	}

	if fn, ok := call["function"].(map[string]any); ok {
		if name, ok := fn["name"].(string); ok && name != "" {
			held.name = name
		}

		if args, ok := fn["arguments"].(string); ok {
			held.args.WriteString(args)
		}
	}
}

// Completion is the answer as one chat completion.
func (s *Stream) Completion() []byte {
	message := map[string]any{"role": "assistant", "content": s.text.String()}

	if s.reason.Len() > 0 {
		message["reasoning_content"] = s.reason.String()
	}

	if len(s.calls) > 0 {
		calls := make([]any, 0, len(s.calls))
		for _, c := range s.calls {
			calls = append(calls, map[string]any{
				"id": c.id, "type": "function",
				"function": map[string]any{"name": c.name, "arguments": c.args.String()},
			})
		}

		message["tool_calls"] = calls
		if s.text.Len() == 0 {
			message["content"] = nil
		}
	}

	finish := s.finish
	if finish == "" {
		finish = "stop"
	}

	out := map[string]any{
		"id": s.id, "object": "chat.completion", "created": s.created, "model": s.model,
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
	}

	if s.usage != nil {
		out["usage"] = s.usage
	}

	raw, _ := json.Marshal(out) //nolint:errchkjson // maps of strings and numbers encode

	return raw
}

// finishReason reads a chunk's finish reason, which Qoder may put on the delta (qoderFinishReason).
func finishReason(chunk map[string]any) string {
	if choices, ok := chunk["choices"].([]any); ok && len(choices) > 0 {
		if choice, ok := choices[0].(map[string]any); ok {
			if reason, ok := choice["finish_reason"].(string); ok && reason != "" {
				return reason
			}

			if delta, ok := choice["delta"].(map[string]any); ok {
				if reason, ok := delta["finish_reason"].(string); ok && reason != "" {
					return reason
				}
			}
		}
	}

	reason, _ := chunk["finish_reason"].(string)

	return reason
}

// Usage is an answer's usage in OpenAI's shape, with the cache and reasoning counts where the gateway reads them
// (qoderCanonicalUsage).
type Usage struct {
	PromptTokens            int            `json:"prompt_tokens"`
	CompletionTokens        int            `json:"completion_tokens"`
	TotalTokens             int            `json:"total_tokens"`
	PromptTokensDetails     map[string]any `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails map[string]any `json:"completion_tokens_details,omitempty"`
}

func canonicalUsage(raw any) *Usage {
	usage, ok := raw.(map[string]any)
	if !ok || len(usage) == 0 {
		return nil
	}

	prompt := number(usage["prompt_tokens"], usage["input_tokens"])
	completion := number(usage["completion_tokens"], usage["output_tokens"])

	if prompt == 0 && completion == 0 {
		return nil
	}

	total := number(usage["total_tokens"])
	if total == 0 {
		total = prompt + completion
	}

	out := &Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: total}

	details, _ := usage["prompt_tokens_details"].(map[string]any)
	details = maps.Clone(details)

	cached := number(details["cached_tokens"], usage["cached_tokens"], usage["prompt_cache_hit_tokens"],
		usage["cache_read_input_tokens"])
	created := number(details["cache_creation_tokens"], usage["cache_creation_input_tokens"])

	if cached > 0 || created > 0 {
		if details == nil {
			details = map[string]any{}
		}

		if cached > 0 {
			details["cached_tokens"] = cached
		}

		if created > 0 {
			details["cache_creation_tokens"] = created
		}
	}

	if len(details) > 0 {
		out.PromptTokensDetails = details
	}

	completionDetails, _ := usage["completion_tokens_details"].(map[string]any)
	completionDetails = maps.Clone(completionDetails)

	if reasoning := number(usage["reasoning_tokens"]); reasoning > 0 {
		if completionDetails == nil {
			completionDetails = map[string]any{}
		}

		completionDetails["reasoning_tokens"] = reasoning
	}

	if len(completionDetails) > 0 {
		out.CompletionTokensDetails = completionDetails
	}

	return out
}

func number(values ...any) int {
	for _, v := range values {
		if n, ok := v.(float64); ok && n > 0 {
			return int(n)
		}
	}

	return 0
}

// Refusal is what Qoder refused a chat with, as the gateway answers it: a status, an OpenAI error type and code, the
// message, and how long to wait when Qoder named it.
type Refusal struct {
	Status  int
	Type    string
	Code    string
	Message string
	// Busy says the model is queued, Qoder's 10605: briefly out of capacity, not the account's fault.
	Busy bool
	// RetryAfter is the wait Qoder named for a queued model, clamped; zero otherwise.
	RetryAfter time.Duration
}

// The codes a refusal is answered with: OmniRoute's (open-sse/executors/qoder.ts createQoderErrorResponse).
const (
	CodeBusy    = "upstream_busy"
	CodeBilling = "qoder_billing_block"
)

// The wait for a queued model, between 15 seconds and a minute, 30 when Qoder names none (qoder_queue.go
// computeQoderQueueDelayMs, qoderQueueRetryMin, qoderQueueRetryMax, qoderQueueRetryDefault).
const (
	queueRetry    = 30 * time.Second
	queueRetryMin = 15 * time.Second
	queueRetryMax = time.Minute
)

// ReadRefusal reads an envelope Qoder refused with, its statusCodeValue and its body: the 10605 queue is a 503
// upstream_busy, a model briefly out of capacity (9router-go qoder_queue.go: "a transient capacity signal, not a
// quota block"; OmniRoute #3510: "not an auth failure"); a billing block, code 110 or 112 or a pricing URL, is a 429
// qoder_billing_block that keeps the PAT routable on other accounts (OmniRoute qoder.ts; 9router-go
// qoderIsBillingBlock); anything else keeps its status when it is a 4xx or 5xx, else 502 (qoderFirstFrameError), an
// authentication_error on a 401 or 403 (OmniRoute).
func ReadRefusal(status int, inner string) Refusal {
	words := fmt.Sprintf("[qoder error %d: %s]", status, clip(inner))
	if inner == "" {
		words = fmt.Sprintf("[qoder error %d]", status)
	}

	if queue := queueInfo(inner); queue != nil {
		wait := queueRetry
		if queue.retryAfter > 0 {
			wait = min(max(queue.retryAfter, queueRetryMin), queueRetryMax)
		}

		return Refusal{
			Status: http.StatusServiceUnavailable, Type: "server_error", Code: CodeBusy, Message: words, Busy: true,
			RetryAfter: wait,
		}
	}

	if billingBlock(inner) {
		return Refusal{Status: http.StatusTooManyRequests, Type: "quota_error", Code: CodeBilling, Message: words}
	}

	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}

	kind := "upstream_error"
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		kind = "authentication_error"
	}

	return Refusal{Status: status, Type: kind, Code: "upstream_error", Message: words}
}

// Body is the refusal as an OpenAI error body.
func (r Refusal) Body() []byte {
	raw, _ := json.Marshal(map[string]any{ //nolint:errchkjson // strings encode
		"error": map[string]any{"message": r.Message, "type": r.Type, "code": r.Code},
	})

	return raw
}

var billingLegacy = regexp.MustCompile(`"code"\s*:\s*"112"`)

// billingBlock recognizes a billing or quota envelope: code 110 (the day's count used up), 112 (the quota used up),
// or a pricing URL. 10605 is not one (qoderIsBillingBlock).
func billingBlock(inner string) bool {
	if inner == "" {
		return false
	}

	lower := strings.ToLower(inner)
	if strings.Contains(lower, "pricingurl") || strings.Contains(lower, "pricing_url") {
		return true
	}

	var parsed struct {
		Code any `json:"code"`
	}

	if json.Unmarshal([]byte(inner), &parsed) == nil {
		switch code := parsed.Code.(type) {
		case string:
			if code == "110" || code == "112" {
				return true
			}
		case float64:
			if code == 110 || code == 112 {
				return true
			}
		}
	}

	return billingLegacy.MatchString(inner)
}

// queued is a queue signal read out of a refusal.
type queued struct {
	retryAfter time.Duration
}

// queueKeys are where the queue's object hides in a refusal, often as JSON inside a JSON string
// (qoderQueueNestedKeys).
var queueKeys = []string{"error", "data", "body", "message", "cause", "result", "payload"}

// queueInfo reads the queue signal of a refusal, nil when it carries none: isQueued, serviceAvailable false,
// RESOURCE_LIMIT or the code 10605 anywhere in it (ParseQoderQueueInfo).
func queueInfo(inner string) *queued {
	root := tryParse(inner)
	if root == nil {
		return nil
	}

	var (
		code, subCode        string
		isQueued, available  *bool
		retryAfter, waitTime *float64
		pending              = []any{root}
		seen                 = map[string]bool{}
		objects              int
	)

	for len(pending) > 0 && objects < 512 {
		node := pending[0]
		pending = pending[1:]

		switch value := node.(type) {
		case []any:
			for _, item := range value {
				switch item.(type) {
				case map[string]any, []any:
					pending = append(pending, item)
				}
			}

			continue
		case map[string]any:
			objects++

			code = firstString(code, value["code"])
			subCode = firstString(subCode, value["subCode"])
			isQueued = firstBool(isQueued, value["isQueued"])
			available = firstBool(available, value["serviceAvailable"])
			retryAfter = firstNumber(retryAfter, value["retryAfterSeconds"])
			waitTime = firstNumber(waitTime, value["waitTime"])

			for _, key := range queueKeys {
				switch inner := value[key].(type) {
				case map[string]any, []any:
					pending = append(pending, inner)
				case string:
					if !seen[inner] {
						seen[inner] = true

						if parsed := tryParse(inner); parsed != nil {
							pending = append(pending, parsed)
						}
					}
				}
			}
		}
	}

	if !(isQueued != nil && *isQueued || available != nil && !*available || subCode == "RESOURCE_LIMIT" ||
		code == "10605") {
		return nil
	}

	out := &queued{}

	switch {
	case retryAfter != nil:
		out.retryAfter = time.Duration(*retryAfter * float64(time.Second))
	case waitTime != nil:
		out.retryAfter = time.Duration(*waitTime * float64(time.Second))
	}

	return out
}

func tryParse(s string) any {
	s = strings.TrimSpace(s)
	if s == "" || s[0] != '{' && s[0] != '[' {
		return nil
	}

	var parsed any
	if json.Unmarshal([]byte(s), &parsed) != nil {
		return nil
	}

	return parsed
}

func firstString(current string, v any) string {
	if current != "" {
		return current
	}

	s, _ := v.(string)

	return strings.TrimSpace(s)
}

func firstBool(current *bool, v any) *bool {
	if current != nil {
		return current
	}

	switch value := v.(type) {
	case bool:
		return &value
	case string:
		if value == "true" || value == "false" {
			b := value == "true"

			return &b
		}
	}

	return nil
}

func firstNumber(current *float64, v any) *float64 {
	if current != nil {
		return current
	}

	switch value := v.(type) {
	case float64:
		return &value
	case string:
		if n, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
			return &n
		}
	}

	return nil
}
