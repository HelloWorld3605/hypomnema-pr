package modelgateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Any streamed attempt that has a later one, another target of its model or a later Bot fallback, waits at most
// firstEventTimeout for its first event (issues #1550, part 2, and #1916). A provider that is silent that long is cut,
// its request canceled, and the next attempt is tried; the last attempt is never cut and runs to an answer. Bifrost
// gives every attempt but the last a first-token deadline, armed before the provider dials and over the header wait and
// the first chunk, on streams only (core/bifrost.go:6398-6408, docs/providers/routing-rules.mdx:821-825); OpenClaw's
// tighter fallback-chain timeout is 60 s (src/agents/embedded-agent-runner/run/llm-idle-timeout.ts:42-44,
// CRON_LLM_IDLE_TIMEOUT_MS) and 9router-go's fast first-event budget is 60 s (internal/proxy/stall.go:28-30,
// FlashFirstEventTimeout). Once the first event is passed on, nothing changes model: the stream's idle limit
// (DefaultStreamIdleTimeout) is all that ends it.

// firstEventTimeout is how long a streamed attempt with a later target or fallback waits for its first event. It is
// not a setting.
const firstEventTimeout = 60 * time.Second

// errNoFirstEvent is an attempt cut at its first event deadline. It is a network failure of the attempt
// (chatTransportError), so it moves on and rests no account, as a timeout awaiting the provider's headers does:
// Bifrost relabels a cut attempt as its ttft_timeout and runs the next fallback (core/bifrost.go:7249-7274), and
// LiteLLM's stream_timeout is a timeout of the call (litellm/main.py:815-819).
var errNoFirstEvent = errors.New("no first event")

// firstEvent is one attempt's first event deadline: its context, canceled when the deadline passes or the attempt's
// answer is closed, and the answer's body, closed when the deadline passes.
type firstEvent struct {
	cancel  context.CancelFunc
	timeout time.Duration
	timer   *time.Timer

	mu    sync.Mutex
	state firstEventState
	body  io.Closer
}

type firstEventState int

const (
	firstEventArmed firstEventState = iota
	firstEventFired
	firstEventDisarmed
)

type firstEventKey struct{}

// awaitFirstEvent arms a first event deadline for an attempt made under ctx, and returns the attempt's context.
func awaitFirstEvent(ctx context.Context, timeout time.Duration) (context.Context, *firstEvent) {
	attempt, cancel := context.WithCancel(ctx)
	f := &firstEvent{cancel: cancel, timeout: timeout}
	f.timer = time.AfterFunc(timeout, f.fire)

	return context.WithValue(attempt, firstEventKey{}, f), f
}

// noteFirstEvent tells the attempt's deadline, if it has one, that the provider sent its first data frame. An
// adapter that reads the provider's stream before it returns (translated.go) calls it on the first frame it reads,
// such as Claude's message_start or Codex's response.created, whether or not that frame gives a chunk to translate.
func noteFirstEvent(ctx context.Context) {
	if f, ok := ctx.Value(firstEventKey{}).(*firstEvent); ok {
		f.disarm()
	}
}

// fire cuts the attempt: its request is canceled upstream and a body already open is closed, which ends a read
// blocked in it, as watchStreamIdle ends a silent stream.
func (f *firstEvent) fire() {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.state != firstEventArmed {
		return
	}

	f.state = firstEventFired
	f.cancel()

	if f.body != nil {
		_ = f.body.Close()
	}
}

// disarm ends the deadline; false when it passed first.
func (f *firstEvent) disarm() bool {
	f.timer.Stop()

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.state == firstEventFired {
		return false
	}

	f.state = firstEventDisarmed

	return true
}

// abandon ends the attempt without an answer to keep.
func (f *firstEvent) abandon(resp *http.Response) {
	f.disarm()
	f.cancel()

	if resp != nil {
		_ = resp.Body.Close()
	}
}

// missed is the error of an attempt cut at its deadline.
func (f *firstEvent) missed() error {
	return &chatTransportError{error: errNoFirstEvent, reason: "no first event for " + durationWords(f.timeout)}
}

// wait reads the attempt's answer up to its first event: the first data frame of a stream, as OpenClaw counts any
// first stream event (a translated stream has it when its adapter returns), or the headers of any other answer. It returns the answer with what it read put back, or
// errNoFirstEvent when the deadline passed first. The attempt's context lives until the answer is closed.
func (f *firstEvent) wait(resp *http.Response, err error) (*http.Response, error) {
	if err != nil || resp == nil {
		fired := !f.disarm()
		f.abandon(resp)

		if fired {
			return nil, f.missed()
		}

		return resp, err
	}

	f.mu.Lock()
	if f.state == firstEventFired {
		f.mu.Unlock()
		f.abandon(resp)

		return nil, f.missed()
	}

	f.body = resp.Body
	f.mu.Unlock()

	body := &attemptBody{Reader: resp.Body, body: resp.Body, cancel: f.cancel}
	resp.Body = body

	_, read := body.body.(firstEventRead)
	if !read && resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices &&
		strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		body.Reader = untilFirstData(body.body)
	}

	if !f.disarm() {
		_ = resp.Body.Close()

		return nil, f.missed()
	}

	return resp, nil
}

// firstEventRead is an answer whose adapter returned it only once the provider's first event came: a translated
// stream (translated.go). It is not read ahead: its first chunk is held until the relay reads it, and what its
// translation notes on the request's record is noted after the reply was chosen, as before.
type firstEventRead interface{ firstEventRead() }

// untilFirstData reads a stream up to and including its first data line and returns a reader of the whole stream:
// what was read, then the rest. A read that fails before ends the returned reader with the same error.
func untilFirstData(body io.Reader) io.Reader {
	lines := bufio.NewReader(body)

	var read bytes.Buffer

	for {
		line, err := lines.ReadBytes('\n')
		read.Write(line)

		switch {
		case err == nil && bytes.HasPrefix(line, []byte("data:")):
			return io.MultiReader(&read, lines)
		case errors.Is(err, io.EOF):
			return &read
		case err != nil:
			return io.MultiReader(&read, failedReader{err})
		}
	}
}

type failedReader struct{ err error }

func (r failedReader) Read([]byte) (int, error) { return 0, r.err }

// attemptBody is an answer read under a first event deadline: closing it closes the provider's body and ends the
// attempt's context.
type attemptBody struct {
	io.Reader

	body   io.ReadCloser
	cancel context.CancelFunc
}

func (b *attemptBody) Close() error {
	err := b.body.Close()
	b.cancel()

	return err
}

// answerEnded passes on to the provider's body that its end event reached the client (caller_left.go).
func (b *attemptBody) answerEnded() { answerEnded(b.body) }

// durationWords writes a limit in whole minutes when it is, as "2m".
func durationWords(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", d/time.Minute)
	}

	return d.String()
}
