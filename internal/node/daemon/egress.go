package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// An egress tunnel (issue #1825): the control plane asks on the socket the node already holds, the node opens a
// second connection to PathEgress?stream=, dials the address the message names, and copies bytes between them. It is
// the same "the node dials out, never listens" shape as a terminal (issue #116), so no port is opened on a node and
// nothing new runs by hand there. The control plane keeps TLS: the node forwards ciphertext.

const (
	// egressDialWithin bounds the node's dial to the address the control plane named.
	egressDialWithin = 10 * time.Second
	// egressFrameBytes is one read or write of the tunnel: a TCP read is far smaller, and the WebSocket's own limit
	// is nodeproto.MaxMessageBytes.
	egressFrameBytes = 32 << 10
	// egressAddrBytes bounds the address a message may name.
	egressAddrBytes = 256
)

// openEgress answers an egress_open. It runs on the daemon's own context so a reconnect does not cut a stream short.
func (d *Daemon) openEgress(payload json.RawMessage) error {
	var open nodeproto.EgressOpen
	if err := json.Unmarshal(payload, &open); err != nil {
		return fmt.Errorf("decoding an egress request: %w", err)
	}

	if d.base == nil {
		return nil
	}

	if err := validEgressAddr(open.Addr); err != nil {
		d.logger.WarnContext(d.base, "an egress address was refused",
			slog.String("event", "node.egress_refused"), slog.String("error", err.Error()))

		return nil
	}

	go func() {
		ctx := d.base

		if err := d.serveEgress(ctx, open); err != nil && ctx.Err() == nil {
			d.logger.WarnContext(ctx, "egress tunnel ended",
				slog.String("event", "node.egress_failed"), slog.String("error", err.Error()))
		}
	}()

	return nil
}

// serveEgress dials the control plane's egress connection and the target, then pumps bytes until either ends.
func (d *Daemon) serveEgress(ctx context.Context, open nodeproto.EgressOpen) error {
	target := "ws" + strings.TrimPrefix(strings.TrimSuffix(d.cfg.URL, "/"), "http") + nodeproto.PathEgress +
		"?stream=" + url.QueryEscape(open.StreamID)

	dialCtx, cancel := context.WithTimeout(ctx, nodeproto.TerminalMeetWithin)
	defer cancel()

	ws, resp, err := websocket.Dial(dialCtx, target, &websocket.DialOptions{
		HTTPClient: d.http, HTTPHeader: http.Header{"Authorization": {"Bearer " + d.cfg.Token}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	if err != nil {
		return fmt.Errorf("opening the egress connection: %w", err)
	}

	ws.SetReadLimit(nodeproto.MaxMessageBytes)
	defer ws.Close(websocket.StatusNormalClosure, "the egress tunnel ended") //nolint:errcheck // Closing only.

	conn, err := (&net.Dialer{Timeout: egressDialWithin}).DialContext(ctx, "tcp", open.Addr)
	if err != nil {
		return fmt.Errorf("dialing the egress target: %w", err)
	}
	defer conn.Close() //nolint:errcheck // Closing only.

	d.logger.InfoContext(ctx, "egress tunnel attached", slog.String("event", "node.egress_attached"))

	done := make(chan error, 2)

	// Control plane -> target.
	go func() {
		for {
			_, data, err := ws.Read(ctx)
			if err != nil {
				done <- err

				return
			}

			if _, err := conn.Write(data); err != nil {
				done <- err

				return
			}
		}
	}()

	// Target -> control plane.
	go func() {
		buf := make([]byte, egressFrameBytes)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				if werr := ws.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					done <- werr

					return
				}
			}

			if err != nil {
				done <- err

				return
			}
		}
	}()

	return <-done
}

// validEgressAddr says an address is a host:port the node may dial: bounded, no spaces, and a port. The control
// plane names it; this only keeps a malformed message from reaching the dialer.
func validEgressAddr(addr string) error {
	if addr == "" || len(addr) > egressAddrBytes || strings.ContainsAny(addr, " \t\r\n/@?#") {
		return fmt.Errorf("not a host:port")
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("not a host:port")
	}

	return nil
}
