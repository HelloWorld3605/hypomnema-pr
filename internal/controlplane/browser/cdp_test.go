package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestADevToolsCommandDeadlineLeavesTheConnectionOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := &cdpPipe{}
		// Only this dial uses the in-memory connection. This test runs serially.
		client := http.DefaultClient
		http.DefaultClient = &http.Client{Transport: transport}
		conn, err := dialCDP(t.Context(), "ws://chrome.test/devtools/browser/x", nil)
		http.DefaultClient = client
		require.NoError(t, err)
		defer conn.close()
		defer transport.peer.CloseNow() //nolint:errcheck // A test's connection.

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		done := make(chan error, 1)
		go func() {
			done <- conn.send(ctx, "Runtime.evaluate", nil, "reader-1", nil)
		}()

		// With the peer paused, the first frame is still being written at the deadline.
		time.Sleep(time.Second)
		synctest.Wait()

		go transport.answerVersion(t.Context())

		require.ErrorIs(t, <-done, context.DeadlineExceeded)

		next, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		require.NoError(t, conn.send(next, "Browser.getVersion", nil, "", nil))
	})
}

// cdpPipe performs the WebSocket upgrade over a net.Pipe so the test can
// pause the peer and advance time while a frame is in flight.
type cdpPipe struct {
	peer *websocket.Conn
}

func (p *cdpPipe) RoundTrip(req *http.Request) (*http.Response, error) {
	server, client := net.Pipe()
	rec := pipeUpgrade{httptest.NewRecorder(), server}
	peer, err := websocket.Accept(rec, req, nil)
	if err != nil {
		_ = server.Close()
		_ = client.Close()

		return nil, err
	}

	p.peer = peer
	resp := rec.Result()
	resp.Body = client

	return resp, nil
}

type pipeUpgrade struct {
	*httptest.ResponseRecorder
	conn net.Conn
}

func (p pipeUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return p.conn, bufio.NewReadWriter(bufio.NewReader(p.conn), bufio.NewWriter(p.conn)), nil
}

func (p *cdpPipe) answerVersion(ctx context.Context) {
	for {
		_, raw, err := p.peer.Read(ctx)
		if err != nil {
			return
		}

		var cmd cdpMessage
		if json.Unmarshal(raw, &cmd) == nil && cmd.Method == "Browser.getVersion" {
			_ = p.peer.Write(ctx, websocket.MessageText, []byte(`{"id":`+jsonInt(cmd.ID)+`,"result":{}}`))

			return
		}
	}
}
