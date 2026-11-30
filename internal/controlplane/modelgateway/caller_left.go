package modelgateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
)

// The caller of Complete leaving (issue #1620). A caller inside the control plane, such as a listening search, ends
// its call with its own deadline or cancel. A read of the provider's answer that this ends is not the provider's
// failure: the account does not rest, its failures in a row are neither forgotten nor counted, nothing more is tried,
// and the call is recorded as client_gone. A failure the provider sent before is still its own, whenever the caller
// leaves after it. CLIProxyAPI does the same (sdk/cliproxy/auth/conductor_cooldown.go isConnectionLifecycleError, a
// caller's cancel or deadline is no credential fault; conductor_execution.go returns the context's error and tries no
// other credential), and Bifrost allows no fallback after either (core/utils.go newBifrostCtxDoneError). The HTTP
// routes keep their own behavior (owner, 2026-12-01): only Complete marks its context.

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

// callerLeft says the read of a provider's answer ended because the caller of Complete left: the read failed while
// the caller's context has ended. A read that ended cleanly, or while the context is alive, such as on the gateway's
// own limits, is not the caller's.
func callerLeft(ctx context.Context, readErr error) bool {
	return readErr != nil && inProcess(ctx) && ctx.Err() != nil
}

// whenOpened runs opened, which forgets an account's failures in a row once it sent 200 (accountState.served), for
// an answer passed on as the provider sent it: at once for a client's request, and for Complete once the answer is
// closed, unless its read ended because the caller left.
func whenOpened(ctx context.Context, resp *http.Response, opened func()) *http.Response {
	if !inProcess(ctx) {
		opened()

		return resp
	}

	resp.Body = &openedBody{
		ReadCloser: resp.Body, opened: opened, left: func(readErr error) bool { return callerLeft(ctx, readErr) },
	}

	return resp
}

// openedBody is a provider's 200 read by Complete: closing it runs opened, unless its read ended because the caller
// left.
type openedBody struct {
	io.ReadCloser

	opened func()
	// left is callerLeft for the call's context.
	left    func(readErr error) bool
	readErr error
	once    sync.Once
}

func (b *openedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.readErr = err
	}

	return n, err
}

func (b *openedBody) Close() error {
	b.once.Do(func() {
		if !b.left(b.readErr) {
			b.opened()
		}
	})

	return b.ReadCloser.Close()
}
