package modelgateway

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

// ClassifyFailure reads why a refusal rests an account as every adapter does, for tests.
var ClassifyFailure = classifyFailure

// ProviderReset reads when a refused account may serve again as every adapter does, for tests.
var ProviderReset = providerReset

// DialProviders makes the server reach its providers through dial, such as a test's in-memory network, and drops
// its idle connections when the test ends: a test in a synctest bubble ends only once their goroutines are gone.
func (s *Server) DialProviders(t testing.TB, dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	t.Helper()

	for _, client := range []*http.Client{s.client, s.wholeChatClient, s.compatibleClient, s.compatibleWholeChatClient} {
		transport := client.Transport.(*http.Transport) //nolint:forcetypeassert // NewServer's own transport
		transport.DialContext = dial
		t.Cleanup(transport.CloseIdleConnections)
	}
}

// TokenWithoutModel asks for a token of a runtime's accounts as a request that names no model would.
func (s *Server) TokenWithoutModel(ctx context.Context, runtime string) error {
	resp, err := s.underAccounts(ctx, runtime, forModel{}, "", nil, func(AccountToken) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})
	if resp != nil {
		_ = resp.Body.Close()
	}

	return err
}

// ShortenProviderHeaderTimeouts uses short deadlines with an in-memory fake provider.
func (s *Server) ShortenProviderHeaderTimeouts(stream, whole time.Duration) {
	for _, client := range []*http.Client{s.client, s.compatibleClient} {
		transport := client.Transport.(*http.Transport) //nolint:forcetypeassert // NewServer's own transport
		transport.ResponseHeaderTimeout = stream
	}
	for _, client := range []*http.Client{s.wholeChatClient, s.compatibleWholeChatClient} {
		wholeTransport := client.Transport.(*http.Transport) //nolint:forcetypeassert // NewServer's own transport
		wholeTransport.ResponseHeaderTimeout = whole
	}
}

// AntigravityModelRest is until when, and why, a model of an Antigravity account rests, for tests.
func (s *Server) AntigravityModelRest(account, model string) Rest {
	return s.antigravity.modelReset(account, model, s.svc.clock.Now())
}

// ShortenAntigravityRetries makes the waits before a request is sent again on the same Antigravity account d, for
// tests.
func (s *Server) ShortenAntigravityRetries(d time.Duration) { s.antigravity.retryBackoff = d }
