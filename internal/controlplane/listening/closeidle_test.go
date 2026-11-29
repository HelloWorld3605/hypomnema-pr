package listening_test

import (
	"net/http"
	"net/http/httptrace"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
)

// Issue #1448: every httptest.Server.Close calls http.DefaultTransport.CloseIdleConnections
// (net/http/httptest/server.go), so a parallel test that ends can close the connection a sibling's request is
// still reading. A bodiless answer such as a 429 is the window: the transport puts the connection back in its idle
// pool before it hands over the response (net/http/transport.go, persistConn.readLoop), and the request then fails
// with "CloseIdleConnections called". The trace's PutIdleConn runs in that window, so a sibling's Close is made
// there, and holds the response back while the request sees its connection closed. The tests' sources must not share the default transport.
func TestSiblingServerCloseDoesNotBreakRequests(t *testing.T) {
	t.Parallel()

	_, redditURL := startSite(t, blockedPage)
	_, arcticURL := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	s := redditOnly(t, newClock(), redditURL, arcticURL)

	siblingClose := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		PutIdleConn: func(error) {
			http.DefaultClient.CloseIdleConnections() // what httptest.Server.Close does to http.DefaultTransport
			// The request's goroutine sees the closed connection before the response comes, as under load.
			time.Sleep(50 * time.Millisecond)
		},
	})
	a, err := s.Search(siblingClose, plan([]string{listening.SourceReddit}, "VETC một"),
		listening.Caller{Web: threadsWeb([2]string{"abc123", "VETC trừ tiền"})})
	require.NoError(t, err)

	assert.Contains(t, coverageOf(t, a, listening.SourceReddit).Streams[0].Tried[1].Detail,
		"arctic-shift not read: rate_limited")
}
