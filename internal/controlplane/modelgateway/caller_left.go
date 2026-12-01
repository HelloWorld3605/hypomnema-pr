package modelgateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
)

// The caller leaving (issues #1620 and #1621): a client of an HTTP route that goes away, or a caller of Complete
// inside the control plane, such as a listening search, that ends its call with its own deadline or cancel. A read of
// the provider's answer that this ends is not the provider's failure: the account does not rest, its failures in a
// row are neither forgotten nor counted, nothing more is tried, and the call is recorded as client_gone. A failure the
// provider sent before is still its own, whenever the caller leaves after it. CLIProxyAPI does the same
// (sdk/cliproxy/auth/conductor_cooldown.go isConnectionLifecycleError, a caller's cancel or deadline is no credential
// fault; conductor_stream.go records a stream's error after its context ended only for a cooldown the provider asked
// for, and its success only while the context is alive; conductor_execution.go returns the context's error and tries
// no other credential), and Bifrost allows no fallback after either (core/utils.go newBifrostCtxDoneError). The
// gateway sets no deadline of its own on a call's context: its limits on the provider's headers and on a silent
// stream end the provider's connection, not the context, so they stay the provider's.

// callerLeft says the read of a provider's answer ended because its caller left: the read failed while the caller's
// context has ended. A read that ended cleanly, or while the context is alive, such as on the gateway's own limits, is
// not the caller's.
func callerLeft(ctx context.Context, readErr error) bool {
	return readErr != nil && ctx.Err() != nil
}

// whenOpened runs opened, which forgets an account's failures in a row once it sent 200 (accountState.served), for
// an answer passed on as the provider sent it, once the answer is closed, unless the caller left before it was read
// to its end.
func whenOpened(ctx context.Context, resp *http.Response, opened func()) *http.Response {
	resp.Body = &openedBody{ReadCloser: resp.Body, opened: opened, left: func() bool { return ctx.Err() != nil }}

	return resp
}

// openedBody is a provider's 200 passed on as it came: closing it runs opened, unless the caller left before it was
// read to its end.
type openedBody struct {
	io.ReadCloser

	opened func()
	// left says the call's context has ended; ended, that the answer was read to its end.
	left  func() bool
	ended bool
	once  sync.Once
}

func (b *openedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.ended = true
	}

	return n, err
}

func (b *openedBody) Close() error {
	b.once.Do(func() {
		// A route stops reading once its client is gone, so a read that failed and one never finished are alike.
		if b.ended || !b.left() {
			b.opened()
		}
	})

	return b.ReadCloser.Close()
}
