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

// SetAntigravityQueueWait shortens how long a request waits its turn on an Antigravity account, for tests.
func (s *Server) SetAntigravityQueueWait(d time.Duration) {
	s.antigravity.mu.Lock()
	defer s.antigravity.mu.Unlock()

	s.antigravity.queueWait = d
}

// AntigravityQueued is how many requests wait their turn on an Antigravity account, for tests.
func (s *Server) AntigravityQueued(account string) int {
	s.antigravity.mu.Lock()
	defer s.antigravity.mu.Unlock()

	if slot := s.antigravity.slots[account]; slot != nil {
		return len(slot.queue)
	}

	return 0
}

// AntigravityHeld says whether a request holds an Antigravity account's place, for tests.
func (s *Server) AntigravityHeld(account string) bool {
	s.antigravity.mu.Lock()
	defer s.antigravity.mu.Unlock()

	return s.antigravity.slots[account] != nil
}
