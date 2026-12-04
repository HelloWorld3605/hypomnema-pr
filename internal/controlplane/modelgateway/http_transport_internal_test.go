package modelgateway

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario (issue #1892): upstream HTTP transports keep a large enough per-host idle connection pool so concurrent
// workers and bots reuse TCP+TLS connections to shared LLM hosts across direct and cloned egress clients.
func TestUpstreamTransportsRaiseMaxIdleConnsPerHost(t *testing.T) {
	t.Parallel()

	s := NewServer(&Service{clock: platform.SystemClock{}}, nil, Config{})

	cases := []struct {
		name   string
		client *http.Client
	}{
		{"chat", s.client},
		{"wholeChat", s.wholeChatClient},
		{"image", s.imageClient},
		{"egressChat", s.egressClient("node-1", s.client)},
		{"egressWholeChat", s.egressClient("node-1", s.wholeChatClient)},
		{"egressImage", s.egressClient("node-1", s.imageClient)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tr, ok := tc.client.Transport.(*http.Transport)
			require.True(t, ok, "expected *http.Transport")
			assert.Equal(t, upstreamMaxIdleConns, tr.MaxIdleConns)
			assert.Equal(t, upstreamMaxIdleConnsPerHost, tr.MaxIdleConnsPerHost)
		})
	}
}
