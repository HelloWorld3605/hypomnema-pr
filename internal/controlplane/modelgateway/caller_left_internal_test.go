package modelgateway

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Scenario (issue #1621, review of PR #1627): a stream's idle watch (watchStreamIdle) closes a passed-on answer from
// its own goroutine while the relay reads its end. The read and the close may meet: under -race, the mark of an answer
// read to its end is shared safely, and the account's failures in a row are forgotten once.
func TestAnAnswersEndAndItsCloseMayMeet(t *testing.T) {
	t.Parallel()

	var opened atomic.Int32

	resp := whenOpened(t.Context(), &http.Response{Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n"))},
		func() { opened.Add(1) })

	var wg sync.WaitGroup

	wg.Go(func() { _, _ = io.ReadAll(resp.Body) })
	wg.Go(func() { _ = resp.Body.Close() })
	wg.Wait()

	_ = resp.Body.Close()

	assert.Equal(t, int32(1), opened.Load())
}
