package modelgateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
)

// The caller leaving (issues #1620 and #1621): a client of an HTTP route that goes away, or a caller of Complete
// inside the control plane, such as a listening search, that ends its call with its own deadline or cancel. A read of
// the provider's answer that this ends is not the provider's failure: the account does not rest, and its failures in
// a row are neither forgotten nor counted. Complete tries nothing more and records client_gone; a route answers and
// records as it did before (owner, 2026-12-01). A failure the provider sent before is still its own, whenever the
// caller leaves after it. CLIProxyAPI does the same (sdk/cliproxy/auth/conductor_cooldown.go
// isConnectionLifecycleError, a caller's cancel or deadline is no credential fault; conductor_stream.go records a
// stream's error after its context ended only for a cooldown the provider asked for, and its success only while the
// context is alive; conductor_execution.go returns the context's error and tries no other credential), and Bifrost
// allows no fallback after either (core/utils.go newBifrostCtxDoneError). An answer whose end event was passed on is
// complete, as the routes already record it ok (issue #635). The gateway sets no
// deadline of its own on a call's context: its limits on the provider's headers and on a silent stream end the
// provider's connection, not the context, so they stay the provider's. The one exception is a Bot's first event
// deadline (first_event.go), which cancels the context of its own attempt only: the adapter reads that as a caller
// that left, so nothing rests, as nothing rests after a timeout awaiting the headers, and the chat route moves on.

type inProcessKey struct{}

// withCaller marks ctx as that of a call of Complete.
func withCaller(ctx context.Context) context.Context {
	return context.WithValue(ctx, inProcessKey{}, true)
}

// inProcess says ctx is that of a call of Complete.
func inProcess(ctx context.Context) bool {
	marked, _ := ctx.Value(inProcessKey{}).(bool)

	return marked
}

// callerLeft says the read of a provider's answer ended because its caller left: the read failed while the caller's
// context has ended. A read that ended cleanly, or while the context is alive, such as on the gateway's own limits, is
// not the caller's.
func callerLeft(ctx context.Context, readErr error) bool {
	return readErr != nil && ctx.Err() != nil
}

// whenOpened runs opened, which forgets an account's failures in a row once it sent 200 (accountState.served), for
// an answer passed on as the provider sent it, once the answer is closed, unless the caller left before it was
// complete.
func whenOpened(ctx context.Context, resp *http.Response, opened func()) *http.Response {
	resp.Body = &openedBody{ReadCloser: resp.Body, opened: opened, left: func() bool { return ctx.Err() != nil }}

	return resp
}

// answerEnded says a relay wrote the whole frame of the event that completes the provider's answer to its client
// (response.completed or response.incomplete, message_stop, a finish reason or [DONE]), the provider having sent no
// failure: the answer was the provider's own, whenever its client closes after it, as the Codex CLI does once it reads
// response.completed (issue #1621, reviews of PR #1627). A client that leaves while that frame is written did not get
// the answer.
func answerEnded(body io.Reader) {
	if b, ok := body.(answerEnder); ok {
		b.answerEnded()
	}
}

// delivered flushes what a relay wrote to its client and says whether it reached the connection: a write may only
// fill net/http's buffer, and a connection the client closes fails at the flush, so a failed flush means the client
// did not get the end (review round 3 of PR #1627).
func delivered(w http.ResponseWriter) bool {
	return http.NewResponseController(w).Flush() == nil
}

// answerEnder is a provider's answer that can be told its end event was passed on: an answer passed on as it came,
// or one read through a translation of it (chatAsResponses).
type answerEnder interface{ answerEnded() }

// eventType is the type an event's JSON names, its "type" field: an end event is known by it, never by words its
// text may hold (review round 2 of PR #1627).
func eventType(payload []byte) string {
	var event struct {
		Type string `json:"type"`
	}

	_ = json.Unmarshal(payload, &event)

	return event.Type
}

// openedBody is a provider's 200 passed on as it came: closing it runs opened, unless the caller left before the
// answer was complete.
type openedBody struct {
	io.ReadCloser

	opened func()
	// left says the call's context has ended.
	left func() bool
	// complete says the answer was read to its end, or a relay passed on its end event (answerEnded). The read and the
	// close may run at once, a stream's idle watch closing the body (watchStreamIdle).
	complete atomic.Bool
	once     sync.Once
}

func (b *openedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.complete.Store(true)
	}

	return n, err
}

func (b *openedBody) answerEnded() { b.complete.Store(true) }

func (b *openedBody) Close() error {
	b.once.Do(func() {
		// A route stops reading once its client is gone, so a read that failed and one never finished are alike.
		if b.complete.Load() || !b.left() {
			b.opened()
		}
	})

	return b.ReadCloser.Close()
}
