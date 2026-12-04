package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// An agy stream (issue #1867): the control plane asks on the socket the node already holds, the node opens a second
// connection to PathAgy?stream=, reads the one request, and writes the turn's events until the last. It is the
// egress tunnel's shape (egress.go): the node dials out and never listens. The control plane closing the connection
// cancels the turn; agy's prompt is canceled and its worker kept.

// openAgy answers an agy_open on the daemon's own context, so a reconnect does not cut a turn short.
func (d *Daemon) openAgy(payload json.RawMessage) error {
	var open nodeproto.AgyOpen
	if err := json.Unmarshal(payload, &open); err != nil {
		return fmt.Errorf("decoding an agy request: %w", err)
	}

	if d.base == nil {
		return nil
	}

	go func() {
		ctx := d.base

		if err := d.serveAgy(ctx, open); err != nil && ctx.Err() == nil {
			d.logger.WarnContext(ctx, "agy stream ended",
				slog.String("event", "node.agy_failed"), slog.String("error", err.Error()))
		}
	}()

	return nil
}

// serveAgy dials the control plane's agy connection, reads the request and serves it.
func (d *Daemon) serveAgy(ctx context.Context, open nodeproto.AgyOpen) error {
	target := "ws" + strings.TrimPrefix(strings.TrimSuffix(d.cfg.URL, "/"), "http") + nodeproto.PathAgy +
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
		return fmt.Errorf("opening the agy connection: %w", err)
	}

	ws.SetReadLimit(nodeproto.MaxAgyRequestBytes)
	defer ws.Close(websocket.StatusNormalClosure, "the agy request ended") //nolint:errcheck // Closing only.

	var req nodeproto.AgyRequest
	if err := wsjson.Read(ctx, ws, &req); err != nil {
		return fmt.Errorf("reading the agy request: %w", err)
	}

	emit := func(ev nodeproto.AgyEvent) error { return wsjson.Write(ctx, ws, ev) }

	if d.cfg.Agy == nil {
		return emit(nodeproto.AgyEvent{Kind: nodeproto.AgyFailed, Error: &nodeproto.AgyError{
			Kind: nodeproto.AgyErrUnavailable, Message: "this node runs no agy",
		}})
	}

	turnCtx, stop := context.WithCancel(ctx)
	defer stop()

	// The control plane sends nothing after the request: a read that ends is the control plane gone.
	go func() {
		_, _, _ = ws.Read(turnCtx)

		stop()
	}()

	return d.cfg.Agy.Serve(turnCtx, req, emit)
}
