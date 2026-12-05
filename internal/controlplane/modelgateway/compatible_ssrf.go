package modelgateway

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

const compatibleDialTimeout = 30 * time.Second

// noCompatibleRedirects disables HTTP redirects on compatible-provider clients so neither SSRF redirect bypasses
// nor cross-host X-Api-Key/Authorization exfiltration can occur
// (From: bifrost/core/agent/push.go:930-943, openclaw/src/infra/net/redirect-headers.ts:4-38).
func noCompatibleRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// newCompatibleDialContext returns a DialContext that resolves host IPs, validates every resolved IP with
// profilestore.CheckBlockedIP (always blocking cloud metadata/link-local, and blocking private/loopback unless
// allowPrivate returns true), and dials the validated IP directly to prevent DNS rebinding
// (From: bifrost/core/network/ssrf.go:158-207, gitea/modules/egress/policy/policy.go:205-226,
// 9router-go/internal/proxy/ssrf.go:389-429).
func newCompatibleDialContext(
	base *net.Dialer,
	allowPrivate func() bool,
	lookup func(context.Context, string) ([]netip.Addr, error),
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if base == nil {
		base = &net.Dialer{Timeout: compatibleDialTimeout, KeepAlive: compatibleDialTimeout}
	}

	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid dial address %q: %w", addr, err)
		}

		allow := allowPrivate != nil && allowPrivate()
		trimmed := strings.ToLower(strings.TrimSuffix(host, "."))

		if err := profilestore.CheckCloudMetadataURL("http://" + net.JoinHostPort(trimmed, port)); err != nil {
			return nil, err
		}

		if ip, parseErr := netip.ParseAddr(trimmed); parseErr == nil {
			if err := profilestore.CheckBlockedIP(ip, allow); err != nil {
				return nil, err
			}

			return base.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}

		if !allow && (trimmed == "localhost" || strings.HasSuffix(trimmed, ".localhost")) {
			return nil, fmt.Errorf("%w: loopback host %q is blocked", ErrInvalid, trimmed)
		}

		ips, err := lookup(ctx, trimmed)
		if err != nil {
			return nil, err
		}

		if len(ips) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}

		// Validate every resolved IP before dialing any of them so a multi-record hostname cannot mix a public IP
		// with a blocked metadata or private IP.
		for _, ip := range ips {
			if err := profilestore.CheckBlockedIP(ip, allow); err != nil {
				return nil, err
			}
		}

		// Dial the validated IP directly so a second DNS lookup cannot rebind to a blocked IP.
		var lastErr error
		for _, ip := range ips {
			conn, dialErr := base.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if dialErr == nil {
				return conn, nil
			}

			lastErr = dialErr
		}

		return nil, lastErr
	}
}

// newCompatibleHTTPClient builds an SSRF-safe *http.Client for compatible-provider probes and live inference.
func newCompatibleHTTPClient(
	baseTransport *http.Transport,
	timeout time.Duration,
	allowPrivate func() bool,
	lookup func(context.Context, string) ([]netip.Addr, error),
) *http.Client {
	var tr *http.Transport
	if baseTransport != nil {
		tr = baseTransport.Clone()
	} else {
		//nolint:forcetypeassert // the standard library's own type
		tr = http.DefaultTransport.(*http.Transport).Clone()
	}

	tr.DialContext = newCompatibleDialContext(nil, allowPrivate, lookup)

	return &http.Client{
		Transport:     tr,
		Timeout:       timeout,
		CheckRedirect: noCompatibleRedirects,
	}
}

func (s *Service) newCompatibleProbeClient() *http.Client {
	return newCompatibleHTTPClient(nil, probeTimeout, s.privateProvidersAllowed, nil)
}
