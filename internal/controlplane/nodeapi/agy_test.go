package nodeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #1867): the gateway asks a node for an agy turn, the node opens the second connection, reads the
// request with the account's tokens, and its events reach the gateway in order.
func TestAnAgyStreamCarriesTheRequestAndTheEvents(t *testing.T) {
	t.Parallel()

	p := newPlane(t)
	socket := p.connect()

	require.Eventually(t, func() bool { return p.api.Online(p.node.ID) }, 5*time.Second, 10*time.Millisecond)

	type opened struct {
		stream *AgyStream
		err    error
	}

	done := make(chan opened, 1)

	go func() {
		stream, err := p.api.OpenAgy(context.Background(), p.node.ID)
		done <- opened{stream: stream, err: err}
	}()

	msg := p.next(socket, nodeproto.TypeAgyOpen)

	var ask nodeproto.AgyOpen
	require.NoError(t, json.Unmarshal(msg.Payload, &ask))

	node, resp, err := websocket.Dial(t.Context(), strings.Replace(p.srv.URL, "http", "ws", 1)+
		nodeproto.PathAgy+"?stream="+ask.StreamID, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + p.token}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	require.NoError(t, err)
	defer node.CloseNow() //nolint:errcheck // Closing only.

	got := <-done
	require.NoError(t, got.err)
	defer got.stream.Close()

	sent := nodeproto.AgyRequest{
		Kind: nodeproto.AgyTurn, AccountID: "acc_1", Model: "gemini-3.8-flash-high",
		Credentials: nodeproto.AgyCredentials{AccessToken: "a", RefreshToken: "r"},
		Body:        json.RawMessage(`{"messages":[{"role":"user","content":"hi"}]}`),
	}
	require.NoError(t, got.stream.Send(t.Context(), sent))

	var read nodeproto.AgyRequest
	require.NoError(t, wsjson.Read(t.Context(), node, &read))
	assert.Equal(t, sent.AccountID, read.AccountID)
	assert.Equal(t, sent.Credentials.RefreshToken, read.Credentials.RefreshToken)
	assert.JSONEq(t, string(sent.Body), string(read.Body))

	for _, ev := range []nodeproto.AgyEvent{
		{Kind: nodeproto.AgyText, Text: "Hello"},
		{Kind: nodeproto.AgyDone},
	} {
		require.NoError(t, wsjson.Write(t.Context(), node, ev))
	}

	first, err := got.stream.Next(t.Context())
	require.NoError(t, err)
	assert.Equal(t, nodeproto.AgyEvent{Kind: nodeproto.AgyText, Text: "Hello"}, first)

	last, err := got.stream.Next(t.Context())
	require.NoError(t, err)
	assert.Equal(t, nodeproto.AgyDone, last.Kind)

	// The gateway closing the stream ends the node's read: the node cancels the turn.
	got.stream.Close()

	_, _, err = node.Read(t.Context())
	assert.Error(t, err)
}
