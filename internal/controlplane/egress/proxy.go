package egress

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RelayProxy is the loopback HTTP CONNECT proxy the OpenCode Free relay dials to reach a node (issue #1825). The
// relay only speaks through an HTTP proxy (`x-opencode-relay-proxy`), and a node opens no port: so the control
// plane listens on 127.0.0.1 and tunnels each CONNECT through the node the proxy URL's user names.
//
// It is bound to loopback and needs a random password, so no other user of the control plane's host can borrow the
// nodes as an egress. No reference does this; it is inference, forced by the Bun-only free tier relay.
type RelayProxy struct {
	dialer   Dialer
	listener net.Listener
	password string
	server   *http.Server
}

// NewRelayProxy starts the proxy on a free loopback port.
func NewRelayProxy(ctx context.Context, dialer Dialer) (*RelayProxy, error) {
	password, err := randomToken()
	if err != nil {
		return nil, err
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listening for the egress relay proxy: %w", err)
	}

	p := &RelayProxy{dialer: dialer, listener: listener, password: password}
	p.server = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		_ = p.server.Serve(listener)
	}()

	return p, nil
}

// URL is the proxy URL a relay uses to leave through nodeID.
func (p *RelayProxy) URL(nodeID string) string {
	if p == nil || nodeID == "" {
		return ""
	}

	u := &url.URL{Scheme: "http", Host: p.listener.Addr().String(), User: url.UserPassword(nodeID, p.password)}

	return u.String()
}

// Close stops the proxy.
func (p *RelayProxy) Close(ctx context.Context) error {
	if p == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	return p.server.Shutdown(ctx)
}

// ServeHTTP handles one CONNECT: the proxy URL's user names the node, and the target is the node's destination.
func (p *RelayProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "the egress proxy tunnels CONNECT only", http.StatusMethodNotAllowed)

		return
	}

	node, ok := p.authenticate(r.Header.Get("Proxy-Authorization"))
	if !ok {
		w.Header().Set("Proxy-Authenticate", `Basic realm="hypomnema egress"`)
		http.Error(w, "unknown egress proxy password", http.StatusProxyAuthRequired)

		return
	}

	upstream, err := p.dialer.Dial(r.Context(), node, r.Host)
	if err != nil {
		http.Error(w, "the node could not reach the target", http.StatusBadGateway)

		return
	}

	hijack, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "the server cannot tunnel", http.StatusInternalServerError)

		return
	}

	client, buf, err := hijack.Hijack()
	if err != nil {
		_ = upstream.Close()

		return
	}

	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = client.Close()
		_ = upstream.Close()

		return
	}

	// A byte already read past the CONNECT headers belongs to the tunnel.
	relay(client, buf.Reader, upstream)
}

// authenticate reads the node from basic auth and checks the password.
func (p *RelayProxy) authenticate(header string) (string, bool) {
	scheme, encoded, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return "", false
	}

	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return "", false
	}

	node, password, ok := strings.Cut(string(raw), ":")
	if !ok || node == "" || subtle.ConstantTimeCompare([]byte(password), []byte(p.password)) != 1 {
		return "", false
	}

	return node, true
}

// relay copies both ways until either ends, then closes both.
func relay(client net.Conn, clientReader io.Reader, upstream net.Conn) {
	done := make(chan struct{}, 2)

	go func() {
		_, _ = io.Copy(upstream, clientReader)
		done <- struct{}{}
	}()

	go func() {
		_, _ = io.Copy(client, upstream)
		done <- struct{}{}
	}()

	<-done

	_ = upstream.Close()
	_ = client.Close()
}

// randomToken is the proxy's password, 16 random bytes in hex.
func randomToken() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("naming the egress relay proxy: %w", err)
	}

	const hex = "0123456789abcdef"

	out := make([]byte, 0, len(raw)*2)
	for _, b := range raw {
		out = append(out, hex[b>>4], hex[b&0x0f])
	}

	return string(out), nil
}
