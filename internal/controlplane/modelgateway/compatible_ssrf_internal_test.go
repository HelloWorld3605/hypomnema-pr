package modelgateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2115): compatible-provider DialContext rejects cloud metadata, link-local, and (by default)
// private/loopback IPs at dial time — including when a hostname resolves to a blocked IP (DNS rebinding) or mixes
// a public IP with a blocked IP.
func TestCompatibleDialContextBlocksDNSRebindingAndMetadata(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	t.Run("hostname resolving to cloud metadata is blocked even when private providers are allowed", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return true },
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
			})

		conn, err := dial(ctx, "tcp", "rebind.example:80")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "metadata")
	})

	t.Run("hostname resolving to loopback is blocked when private providers are disallowed", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return false },
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
			})

		conn, err := dial(ctx, "tcp", "rebind.example:80")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "private or loopback")
	})

	t.Run("dual-record hostname mixing public and blocked IP is rejected before dialing", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return false },
			func(_ context.Context, _ string) ([]netip.Addr, error) {
				return []netip.Addr{
					netip.MustParseAddr("93.184.216.34"),
					netip.MustParseAddr("10.0.0.5"),
				}, nil
			})

		conn, err := dial(ctx, "tcp", "dual.example:443")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "private or loopback")
	})

	t.Run("direct metadata IP literal is blocked even when private providers are allowed", func(t *testing.T) {
		t.Parallel()

		dial := newCompatibleDialContext(nil, func() bool { return true }, nil)

		conn, err := dial(ctx, "tcp", "169.254.169.254:80")
		require.Error(t, err)
		assert.Nil(t, conn)
		assert.Contains(t, err.Error(), "metadata")
	})
}

// Scenario (issue #2115): compatible-provider HTTP client never follows redirects and never sends X-Api-Key or
// Authorization headers to a redirect target.
func TestCompatibleHTTPClientBlocksRedirectsAndAuthExfiltration(t *testing.T) {
	t.Parallel()

	var targetHits atomic.Int32
	var leakedAPIKey atomic.Value
	var leakedAuth atomic.Value

	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		leakedAPIKey.Store(r.Header.Get("X-Api-Key"))
		leakedAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	client := newCompatibleHTTPClient(nil, probeTimeout, func() bool { return true }, nil)
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, redirector.URL+"/v1/models", nil)
	require.NoError(t, err)
	req.Header.Set("X-Api-Key", "sk-secret-value")
	req.Header.Set("Authorization", "Bearer sk-secret-value")

	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	assert.Equal(t, http.StatusFound, resp.StatusCode)
	assert.Zero(t, targetHits.Load(), "redirect target must never be contacted")
	assert.Nil(t, leakedAPIKey.Load(), "X-Api-Key must never be sent to redirect target")
	assert.Nil(t, leakedAuth.Load(), "Authorization must never be sent to redirect target")
}
