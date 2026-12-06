package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// Egress is the node pool a provider's requests may leave through (issue #1825). The control plane's egress
// resolver implements it; a gateway without one sends every request direct, as before.
type Egress interface {
	// NodeForAccount returns the node an account's requests leave through, binding it when the provider's pool is
	// on; an empty node is direct. ErrEgressNoNode says the pool is on with no node to take the request.
	NodeForAccount(ctx context.Context, provider, runtime, accountID string) (string, error)
	// NodeForFree returns the next node a no-account provider's request takes; an empty node is direct, which is
	// what 9router-go's errNoUsablePool asks for when every node is excluded.
	NodeForFree(ctx context.Context, provider string, excluded map[string]bool) (string, error)
	// Dial opens a TCP connection to addr through the node.
	Dial(ctx context.Context, nodeID, addr string) (net.Conn, error)
	// Park keeps a node out of a provider's rotation until a time.
	Park(ctx context.Context, provider, nodeID string, until time.Time, code CoolingCode, reason string) error
}

// ErrEgressNoNode says a provider's pool is on but has no active node: the request cannot leave, and nothing of the
// account is at fault, so the account is not cooled.
var ErrEgressNoNode = errors.New("the egress pool has no node")

// egressClientKey names one node's client over one base client.
type egressClientKey struct {
	node string
	base *http.Client
}

// egressClient is the base client with its dialer moved onto the node, cached per node so its connections are
// reused across requests. The transport's TLS stays at the control plane: the node forwards ciphertext.
func (s *Server) egressClient(nodeID string, base *http.Client) *http.Client {
	key := egressClientKey{node: nodeID, base: base}

	s.egressMu.Lock()
	defer s.egressMu.Unlock()

	if c, ok := s.egressClients[key]; ok {
		return c
	}

	transport, ok := base.Transport.(*http.Transport)
	if !ok {
		return base
	}

	moved := transport.Clone()
	moved.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return s.egress.Dial(ctx, nodeID, addr)
	}
	// A tunnel is one TCP connection; a dial that hangs is the node's, bounded by the request's own context.

	client := &http.Client{
		Transport: moved, Timeout: base.Timeout, CheckRedirect: base.CheckRedirect, Jar: base.Jar,
	}

	if s.egressClients == nil {
		s.egressClients = map[egressClientKey]*http.Client{}
	}

	s.egressClients[key] = client

	return client
}

// accountClient is the client an account's request leaves through, and the node it took (empty for direct).
func (s *Server) accountClient(
	ctx context.Context, provider string, token AccountToken, base *http.Client,
) (*http.Client, string, error) {
	if s.egress == nil {
		return base, "", nil
	}

	node, err := s.egress.NodeForAccount(ctx, provider, token.Runtime, token.AccountID)
	if err != nil {
		return nil, "", err
	}

	if node == "" {
		return base, "", nil
	}

	return s.egressClient(node, base), node, nil
}

// doAccount sends an account's request through its node. A tunnel that cannot be opened, or that fails before any
// answer, cools the account as a refusal does and answers in its place with a 503, so tryAccounts moves to the next
// account and never falls back to the control plane's address (issue #1825, from 9router's strictProxy). A pool
// with no node answers too, without cooling anything: the account is not at fault.
func (s *Server) doAccount(
	ctx context.Context, provider, runtime string, token AccountToken, base *http.Client, req *http.Request,
) (*http.Response, error) {
	client, node, err := s.accountClient(ctx, provider, token, base)
	if errors.Is(err, ErrEgressNoNode) {
		return egressUnavailableResponse("the egress pool has no node"), nil
	}

	if err != nil {
		return nil, err
	}

	resp, err := doChatHTTP(client, req)
	if err == nil || node == "" || req.Context().Err() != nil {
		return resp, err
	}

	// The account's node is unreachable. Do not cool the account: the node failed, not it
	// (issue #1950); let the next account be tried: tryAccounts knows egressDownError and does not stop the turn.
	return nil, &egressDownError{accountID: token.AccountID, err: err}
}

// egressDownError says an account's node could not carry the request. tryAccounts moves on without cooling, never direct.
type egressDownError struct {
	accountID string
	err       error
}

func (e *egressDownError) Error() string {
	return "the account's egress node is unreachable: " + e.err.Error()
}
func (e *egressDownError) Unwrap() error { return e.err }

// isEgressDown says err is one account's unreachable node.
func isEgressDown(err error) bool {
	var down *egressDownError

	return errors.As(err, &down)
}

// egressUnavailableResponse is the gateway's own answer when no node can carry a request: 503, with a message the
// next account's attempt and the client's log can read.
func egressUnavailableResponse(message string) *http.Response {
	var body errorBody

	body.Error.Message, body.Error.Type, body.Error.Code = message, typeServer, "egress_unavailable"

	encoded, _ := json.Marshal(body) //nolint:errchkjson // A struct of strings always encodes.

	return &http.Response{
		StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(encoded)),
	}
}

// nextFreeNode takes the next node for a free provider's request, or "" for direct when none is left.
func (s *Server) nextFreeNode(ctx context.Context, provider string, excluded map[string]bool) (string, error) {
	if s.egress == nil {
		return "", nil
	}

	return s.egress.NodeForFree(ctx, provider, excluded)
}

// parkEgress keeps a node out of a provider's rotation until a time.
func (s *Server) parkEgress(
	ctx context.Context, provider, nodeID string, until time.Time, code CoolingCode, reason string,
) {
	if s.egress == nil || nodeID == "" {
		return
	}

	if err := s.egress.Park(
		context.WithoutCancel(ctx), provider, nodeID, until, code, persistedUpstreamText(ctx, reason),
	); err != nil {
		s.logger.ErrorContext(ctx, "parking an egress node", slog.String("provider", provider),
			slog.String("node_id", nodeID), slog.String("error", err.Error()))
	}
}

// egressNow is the clock, for the walk's parking decisions.
func (s *Server) egressNow() time.Time { return s.svc.clock.Now() }
