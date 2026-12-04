package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// An agy stream (issue #1867): the gateway asks a node to serve one Antigravity turn, or one quota reading, with
// its official agy, sends the request with the account's token snapshot, and reads the node's events until the
// last. It is the egress tunnel's stream (egress.go): the node opens a second connection to PathAgy, both ends meet,
// and each text message is a JSON value.

// AgyStream is one agy request on a node.
type AgyStream struct {
	end *NodeEnd
}

// OpenAgy asks a node to open an agy stream. A node that is not connected, or does not come within
// nodeproto.TerminalMeetWithin, is ErrUnavailable.
func (s *Server) OpenAgy(ctx context.Context, nodeID string) (*AgyStream, error) {
	end, err := s.openStream(ctx, nodeID, "agy", func(streamID string) (nodeproto.Type, any) {
		return nodeproto.TypeAgyOpen, nodeproto.AgyOpen{StreamID: streamID}
	})
	if err != nil {
		return nil, err
	}

	return &AgyStream{end: end}, nil
}

// Send writes the request.
func (a *AgyStream) Send(ctx context.Context, req nodeproto.AgyRequest) error {
	if err := wsjson.Write(ctx, a.end.conn, req); err != nil {
		return fmt.Errorf("sending the agy request: %w", err)
	}

	return nil
}

// Next reads the node's next event.
func (a *AgyStream) Next(ctx context.Context) (nodeproto.AgyEvent, error) {
	var ev nodeproto.AgyEvent

	kind, data, err := a.end.conn.Read(ctx)
	if err != nil {
		return ev, fmt.Errorf("reading the node's agy event: %w", err)
	}

	if kind != websocket.MessageText {
		return ev, fmt.Errorf("the node sent a binary agy event")
	}

	if err := json.Unmarshal(data, &ev); err != nil {
		return ev, fmt.Errorf("decoding the node's agy event: %w", err)
	}

	return ev, nil
}

// Close ends the stream; a turn still running on the node is canceled there.
func (a *AgyStream) Close() { a.end.Close("the agy request is over") }

// agyPresent is the node's connection for an agy stream.
func (s *Server) agyPresent(w http.ResponseWriter, r *http.Request) {
	s.present(w, r, "agy", nodeproto.MaxMessageBytes)
}
