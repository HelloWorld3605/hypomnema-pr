package nodeapi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// An egress tunnel (issue #1825): the gateway asks a node to dial one address, and the connection the node presents
// is a net.Conn the gateway's HTTP transport dials through. The node forwards ciphertext; TLS and every credential
// stay at the control plane.
//
// It is the terminal's stream (terminal.go): the node opens a second connection to PathEgress, both ends meet, and
// each binary message is a chunk of the TCP stream.

// OpenEgress asks a node to dial addr and returns its connection. A node that is not connected, or does not come
// within nodeproto.TerminalMeetWithin, is ErrUnavailable.
func (s *Server) OpenEgress(ctx context.Context, nodeID, addr string) (*EgressConn, error) {
	end, err := s.openStream(ctx, nodeID, "egress", func(streamID string) (nodeproto.Type, any) {
		return nodeproto.TypeEgressOpen, nodeproto.EgressOpen{StreamID: streamID, Addr: addr}
	})
	if err != nil {
		return nil, err
	}

	return &EgressConn{end: end}, nil
}

// Dial opens addr through the node (the egress resolver's Dialer).
func (s *Server) Dial(ctx context.Context, nodeID, addr string) (net.Conn, error) {
	return s.OpenEgress(ctx, nodeID, addr)
}

// egressPresent is the node's connection for an egress stream: it is handed to the gateway and stays until that one
// closes it.
func (s *Server) egressPresent(w http.ResponseWriter, r *http.Request) {
	s.present(w, r, "egress", nodeproto.MaxMessageBytes)
}

// EgressConn is a node's egress tunnel as a net.Conn. Its reads and writes are WebSocket messages; a TCP read larger
// than one message is handed out across calls, and a write larger than the message limit is split.
type EgressConn struct {
	end *NodeEnd

	mu     sync.Mutex
	buf    []byte
	closed bool

	readDeadline  atomic.Int64
	writeDeadline atomic.Int64
}

var _ net.Conn = (*EgressConn)(nil)

// Read returns the tunnel's next bytes as the node received them.
func (c *EgressConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	if len(c.buf) > 0 {
		n := copy(p, c.buf)
		c.buf = c.buf[n:]

		c.mu.Unlock()

		return n, nil
	}

	closed := c.closed
	c.mu.Unlock()

	if closed {
		return 0, net.ErrClosed
	}

	ctx := context.Background()

	if deadline := c.readDeadline.Load(); deadline != 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithDeadline(ctx, time.Unix(0, deadline))
		defer cancel()
	}

	kind, data, err := c.end.conn.Read(ctx)
	if err != nil {
		return 0, egressReadError(err)
	}

	if kind != websocket.MessageBinary || len(data) == 0 {
		return c.Read(p)
	}

	n := copy(p, data)
	if n < len(data) {
		c.mu.Lock()
		c.buf = data[n:]
		c.mu.Unlock()
	}

	return n, nil
}

// Write sends p to the node, in one message or several.
func (c *EgressConn) Write(p []byte) (int, error) {
	ctx := context.Background()

	if deadline := c.writeDeadline.Load(); deadline != 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithDeadline(ctx, time.Unix(0, deadline))
		defer cancel()
	}

	written := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > nodeproto.MaxMessageBytes {
			chunk = chunk[:nodeproto.MaxMessageBytes]
		}

		if err := c.end.conn.Write(ctx, websocket.MessageBinary, chunk); err != nil {
			return written, egressWriteError(err)
		}

		written += len(chunk)
		p = p[len(chunk):]
	}

	return written, nil
}

// Close ends the tunnel and lets the node's request return.
func (c *EgressConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()

	c.end.Close("the egress tunnel closed")

	return nil
}

// LocalAddr and RemoteAddr name the tunnel: it has no addresses of its own.
func (c *EgressConn) LocalAddr() net.Addr  { return egressAddr("local") }
func (c *EgressConn) RemoteAddr() net.Addr { return egressAddr("remote") }

// SetDeadline sets both deadlines; zero clears them.
func (c *EgressConn) SetDeadline(t time.Time) error {
	_ = c.SetReadDeadline(t)
	_ = c.SetWriteDeadline(t)

	return nil
}

// SetReadDeadline bounds a read, as net.Conn does.
func (c *EgressConn) SetReadDeadline(t time.Time) error {
	c.readDeadline.Store(deadlineNanos(t))

	return nil
}

// SetWriteDeadline bounds a write, as net.Conn does.
func (c *EgressConn) SetWriteDeadline(t time.Time) error {
	c.writeDeadline.Store(deadlineNanos(t))

	return nil
}

// deadlineNanos is t as Unix nanoseconds, 0 for no deadline.
func deadlineNanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixNano()
}

// egressReadError turns the WebSocket's close into net.Conn's end of stream.
func egressReadError(err error) error {
	if errors.Is(err, io.EOF) {
		return io.EOF
	}

	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return io.EOF
	default:
		return err
	}
}

// egressWriteError turns a closed tunnel into net.ErrClosed.
func egressWriteError(err error) error {
	if websocket.CloseStatus(err) != -1 {
		return net.ErrClosed
	}

	return err
}

// egressAddr is the tunnel's placeholder address.
type egressAddr string

func (a egressAddr) Network() string { return "hypomnema-egress" }
func (a egressAddr) String() string  { return string(a) }
