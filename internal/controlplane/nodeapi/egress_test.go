package nodeapi

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: the gateway asks a node to dial an address, and bytes cross the tunnel both ways. The node opens the
// second connection itself, as a terminal does; the gateway sees a net.Conn.
func TestAnEgressTunnelCarriesBytesBothWays(t *testing.T) {
	t.Parallel()

	echo, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = echo.Close() })

	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}

			go func() {
				defer func() { _ = conn.Close() }()

				_, _ = io.Copy(conn, conn)
			}()
		}
	}()

	p := newPlane(t)
	socket := p.connect()

	// The server takes the node's session after the dial returns; a stream opened before then is refused at once.
	require.Eventually(t, func() bool { return p.api.Online(p.node.ID) }, 5*time.Second, 10*time.Millisecond)

	type opened struct {
		conn *EgressConn
		err  error
	}

	done := make(chan opened, 1)

	go func() {
		conn, err := p.api.OpenEgress(context.Background(), p.node.ID, echo.Addr().String())
		done <- opened{conn: conn, err: err}
	}()

	msg := p.next(socket, nodeproto.TypeEgressOpen)

	var ask nodeproto.EgressOpen
	require.NoError(t, json.Unmarshal(msg.Payload, &ask))
	assert.Equal(t, echo.Addr().String(), ask.Addr)

	tunnel, resp, err := websocket.Dial(t.Context(), strings.Replace(p.srv.URL, "http", "ws", 1)+
		nodeproto.PathEgress+"?stream="+ask.StreamID, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + p.token}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	require.NoError(t, err)
	defer tunnel.CloseNow() //nolint:errcheck // Closing only.

	got := <-done
	require.NoError(t, got.err)
	require.NotNil(t, got.conn)
	defer got.conn.Close() //nolint:errcheck // Closing only.

	_, err = got.conn.Write([]byte("hello"))
	require.NoError(t, err)

	_, data, err := tunnel.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "hello", string(data))

	require.NoError(t, tunnel.Write(t.Context(), websocket.MessageBinary, []byte("back")))

	buf := make([]byte, 4)
	require.NoError(t, got.conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = io.ReadFull(got.conn, buf)
	require.NoError(t, err)
	assert.Equal(t, "back", string(buf))
}
