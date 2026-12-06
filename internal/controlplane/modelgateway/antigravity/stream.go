package antigravity

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/cloudcode"
)

// The backend answers with a stream of Gemini chunks, each wrapped as
// {"response": …}. Stream turns them into chat completion chunks as they
// come and keeps the whole answer for a client that did not ask for a stream.
// It follows 9router-go's TranslateGeminiChunkToOpenAI
// (internal/translator/gemini.go) and CLIProxyAPI's
// ConvertAntigravityResponseToOpenAI, whose usage counts include the thought
// tokens.

// Reasons an account or a model cannot be used, as the backend names them.
const (
	ReasonQuotaExhausted = "QUOTA_EXHAUSTED"
	ReasonRateLimited    = "RATE_LIMIT_EXCEEDED"
	ReasonNoCapacity     = "MODEL_CAPACITY_EXHAUSTED"
	// ReasonTermsViolation says Google has suspended the account.
	ReasonTermsViolation = "TOS_VIOLATION"
	// ReasonVerification says Google wants the account verified first.
	ReasonVerification = "VALIDATION_REQUIRED"
)

// Failure is an error of the backend, from a refused request or from inside
// a stream.
type Failure struct {
	// Status is the HTTP status the error stands for.
	Status  int
	Code    string
	Message string
	// Reason is the backend's own word for it, when it gave one.
	Reason string
	// RetryAfter is how long the backend asks to wait; zero when it did not say.
	RetryAfter time.Duration
	// URL is where Google sends the owner: to verify the account, or to appeal.
	URL string
	// ValidationURL is the validation_url of the detail whose reason is
	// VALIDATION_REQUIRED, and nothing else: the link the owner verifies the
	// account at (issue #822). Empty when that detail names none.
	ValidationURL string
	// Empty says the answer ended with no text and no tool call: nothing the client can use, and worth sending again
	// on the same account (issue #2223).
	Empty bool
	// UntypedDenial says a legacy detail named a policy reason with no
	// google.rpc.ErrorInfo type: the refusal stops the request and changes
	// nothing of the account (issue #1841).
	UntypedDenial bool
}

// Usage counts the tokens of one answer, in the chat format's names.
type Usage struct {
	PromptTokens        int64          `json:"prompt_tokens"`
	CompletionTokens    int64          `json:"completion_tokens"`
	TotalTokens         int64          `json:"total_tokens"`
	PromptTokensDetails *promptDetails `json:"prompt_tokens_details,omitempty"`
	CompletionDetails   *outputDetails `json:"completion_tokens_details,omitempty"`
}

type promptDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

type outputDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens"`
}

type toolCall struct {
	id, name, arguments string
}

// Stream translates one answer of the backend.
type Stream struct {
	id      string
	created int64
	model   string
	names   Names

	roleSent  bool
	calls     []toolCall
	content   strings.Builder
	reasoning strings.Builder
	finish    string
	usage     *Usage
	failure   *Failure

	// keep is told the thought signature of each tool call; lastSignature is the last signature of the answer, which
	// a call that has none of its own takes (issue #2223).
	keep          func(callID, signature string)
	lastSignature string
}

// KeepSignatures has the stream tell keep the thought signature of each tool call it reads.
func (s *Stream) KeepSignatures(keep func(callID, signature string)) { s.keep = keep }

// NewStream returns a translator for one answer. id, created and model are
// what the chunks carry; names maps function names back to the client's.
func NewStream(id string, created int64, model string, names Names) *Stream {
	return &Stream{id: id, created: created, model: model, names: names}
}

// Finished reports whether the backend ended the answer.
func (s *Stream) Finished() bool { return s.finish != "" }

// Failed returns the error the backend reported, or nil.
func (s *Stream) Failed() *Failure { return s.failure }

type chunk struct {
	Response *struct {
		Candidates []struct {
			Content struct {
				Parts []part `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata *struct {
			Prompt     int64 `json:"promptTokenCount"`
			Candidates int64 `json:"candidatesTokenCount"`
			Thoughts   int64 `json:"thoughtsTokenCount"`
			Cached     int64 `json:"cachedContentTokenCount"`
			Total      int64 `json:"totalTokenCount"`
		} `json:"usageMetadata"`
		Error json.RawMessage `json:"error"`
	} `json:"response"`
	Error json.RawMessage `json:"error"`
}

type part struct {
	Text             string `json:"text"`
	Thought          bool   `json:"thought"`
	ThoughtSignature string `json:"thoughtSignature"`
	FunctionCall     *struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"functionCall"`
}

// Event takes the data of one server-sent event and returns the chat chunks
// it stands for, each as JSON. The chunk that carries the backend's finish
// reason gives the chunk with ours and then the one with the usage.
func (s *Stream) Event(data []byte) [][]byte {
	var ev chunk
	if json.Unmarshal(data, &ev) != nil || s.Finished() || s.failure != nil {
		return nil
	}

	if len(ev.Error) > 0 && string(ev.Error) != "null" {
		s.failure = failureOf(ev.Error, 0)

		return nil
	}

	if ev.Response == nil {
		return nil
	}

	// An error may ride inside the response envelope too (CLIProxyAPI reads
	// both error and response.error, extractAntigravityInBandError).
	if len(ev.Response.Error) > 0 && string(ev.Response.Error) != "null" {
		s.failure = failureOf(ev.Response.Error, 0)

		return nil
	}

	var out [][]byte

	reason := ""

	for _, candidate := range ev.Response.Candidates {
		for _, p := range candidate.Content.Parts {
			if p.ThoughtSignature != "" && p.FunctionCall == nil {
				s.lastSignature = p.ThoughtSignature
			}

			switch {
			case p.FunctionCall != nil:
				out = append(out, s.call(p)...)
			case p.Text == "":
				// A part with only a signature says nothing to the client.
			case p.Thought:
				s.reasoning.WriteString(p.Text)
				out = append(out, s.chunk(object{"reasoning_content": p.Text}, ""))
			default:
				s.content.WriteString(p.Text)
				out = append(out, s.chunk(object{"content": p.Text}, ""))
			}
		}

		if candidate.FinishReason != "" {
			reason = candidate.FinishReason
		}
	}

	if u := ev.Response.UsageMetadata; u != nil {
		s.usage = &Usage{
			PromptTokens: u.Prompt, CompletionTokens: u.Candidates + u.Thoughts, TotalTokens: u.Total,
		}
		if s.usage.TotalTokens == 0 {
			s.usage.TotalTokens = s.usage.PromptTokens + s.usage.CompletionTokens
		}

		if u.Cached > 0 {
			s.usage.PromptTokensDetails = &promptDetails{CachedTokens: u.Cached}
		}

		if u.Thoughts > 0 {
			s.usage.CompletionDetails = &outputDetails{ReasoningTokens: u.Thoughts}
		}
	}

	if reason == "" {
		return out
	}

	if s.empty(reason) {
		// Nothing to show, or a call Gemini could not form: a failure the gateway may send again, not a stop with no
		// answer (CLIProxyAPI, internal/runtime/executor/helps/gemini_zero_output.go:39-46,321-336).
		s.failure = &Failure{
			Status: http.StatusBadGateway, Code: "upstream_empty_answer", Empty: true,
			Message: "Antigravity ended its answer with no output (" + reason + ")",
		}

		return out
	}

	s.finish = finishReason(reason, len(s.calls) > 0)
	out = append(out, s.chunk(object{}, s.finish))

	if s.usage != nil {
		out = append(out, mustJSON(object{
			"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model,
			"choices": []any{}, "usage": s.usage,
		}))
	}

	return out
}

// call is one whole tool call: the backend sends a call with its arguments
// complete, so the chunk that opens it also carries them.
func (s *Stream) call(p part) [][]byte {
	arguments := string(p.FunctionCall.Args)
	if arguments == "" || arguments == "null" {
		arguments = "{}"
	}

	id := p.FunctionCall.ID
	if id == "" {
		id = fmt.Sprintf("call_%s_%d", s.id, len(s.calls))
	}

	// A call without its own signature takes the last one of the answer (9router-go,
	// internal/translator/gemini_response.go:52-59).
	signature := p.ThoughtSignature
	if signature == "" {
		signature = s.lastSignature
	} else {
		s.lastSignature = signature
	}

	if signature != "" && s.keep != nil {
		s.keep(id, signature)
	}

	c := toolCall{id: id, name: s.names.Original(p.FunctionCall.Name), arguments: arguments}
	s.calls = append(s.calls, c)

	return [][]byte{s.chunk(object{"tool_calls": []object{{
		"index": len(s.calls) - 1, "id": c.id, "type": "function",
		"function": object{"name": c.name, "arguments": c.arguments},
	}}}, "")}
}

// empty says an answer that ends for reason gave the client no text and no tool call, for a malformed call or any
// reason but the output limit and the safety ones, which the client is told as they are (CLIProxyAPI,
// gemini_zero_output.go:39-46,200-205 for the malformed reasons, :321-336 for an answer with no output).
func (s *Stream) empty(reason string) bool {
	if len(s.calls) > 0 || strings.TrimSpace(s.content.String()) != "" {
		return false
	}

	switch reason {
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "MALFORMED_RESPONSE":
		return true
	}

	return finishReason(reason, false) == "stop"
}

// finishReason says the backend's reason in OpenAI's words.
func finishReason(reason string, called bool) string {
	switch {
	case called:
		return "tool_calls"
	case reason == "MAX_TOKENS":
		return "length"
	case reason == "SAFETY" || reason == "RECITATION" || reason == "BLOCKLIST" || reason == "PROHIBITED_CONTENT" ||
		reason == "SPII" || reason == "IMAGE_SAFETY":
		return "content_filter"
	default:
		return "stop"
	}
}

func (s *Stream) chunk(delta object, finish string) []byte {
	if !s.roleSent {
		delta["role"] = "assistant"
		s.roleSent = true
	}

	choice := object{"index": 0, "delta": delta, "finish_reason": nil}
	if finish != "" {
		choice["finish_reason"] = finish
	}

	return mustJSON(object{
		"id": s.id, "object": "chat.completion.chunk", "created": s.created, "model": s.model,
		"choices": []any{choice},
	})
}

// Completion is the whole answer as one chat completion, for a client that
// did not ask for a stream. It is meaningful once the stream has finished.
func (s *Stream) Completion() []byte {
	message := object{"role": "assistant", "content": nil}
	if s.content.Len() > 0 {
		message["content"] = s.content.String()
	}

	if s.reasoning.Len() > 0 {
		message["reasoning_content"] = s.reasoning.String()
	}

	if len(s.calls) > 0 {
		calls := make([]object, 0, len(s.calls))
		for _, c := range s.calls {
			calls = append(calls, object{
				"id": c.id, "type": "function", "function": object{"name": c.name, "arguments": c.arguments},
			})
		}

		message["tool_calls"] = calls
	}

	answer := object{
		"id": s.id, "object": "chat.completion", "created": s.created, "model": s.model,
		"choices": []any{object{"index": 0, "message": message, "finish_reason": s.finish}},
	}
	if s.usage != nil {
		answer["usage"] = s.usage
	}

	return mustJSON(answer)
}

// ParseFailure reads the body of a refused request. status is the HTTP status
// it came with.
func ParseFailure(status int, body []byte) *Failure {
	var envelope struct {
		Error    json.RawMessage `json:"error"`
		Response *struct {
			Error json.RawMessage `json:"error"`
		} `json:"response"`
		Details json.RawMessage `json:"details"`
	}

	if json.Unmarshal(body, &envelope) != nil {
		return &Failure{Status: status, Code: "upstream_error", Message: "the model's provider refused the request"}
	}

	// The error may be wrapped in response.error (an in-stream frame or a
	// wrapped 403), or be the body itself with its details at the top level,
	// as CLIProxyAPI reads all three shapes (internal/auth/antigravity/
	// google_error_info.go, VisitGoogleRPCErrorInfo).
	raw := envelope.Error
	if len(raw) == 0 && envelope.Response != nil {
		raw = envelope.Response.Error
	}
	if len(raw) == 0 || string(raw) == "null" {
		if len(envelope.Details) == 0 {
			return &Failure{Status: status, Code: "upstream_error", Message: "the model's provider refused the request"}
		}

		raw = body
	}

	f := failureOf(raw, status)
	if string(raw) != string(body) {
		applyDetails(f, topLevelDetails(envelope.Details))
	}

	return f
}

// detail is one google.rpc error detail, typed or a legacy reason-only one.
type detail struct {
	Type       string         `json:"@type"`
	Reason     string         `json:"reason"`
	RetryDelay string         `json:"retryDelay"`
	Metadata   map[string]any `json:"metadata"`
	Links      []struct {
		URL string `json:"url"`
	} `json:"links"`
}

// failureOf reads a Google API error: its status word, its message, and in its
// details the reason, the wait asked for and a link for the owner (Google's
// Gemini CLI, utils/googleQuotaErrors.ts and utils/errors.ts).
//
// A TOS_VIOLATION counts only as a typed google.rpc.ErrorInfo detail, which
// carries the appeal link; a legacy detail with the reason and no type only
// stops the request and changes nothing of the account, as CLIProxyAPI reads
// one (internal/runtime/executor/antigravity_executor_credits.go,
// parseAntigravityTOSViolationForStatus).
func failureOf(raw json.RawMessage, status int) *Failure {
	var parsed struct {
		Code     int             `json:"code"`
		Message  string          `json:"message"`
		Status   string          `json:"status"`
		Details  json.RawMessage `json:"details"`
		Response *struct {
			Error json.RawMessage `json:"error"`
		} `json:"response"`
	}

	_ = json.Unmarshal(raw, &parsed)

	f := &Failure{Status: status, Code: strings.ToLower(parsed.Status), Message: parsed.Message}
	if f.Status == 0 {
		f.Status = parsed.Code
	}

	if f.Status < 400 || f.Status > 599 {
		f.Status = http.StatusBadGateway
	}

	if f.Code == "" {
		f.Code = "upstream_error"
	}

	if f.Message == "" {
		f.Message = "the model's provider reported an error"
	}

	applyDetails(f, topLevelDetails(parsed.Details))

	if parsed.Response != nil && len(parsed.Response.Error) > 0 && string(parsed.Response.Error) != "null" {
		mergeFailure(f, failureOf(parsed.Response.Error, 0))
	}

	// 9router-go knows a suspended account by this sentence when no reason is
	// given; without a typed detail it is a legacy refusal, which stops the
	// request without changing the account (CLIProxyAPI).
	if f.Reason == "" && f.Status == http.StatusForbidden && !f.UntypedDenial &&
		strings.Contains(strings.ToLower(f.Message), "disabled in this account for violation") {
		f.UntypedDenial = true
	}

	return f
}

// topLevelDetails reads a details array; an absent or malformed one names none.
func topLevelDetails(raw json.RawMessage) []detail {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}

	var details []detail
	_ = json.Unmarshal(raw, &details)

	return details
}

// applyDetails reads google.rpc details into f: the reason, the wait asked
// for, the verification or appeal link, and, for a legacy TOS_VIOLATION
// detail, that the refusal is the request's.
func applyDetails(f *Failure, details []detail) {
	// help is the first official Google link of a Help detail.
	var help string

	wording := verificationWording(f.Message)
	for _, d := range details {
		if verificationWording(d.Reason) {
			wording = true
		}
	}

	for _, d := range details {
		reason := strings.ToUpper(strings.TrimSpace(d.Reason))
		typed := d.Type == "type.googleapis.com/google.rpc.ErrorInfo"

		for _, wait := range []string{d.RetryDelay, metaString(d.Metadata, "quotaResetDelay")} {
			if delay, err := time.ParseDuration(wait); err == nil && delay > f.RetryAfter {
				f.RetryAfter = delay
			}
		}

		switch reason {
		case ReasonTermsViolation:
			if f.Status != http.StatusForbidden {
				continue
			}

			if !typed {
				// A legacy denial proves the refusal only; its metadata is not trusted (CLIProxyAPI).
				f.UntypedDenial = true

				continue
			}

			if f.Reason == "" {
				f.Reason = ReasonTermsViolation
			}

			if f.URL == "" {
				f.URL = googleLink(d.Metadata, "appeal_url", "appealUrl")
			}
		case ReasonVerification:
			if f.Status != http.StatusForbidden {
				continue
			}

			// CLIProxyAPI takes VALIDATION_REQUIRED by its reason alone, typed or not
			// (sdk/cliproxy/auth/conductor_home.go, isAntigravityValidationRequiredError).
			if f.Reason == "" {
				f.Reason = ReasonVerification
			}

			if f.ValidationURL == "" {
				f.ValidationURL = googleLink(d.Metadata, "validation_url", "validationUrl")
			}

			if f.URL == "" {
				f.URL = googleLink(d.Metadata, "validation_url", "validationUrl", "appeal_url", "appealUrl")
			}
		default:
			if reason != "" && f.Reason == "" {
				f.Reason = d.Reason
			}

			if f.URL == "" {
				f.URL = googleLink(d.Metadata, "validation_url", "validationUrl", "appeal_url", "appealUrl")
			}
		}

		// Help links are generic, so only a verification challenge trusts them (OmniRoute).
		if wording {
			for _, link := range d.Links {
				if url, ok := cloudcode.VerificationURL(link.URL); ok {
					if f.URL == "" {
						f.URL = url
					}

					if help == "" {
						help = url
					}
				}
			}
		}
	}

	// A VALIDATION_REQUIRED whose own metadata names no link is verified at the
	// official link of its google.rpc.Help detail (OmniRoute,
	// tests/unit/antigravity-verification-url.test.ts:38-57; review of PR #1862).
	if f.Reason == ReasonVerification && f.ValidationURL == "" {
		f.ValidationURL = help
	}
}

// mergeFailure fills what f lacks from a wrapped inner error.
func mergeFailure(f, inner *Failure) {
	if f.Reason == "" {
		f.Reason = inner.Reason
	}

	if f.URL == "" {
		f.URL = inner.URL
	}

	if f.ValidationURL == "" {
		f.ValidationURL = inner.ValidationURL
	}

	if inner.RetryAfter > f.RetryAfter {
		f.RetryAfter = inner.RetryAfter
	}

	if inner.UntypedDenial {
		f.UntypedDenial = true
	}

	if f.Code == "upstream_error" && inner.Code != "" {
		f.Code = inner.Code
	}

	if f.Message == "" || f.Message == "the model's provider reported an error" {
		f.Message = inner.Message
	}
}

func metaString(metadata map[string]any, key string) string {
	value, _ := metadata[key].(string)

	return value
}

// googleLink is the first of keys whose value is an official Google
// verification or appeal page; empty for none.
func googleLink(metadata map[string]any, keys ...string) string {
	for _, key := range keys {
		if url, ok := cloudcode.VerificationURL(metaString(metadata, key)); ok {
			return url
		}
	}

	return ""
}

// verificationWording says the text reads as a verification or appeal
// challenge, which is when a generic help link may be shown (OmniRoute's
// VERIFICATION_WORDING).
func verificationWording(text string) bool {
	lowered := strings.ToLower(text)

	for _, word := range []string{"validation", "verif", "appeal", "tos_violation", "violation of terms"} {
		if strings.Contains(lowered, word) {
			return true
		}
	}

	return false
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte(`{}`)
	}

	return b
}
