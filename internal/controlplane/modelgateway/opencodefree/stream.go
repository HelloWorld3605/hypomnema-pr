package opencodefree

import (
	"bytes"
	"encoding/json"
	"strings"
)

// Stream reads a free model's chat stream for the caller (decisions 6 and 7 of issue #1706). A call to a CLI tool the
// gateway declared on its own (Body's injected) is dropped, as OmniRoute's opencodeInjectedToolFilter.ts does: the
// caller's own calls keep their order and are numbered again from 0, a call's deltas are held until its name says
// whose it is, a call that never gets a name is dropped, and a `tool_calls` finish with none of the caller's calls
// left becomes `stop`. The finish chunk is held until the usage that follows it, or the stream's end, so the caller
// gets both. Completion is the answer as one chat completion, for a caller that asked for JSON (OmniRoute
// rebuildJsonFromForcedStream; this gateway's translated.go reads the stream into it).
type Stream struct {
	injected map[string]bool
	// names is each upstream call index's function name once known; kept, the index the caller sees for each of
	// the caller's calls; pending, the deltas of a call whose name is not known yet.
	names   map[int]string
	kept    map[int]int
	pending map[int][]map[string]any

	// held is the finish chunk, kept back until the usage after it or the stream's end.
	held   []byte
	done   bool
	failed string

	// What Completion is made of.
	id, model string
	created   json.Number
	text      strings.Builder
	reason    strings.Builder
	calls     []*toolCall
	finish    string
	usage     json.RawMessage
}

type toolCall struct {
	id, name string
	args     strings.Builder
}

// NewStream starts reading an answer whose request declared injected, the CLI tools the caller did not.
func NewStream(injected []string) *Stream {
	set := make(map[string]bool, len(injected))
	for _, name := range injected {
		set[name] = true
	}

	return &Stream{
		injected: set, names: map[int]string{}, kept: map[int]int{}, pending: map[int][]map[string]any{},
	}
}

// Finished says the answer ended: its finish and usage were read, or the stream's end mark.
func (s *Stream) Finished() bool { return s.done }

// Failed says the stream carried an error.
func (s *Stream) Failed() bool { return s.failed != "" }

// Failure is the message of the error the stream carried; empty when none.
func (s *Stream) Failure() string { return s.failed }

// Event takes one event's data and returns the chunks to give the caller, none for a chunk that only called an
// injected tool or a finish held back.
func (s *Stream) Event(data []byte) [][]byte {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil
	}

	if string(data) == "[DONE]" {
		s.done = true

		return s.release()
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	var chunk map[string]any
	if decoder.Decode(&chunk) != nil || chunk == nil {
		// Not JSON: passed on as it came (OmniRoute keeps the line).
		return [][]byte{data}
	}

	if failure, ok := chunk["error"]; ok && failure != nil {
		s.failed = errorMessage(failure)

		return nil
	}

	s.note(chunk)

	hadCalls, finished := s.rewrite(chunk)

	usage, hasUsage := chunk["usage"]
	hasUsage = hasUsage && usage != nil
	if hasUsage {
		s.usage, _ = json.Marshal(usage) //nolint:errchkjson // decoded JSON encodes again
	}

	if hadCalls && emptyDelta(chunk) && !hasUsage {
		// Only calls to injected tools, or deltas held for a name: nothing for the caller.
		return nil
	}

	out, err := json.Marshal(chunk)
	if err != nil {
		return nil
	}

	switch {
	case finished && hasUsage:
		s.done = true

		return [][]byte{out}
	case finished:
		s.held = out

		return nil
	case hasUsage && s.held != nil:
		s.done = true

		return append(s.release(), out)
	default:
		return [][]byte{out}
	}
}

// release gives the held finish chunk, once.
func (s *Stream) release() [][]byte {
	if s.held == nil {
		return nil
	}

	out := [][]byte{s.held}
	s.held = nil

	return out
}

// note keeps the chunk's id, model and time for Completion.
func (s *Stream) note(chunk map[string]any) {
	if id, ok := chunk["id"].(string); ok && s.id == "" {
		s.id = id
	}

	if model, ok := chunk["model"].(string); ok && s.model == "" {
		s.model = model
	}

	if created, ok := chunk["created"].(json.Number); ok && s.created == "" {
		s.created = created
	}
}

// rewrite drops the injected calls of each choice's delta and reads what the caller gets for Completion. hadCalls
// says a delta carried calls; finished, that a choice ended.
func (s *Stream) rewrite(chunk map[string]any) (hadCalls, finished bool) {
	choices, _ := chunk["choices"].([]any)

	for _, c := range choices {
		choice, ok := c.(map[string]any)
		if !ok {
			continue
		}

		if delta, ok := choice["delta"].(map[string]any); ok {
			if text, ok := delta["content"].(string); ok {
				s.text.WriteString(text)
			}

			for _, field := range []string{"reasoning_content", "reasoning"} {
				if text, ok := delta[field].(string); ok {
					s.reason.WriteString(text)

					break
				}
			}

			if calls, ok := delta["tool_calls"].([]any); ok {
				hadCalls = true

				var kept []any
				for _, call := range calls {
					kept = append(kept, s.route(call)...)
				}

				if len(kept) > 0 {
					delta["tool_calls"] = kept
				} else {
					delete(delta, "tool_calls")
				}
			}
		}

		if reason, ok := choice["finish_reason"].(string); ok && reason != "" {
			if reason == "tool_calls" && len(s.kept) == 0 {
				reason = "stop"
				choice["finish_reason"] = reason
			}

			s.finish, finished = reason, true
		}
	}

	return hadCalls, finished
}

// route decides one tool call delta: the deltas to give (those held for it first), or none for an injected call or
// one whose name is not known yet (OmniRoute routeToolCall).
func (s *Stream) route(raw any) []any {
	call, ok := raw.(map[string]any)
	if !ok {
		return nil
	}

	index := 0
	if n, ok := call["index"].(json.Number); ok {
		if v, err := n.Int64(); err == nil {
			index = int(v)
		}
	}

	if fn, ok := call["function"].(map[string]any); ok {
		if name, ok := fn["name"].(string); ok && name != "" {
			s.names[index] = name
		}
	}

	name, known := s.names[index]
	if !known {
		s.pending[index] = append(s.pending[index], call)

		return nil
	}

	if s.injected[name] {
		delete(s.pending, index)

		return nil
	}

	out, seen := s.kept[index]
	if !seen {
		out = len(s.kept)
		s.kept[index] = out
		s.calls = append(s.calls, &toolCall{})
	}

	deltas := append(s.pending[index], call)
	delete(s.pending, index)

	given := make([]any, 0, len(deltas))
	for _, delta := range deltas {
		delta["index"] = out
		s.gather(s.calls[out], delta)
		given = append(given, delta)
	}

	return given
}

// gather adds one of the caller's call deltas to its call for Completion.
func (s *Stream) gather(call *toolCall, delta map[string]any) {
	if id, ok := delta["id"].(string); ok && id != "" {
		call.id = id
	}

	fn, ok := delta["function"].(map[string]any)
	if !ok {
		return
	}

	if name, ok := fn["name"].(string); ok && name != "" {
		call.name = name
	}

	if args, ok := fn["arguments"].(string); ok {
		call.args.WriteString(args)
	}
}

// emptyDelta says the chunk is one choice that says nothing: no delta field and no finish (OmniRoute's emptyDelta).
func emptyDelta(chunk map[string]any) bool {
	choices, _ := chunk["choices"].([]any)
	if len(choices) != 1 {
		return false
	}

	choice, ok := choices[0].(map[string]any)
	if !ok || choice["finish_reason"] != nil {
		return false
	}

	delta, _ := choice["delta"].(map[string]any)
	for key, value := range delta {
		if key == "role" || value == nil {
			continue
		}

		return false
	}

	return true
}

// errorMessage is the message of a stream's error, whatever its shape.
func errorMessage(failure any) string {
	switch f := failure.(type) {
	case string:
		return f
	case map[string]any:
		if message, ok := f["message"].(string); ok && message != "" {
			return message
		}
	}

	out, _ := json.Marshal(failure) //nolint:errchkjson // decoded JSON encodes again

	return string(out)
}

// Completion is the whole answer as one chat completion, for a caller that did not ask for a stream (decision 7).
func (s *Stream) Completion() []byte {
	message := map[string]any{"role": "assistant", "content": nil}
	if s.text.Len() > 0 {
		message["content"] = s.text.String()
	}

	if s.reason.Len() > 0 {
		message["reasoning_content"] = s.reason.String()
	}

	if len(s.calls) > 0 {
		calls := make([]any, 0, len(s.calls))
		for i, call := range s.calls {
			args := call.args.String()
			if args == "" {
				args = "{}"
			}

			calls = append(calls, map[string]any{
				"index": i, "id": call.id, "type": "function",
				"function": map[string]any{"name": call.name, "arguments": args},
			})
		}

		message["tool_calls"] = calls
	}

	finish := s.finish
	if finish == "" {
		finish = "stop"
	}

	body := map[string]any{
		"id": s.id, "object": "chat.completion", "model": s.model,
		"choices": []any{map[string]any{"index": 0, "message": message, "finish_reason": finish}},
	}

	if s.created != "" {
		body["created"] = s.created
	}

	if len(s.usage) > 0 {
		body["usage"] = s.usage
	}

	out, _ := json.Marshal(body) //nolint:errchkjson // maps of simple values

	return out
}
