package modelgateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
)

// A built-in provider answers in its own event stream, which its adapter
// translates. translated is the part every such adapter shares: reading the
// events, deciding when the client can be promised an answer, and giving the
// answer as OpenAI's stream or as one completion.

// translation is one answer being translated; the adapter's package does the
// translating.
type translation struct {
	// event takes one event's data and returns the chat chunks it stands for.
	event func(data []byte) [][]byte
	// finished says the provider ended the answer; failed, that it reported
	// an error inside the stream.
	finished func() bool
	failed   func() bool
	// completion is the whole answer as one chat completion.
	completion func() []byte
	// refusal is the answer for a stream that failed or ended early before
	// anything was shown. With rest, the failure is the provider's, and it also
	// does what the failure calls for, such as cooling an account down; without
	// it, the same answer is made for a client that left, and nothing rests
	// (issue #1621).
	refusal func(rest bool) *http.Response
	// release is called once the answer is over, however it ends; may be nil.
	release func()
	// opened is called once the provider's 200 is its own answer: once the read ended other than by its caller
	// leaving (issues #1620 and #1621), before a refusal; may be nil.
	opened func()
	// succeeded is called once the provider has ended the answer with no error
	// in it; may be nil.
	succeeded func()
}

// translated turns a provider's event stream into the answer. Nothing is
// promised to the client before the provider has sent something to show: an
// error that comes first becomes an error status, so the model's next target
// can still be tried. A read its caller ends, a client of a route or a caller
// of Complete, rests nothing (issues #1620 and #1621).
func (s *Server) translated(
	ctx context.Context, call chatCall, resp *http.Response, t translation,
) (*http.Response, error) {
	scanBuf := getSSEScannerBuf()

	release := func() {
		if scanBuf != nil {
			putSSEScannerBuf(scanBuf)
			scanBuf = nil
		}

		if t.release != nil {
			t.release()
		}
	}

	succeeded := func() {
		if t.succeeded != nil && t.finished() && !t.failed() {
			t.succeeded()
		}
	}

	opened := func() {
		if t.opened != nil {
			t.opened()
		}
	}

	events := bufio.NewScanner(resp.Body)
	events.Buffer(*scanBuf, maxEventBytes)
	var failure string

	// next reads events until one gives chunks, or the stream ends.
	next := func() [][]byte {
		for events.Scan() {
			data, isData := bytes.CutPrefix(events.Bytes(), []byte("data:"))
			if !isData {
				continue
			}

			noteFirstEvent(ctx)

			chunks := t.event(bytes.TrimSpace(data))
			if t.failed() {
				failure = streamEventError(data)

				return chunks
			}

			if len(chunks) > 0 {
				return chunks
			}
		}

		return nil
	}

	fail := func() (*http.Response, error) {
		_ = resp.Body.Close()

		release()

		return t.refusal(true), nil
	}

	// left answers a read its caller ended: nothing rests and nothing more is tried. Complete's caller gets its
	// context's error (issue #1620). A route's client gets the refusal of an answer that ended early, as before, so
	// the route records what it did; only the rest and the back-off change (issue #1621; owner, 2026-12-01).
	left := func() (*http.Response, error) {
		_ = resp.Body.Close()

		release()

		if inProcess(ctx) {
			return nil, ctx.Err()
		}

		return t.refusal(false), nil
	}

	if !call.req.stream {
		for !t.finished() && !t.failed() {
			if chunks := next(); len(chunks) == 0 && !t.failed() {
				break // The provider closed the stream.
			}
		}

		// What ended the read decides: a failure or an end the provider sent stops the read with no error, and stays
		// the provider's even when the caller leaves right after (issue #1620).
		if callerLeft(ctx, events.Err()) {
			return left()
		}

		opened()

		if !t.finished() {
			return fail()
		}

		_ = resp.Body.Close()

		release()
		succeeded()

		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(bytes.NewReader(t.completion())),
		}, nil
	}

	first := next()
	if len(first) == 0 {
		if callerLeft(ctx, events.Err()) {
			return left()
		}

		opened()

		return fail()
	}

	reader, writer := io.Pipe()

	go func() {
		defer release()

		// served forgets the account's failures in a row once the stream is over, unless its client left before the
		// provider ended or failed it: such a stream is neither a failure nor a success (CLIProxyAPI
		// conductor_stream.go, success is recorded only while the context is alive).
		var forgotten bool

		served := func() {
			if !forgotten && (t.finished() || t.failed() || ctx.Err() == nil) {
				forgotten = true

				opened()
			}
		}

		chunks := first

		for len(chunks) > 0 {
			if t.finished() {
				// Before the last frames reach the reader: once the relay has them it may answer and record, and
				// the next request must find the failures in a row forgotten, not this goroutine yet to run.
				served()
			}

			for _, chunk := range chunks {
				if _, err := fmt.Fprintf(writer, "data: %s\n\n", chunk); err != nil {
					served()

					return // The reader closed: the client left or the stream sat idle.
				}
			}

			if t.finished() {
				succeeded()

				_, _ = io.WriteString(writer, "data: [DONE]\n\n")

				break
			}

			chunks = next()
		}

		served()

		if t.failed() {
			// The refusal is not sent, a 200 being on its way already, but
			// what the failure calls for is still done.
			refusal := t.refusal(true)
			frame := policyRefusalFrame(refusal)
			_ = refusal.Body.Close()

			if frame != nil {
				// A refusal for the provider's safety policy reaches the client with its code and message, as an
				// OpenAI stream's error frame, not as an answer cut short (issue #1413).
				_, _ = fmt.Fprintf(writer, "data: %s\n\n", frame)
				_ = writer.Close()

				return
			}

			s.logger.WarnContext(ctx, "a provider failed inside its answer",
				slog.String("event", "modelgateway.stream_failed"), slog.String("provider", call.upstream.Provider))

			if failure != "" {
				_ = writer.CloseWithError(upstreamStreamError(failure))

				return
			}
		}

		// With no end mark written, the gateway tells the client the answer
		// was cut, as for any provider.
		_ = writer.Close()
	}()

	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: &pipedBody{PipeReader: reader, upstream: resp.Body},
	}, nil
}

// policyRefusalFrame is the error body of a translated refusal when it is one for the provider's safety policy (issue
// #1413), the frame that tells the client; nil for any other failure.
func policyRefusalFrame(refusal *http.Response) []byte {
	body, _ := io.ReadAll(io.LimitReader(refusal.Body, maxErrorBytes))
	if !refusedForPolicy(body) {
		return nil
	}

	return bytes.TrimSpace(body)
}

// pipedBody is a translated stream: closing it also ends the provider's.
type pipedBody struct {
	*io.PipeReader

	upstream io.Closer
}

// firstEventRead marks a translated stream as one returned after the provider's first event (first_event.go).
func (*pipedBody) firstEventRead() {}

func (b *pipedBody) Close() error {
	return errors.Join(b.PipeReader.Close(), b.upstream.Close())
}
