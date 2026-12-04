package subscription

import (
	"context"
	"net"
	"net/http"
	"time"
)

// Egress is where an account's token refresh and login checks leave through (issue #1825): the control plane's
// node pool, or nil for direct. A call whose request context names an account leaves through that account's node;
// one naming none (a login not saved yet) goes direct.
type Egress interface {
	DialAccount(ctx context.Context, accountID, network, addr string) (net.Conn, error)
}

// accountKey carries the account a subscription call is about.
type accountKey struct{}

// WithAccount marks the request context as one account's, so its token refresh, limits and model reads leave
// through the account's egress node (issue #1825).
func WithAccount(ctx context.Context, accountID string) context.Context {
	return context.WithValue(ctx, accountKey{}, accountID)
}

// AccountOf returns the account a request context was marked with, empty for none.
func AccountOf(ctx context.Context) string {
	id, _ := ctx.Value(accountKey{}).(string)

	return id
}

// transportSetter is a vendor whose HTTP client can take the egress transport.
type transportSetter interface {
	setTransport(http.RoundTripper)
}

// WithEgress puts every vendor's calls behind the account's egress node: one transport whose dialer reads the
// account from the request context and asks egress. The zero value, or nil, leaves the vendors direct.
func (s *Service) WithEgress(e Egress) *Service {
	if e == nil {
		return s
	}

	// Defaults as http.DefaultTransport, with the dialer moved: the vendors built their clients with the default
	// transport, and a clone keeps proxy-from-environment, HTTP/2 and the idle timeouts.
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return s
	}

	transport := base.Clone()
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if id := AccountOf(ctx); id != "" {
			return e.DialAccount(ctx, id, network, addr)
		}

		return dialer.DialContext(ctx, network, addr)
	}

	for _, vendor := range s.vendors {
		if setter, ok := vendor.(transportSetter); ok {
			setter.setTransport(transport)
		}
	}

	return s
}
