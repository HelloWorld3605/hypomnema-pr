package modelgateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/policyrefusal"
)

type streamIdle struct {
	timer   *time.Timer
	timeout time.Duration
	expired atomic.Bool
}

func watchStreamIdle(body io.Closer, timeout time.Duration) *streamIdle {
	idle := &streamIdle{timeout: timeout}
	idle.timer = time.AfterFunc(timeout, func() {
		idle.expired.Store(true)
		_ = body.Close()
	})

	return idle
}

func (idle *streamIdle) reset() {
	if idle.timer.Stop() {
		idle.timer.Reset(idle.timeout)
	}
}

func (idle *streamIdle) endReason(scanErr error, missingEnd string) string {
	idle.timer.Stop()

	if failure, ok := errors.AsType[upstreamStreamError](scanErr); ok {
		return string(failure)
	}

	if idle.expired.Load() {
		if idle.timeout%time.Minute == 0 {
			return fmt.Sprintf("no event for %dm", idle.timeout/time.Minute)
		}

		return "no event for " + idle.timeout.String()
	}

	return "upstream closed before " + missingEnd
}

type upstreamStreamError string

func (failure upstreamStreamError) Error() string { return string(failure) }

type eventError struct {
	Code    json.RawMessage `json:"code"`
	Type    string          `json:"type"`
	Message string          `json:"message"`
}

func streamEventError(payload []byte) string {
	failure, fallback, ok := streamEventFailure(payload)
	if !ok {
		return ""
	}

	code := failure.code()

	switch {
	case code != "" && failure.Message != "":
		return clip(code+": "+failure.Message, maxErrorText)
	case code != "":
		return clip(code, maxErrorText)
	case failure.Message != "":
		return clip(failure.Message, maxErrorText)
	default:
		return fallback
	}
}

// streamEventFailure is the error a stream's event carries: an "error" event's (OpenAI's and Anthropic's), a
// response.failed's, or a bare error frame's; false for any other event. fallback is what to say when it names
// nothing.
func streamEventFailure(payload []byte) (eventError, string, bool) {
	if !bytes.Contains(payload, []byte(`"error"`)) && !bytes.Contains(payload, []byte(`"response.failed"`)) {
		return eventError{}, "", false
	}

	var event struct {
		eventError
		Error    *eventError `json:"error"`
		Response struct {
			Error eventError `json:"error"`
		} `json:"response"`
	}

	if json.Unmarshal(payload, &event) != nil {
		return eventError{}, "", false
	}

	failure := event.eventError
	fallback := "upstream sent an error event"

	switch event.Type {
	case "response.failed":
		failure = event.Response.Error
		fallback = "upstream sent response.failed"
	case "", "error":
		if event.Error != nil {
			failure = *event.Error
		} else if event.Type == "" {
			return eventError{}, "", false
		} else {
			failure.Type = ""
		}
	default:
		return eventError{}, "", false
	}

	return failure, fallback, true
}

// code is the error's code, a string or a number, else its type.
func (e eventError) code() string {
	var code string
	if json.Unmarshal(e.Code, &code) != nil {
		var number int64
		if json.Unmarshal(e.Code, &number) == nil {
			code = string(e.Code)
		}
	}

	if code == "" {
		code = e.Type
	}

	return code
}

// notePolicyRefusal records on a usage row that a stream's event is the provider's refusal for its safety policy
// (issue #1413), read from the parsed event: its code or type, else the refusal words of its message. A refusal that
// carries only a code is one (Codex reads it so, codex-rs/codex-api/src/sse/responses.rs).
func notePolicyRefusal(record *Usage, payload []byte) {
	failure, _, ok := streamEventFailure(payload)
	if !ok {
		return
	}

	var code string
	_ = json.Unmarshal(failure.Code, &code)

	if policyrefusal.OfCodes(code, failure.Type) != policyrefusal.None ||
		policyrefusal.OfWords(failure.Message) != policyrefusal.None {
		record.Refusal = RefusalPolicy
	}
}

func noteStreamFailure(reason *string, payload []byte) {
	if *reason == "" {
		*reason = streamEventError(payload)
	}
}
