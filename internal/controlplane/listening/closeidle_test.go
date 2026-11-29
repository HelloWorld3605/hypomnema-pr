package listening_test

import (
	"context"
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
// with "CloseIdleConnections called". The trace's PutIdleConn runs in that window, so siblingCloses makes a
// sibling's Close there and holds the response back while the request sees its connection closed. The tests'
// sources must not share the default transport.
func siblingCloses(t *testing.T) context.Context {
	t.Helper()

	return httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		PutIdleConn: func(error) {
			http.DefaultClient.CloseIdleConnections() // what httptest.Server.Close does to http.DefaultTransport
			// The request's goroutine sees the closed connection before the response comes, as under load.
			time.Sleep(50 * time.Millisecond)
		},
	})
}

func TestSiblingServerCloseDoesNotBreakRequests(t *testing.T) {
	t.Parallel()

	// Reddit closes its connections, so the only connection put back idle is arctic-shift's: Reddit's own Close
	// would otherwise come first and keep arctic-shift's out of the pool.
	_, redditURL := startSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		blockedPage(w, r)
	})
	_, arcticURL := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	})
	s := redditOnly(t, newClock(), redditURL, arcticURL)

	a, err := s.Search(siblingCloses(t), plan([]string{listening.SourceReddit}, "VETC một"),
		listening.Caller{Web: threadsWeb([2]string{"abc123", "VETC trừ tiền"})})
	require.NoError(t, err)

	assert.Contains(t, coverageOf(t, a, listening.SourceReddit).Streams[0].Tried[1].Detail,
		"arctic-shift not read: rate_limited")
}

// Issue #1347: Reddit's JSON answering a bodiless 429 is the same window. A sibling's Close there made the 429 a
// "broken" with a 120 s rest, not "rate_limited" until x-ratelimit-reset.
func TestSiblingServerCloseDoesNotBreakRedditLimit(t *testing.T) {
	t.Parallel()

	_, limitedURL := startSite(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Ratelimit-Reset", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	s := listening.New(listening.Config{
		Platforms: listening.Sources(listening.Endpoints{RedditURL: limitedURL}, siteClient),
		Now:       newClock().Now, Sleep: noSleep,
	})

	a, err := s.Search(siblingCloses(t), plan([]string{listening.SourceReddit}, "VETC"), listening.Caller{})
	require.NoError(t, err)

	first := coverageOf(t, a, listening.SourceReddit).Streams[0].Tried[0]
	assert.Equal(t, "rate_limited", first.Result, first.Detail)
	assert.Equal(t, start.Add(30*time.Second).Format(time.RFC3339), first.Until)
}
