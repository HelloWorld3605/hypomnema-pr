package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// Remote MCP servers as an Integration (issue #1772, decisions 1, 6, 8 and 11): each server is a Connection
// mcp:<label>, with its address, the headers it is sent with and its timeouts. The control plane is the client
// (mcpclient): no agent and no node ever holds a server's credential, as Coder's chat loop, Onyx and Omnigent keep
// it on their server. The headers are sealed in the vault, as every Connection's credential; the address and the
// timeouts are the Connection's own. A server's status is read when it is added, when the owner checks it again,
// and once after a restart, as Coder lists a server's tools when it connects (agent/x/agentmcp/manager.go:761-850).

const (
	// maxMCPHeaders bounds the headers of one server, and maxMCPHeaderBytes all of them together.
	maxMCPHeaders     = 32
	maxMCPHeaderBytes = 16 << 10
)

// MCPServer is what the owner gives to add a server, or to change one.
type MCPServer struct {
	// URL is its streamable HTTP endpoint: https only.
	URL string
	// Headers are sent with every request; nil keeps a label's own, and an empty map clears them.
	Headers map[string]string
	// ConnectTimeout and CallTimeout are the server's own; nil keeps a label's own, and zero is the client's default
	// (10 s, 60 s).
	ConnectTimeout *time.Duration
	CallTimeout    *time.Duration
	// Chats is the owner's choice of "Use in chats" (issue #1412); nil keeps a label's own, and a new one starts
	// off, as every Connection that is not the owner's own account.
	Chats *bool
}

// MCPStatus is a server's Connection beside what was last read of it (decision 11).
type MCPStatus struct {
	// State is connected, needs_sign_in, fetching_tools or error (mcpclient.State*).
	State string
	// Reason says why, for needs_sign_in and error.
	Reason string
	// Protocol is the revision the server spoke and Tools the names of the tools it listed, when connected.
	Protocol string
	Tools    []string
	// CheckedAt is when the state was read; zero while it is fetched.
	CheckedAt time.Time
	// Headers are the names of the headers it is sent with: Authorization. Their values never leave the vault.
	Headers []string
	// ConnectTimeout and CallTimeout are the ones in force: the server's own, or the defaults.
	ConnectTimeout time.Duration
	CallTimeout    time.Duration
}

// WithMCP sets the client remote MCP servers are spoken to with; without it, none can be added.
func (s *Service) WithMCP(client *mcpclient.Client) *Service {
	s.mcp = client

	return s
}

// ConnectMCP adds a server under a label, or changes the label's: its headers are sealed in the vault, the
// Connection is kept, and the server is checked once. A server that does not answer, or asks for a sign-in, is
// kept with that status, as Coder and Onyx keep a server whose connect fails: the owner sees why and fixes it.
func (s *Service) ConnectMCP(ctx context.Context, integration, label string, m MCPServer) (Connection, error) {
	d, err := s.definition(integration)
	if err != nil {
		return Connection{}, err
	}

	if !d.IsMCP() {
		return Connection{}, fmt.Errorf("%w: %s is not an MCP server", ErrInvalid, d.ID)
	}

	if s.mcp == nil {
		return Connection{}, fmt.Errorf("%w: this control plane speaks to no MCP server", orchestration.ErrUnavailable)
	}

	if !orchestration.ValidConnectionLabel(label) {
		return Connection{}, fmt.Errorf("%w: a name is lower-case letters, digits and dashes, such as context7",
			ErrInvalid)
	}

	u, err := mcpclient.CheckURL(m.URL)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	for _, t := range []*time.Duration{m.ConnectTimeout, m.CallTimeout} {
		if t == nil {
			continue
		}

		if err := mcpclient.CheckTimeout(*t); err != nil {
			return Connection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}

	if m.Headers != nil {
		if err := checkHeaders(m.Headers); err != nil {
			return Connection{}, err
		}
	}

	secret := connectionSecretName(d.ID, label)
	if err := s.keepMCPHeaders(ctx, d, label, secret, m.Headers); err != nil {
		return Connection{}, err
	}

	saved, err := s.store.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: d.ID, Label: label, Account: u.Host, Secret: secret, Address: u.String(),
	}, m.Chats)
	if err != nil {
		return Connection{}, err
	}

	if m.ConnectTimeout != nil || m.CallTimeout != nil {
		if saved, err = s.store.SetConnectionTimeouts(ctx, d.ID, label, m.ConnectTimeout, m.CallTimeout); err != nil {
			return Connection{}, err
		}
	}

	s.checkMCP(ctx, d, saved)

	if again, err := s.store.ConnectionOf(ctx, d.ID, label); err == nil {
		saved = again
	}

	return s.view(ctx, d, saved), nil
}

// keepMCPHeaders seals a server's headers, as one JSON object; nil keeps the ones kept, or none for a new label.
func (s *Service) keepMCPHeaders(ctx context.Context, d Definition, label, secret string, headers map[string]string,
) error {
	_, err := s.vault.Get(ctx, secret)

	switch {
	case err == nil && headers == nil:
		return nil
	case err != nil && !errors.Is(err, vault.ErrNotFound):
		return vaultError(err)
	case headers == nil:
		headers = map[string]string{}
	}

	raw, err := json.Marshal(headers)
	if err != nil {
		return fmt.Errorf("sealing the headers: %w", err)
	}

	payload := vault.Payload{vault.KeyValue: string(raw)}

	_, err = s.vault.Create(ctx, vault.NewSecret{
		Name: secret, Kind: vault.KindGeneric, Payload: payload,
		Metadata: map[string]string{
			"integration": d.ID, "connection": label, "what": "the headers an MCP server is sent with",
		},
	})
	if errors.Is(err, vault.ErrConflict) {
		_, err = s.vault.Rotate(ctx, secret, payload)
	}

	if err != nil {
		return vaultError(err)
	}

	return nil
}

// checkHeaders refuses what is not a header a request can carry, before anything is kept: a name must be a token
// (RFC 9110), a value one line.
func checkHeaders(headers map[string]string) error {
	if len(headers) > maxMCPHeaders {
		return fmt.Errorf("%w: an MCP server is sent at most %d headers", ErrInvalid, maxMCPHeaders)
	}

	size := 0

	for name, value := range headers {
		size += len(name) + len(value)

		if name == "" || strings.IndexFunc(name, func(r rune) bool { return !isTokenChar(r) }) >= 0 {
			return fmt.Errorf("%w: %q is not a header's name", ErrInvalid, name)
		}

		if value == "" || strings.ContainsAny(value, "\r\n\x00") {
			// The value is a secret: the error names the header only.
			return fmt.Errorf("%w: the value of header %s is empty or not one line", ErrInvalid, name)
		}

		switch http.CanonicalHeaderKey(name) {
		case "Host", "Content-Length", "Content-Type", "Accept", "Mcp-Session-Id", "Mcp-Protocol-Version",
			"Mcp-Method", "Mcp-Name", "Last-Event-Id":
			return fmt.Errorf("%w: header %s is the client's own", ErrInvalid, name)
		}
	}

	if size > maxMCPHeaderBytes {
		return fmt.Errorf("%w: the headers of an MCP server are at most %d bytes", ErrInvalid, maxMCPHeaderBytes)
	}

	return nil
}

func isTokenChar(r rune) bool {
	return r < 0x7f && r > 0x20 && !strings.ContainsRune(`"(),/:;<=>?@[\]{}`, r)
}

func headerNames(headers map[string]string) []string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, http.CanonicalHeaderKey(name))
	}

	sort.Strings(names)

	return names
}

// mcpServer is a server's Connection as the client speaks to it, its headers opened.
func (s *Service) mcpServer(ctx context.Context, conn orchestration.Connection) (mcpclient.Server, error) {
	opened, err := s.vault.Open(ctx, conn.Secret)
	if err != nil {
		return mcpclient.Server{}, vaultError(err)
	}

	var headers map[string]string
	if err := json.Unmarshal([]byte(opened.Payload[vault.KeyValue]), &headers); err != nil {
		return mcpclient.Server{}, errors.New("the headers kept for this server cannot be read; add it again")
	}

	return mcpclient.Server{
		URL: conn.Address, Headers: headers, ConnectTimeout: conn.ConnectTimeout, CallTimeout: conn.CallTimeout,
	}, nil
}

// checkMCP reads a server's status and keeps it: a server that asks for a sign-in marks its Connection as needing
// one, as an account the service refused, and one that answers clears it.
func (s *Service) checkMCP(ctx context.Context, d Definition, conn orchestration.Connection) {
	key := accountKey(d.ID, conn.Label)

	s.mu.Lock()
	s.mcpStatus[key] = MCPStatus{State: mcpclient.StateFetchingTools}
	s.mu.Unlock()

	var got mcpclient.Status

	if srv, err := s.mcpServer(ctx, conn); err != nil {
		got = mcpclient.Status{State: mcpclient.StateError, Reason: err.Error()}
	} else {
		got = s.mcp.Check(ctx, srv)
	}

	status := MCPStatus{
		State: got.State, Reason: got.Reason, Protocol: got.Protocol, CheckedAt: s.clock.Now(),
		Tools: make([]string, 0, len(got.Tools)),
	}
	for _, t := range got.Tools {
		status.Tools = append(status.Tools, t.Name)
	}

	s.mu.Lock()
	// A server removed while it was checked stays removed.
	if _, ok := s.mcpStatus[key]; ok {
		s.mcpStatus[key] = status
	}
	s.mu.Unlock()

	if failed := got.State == mcpclient.StateNeedsSignIn; failed != conn.SignInFailed {
		_ = s.store.SetConnectionSignInFailed(ctx, d.ID, conn.Label, failed)
	}
}

// mcpView is a server's status as last read. A server not read since the control plane started is read now, in
// the background, and is fetching tools until then.
func (s *Service) mcpView(ctx context.Context, d Definition, c orchestration.Connection) *MCPStatus {
	key := accountKey(d.ID, c.Label)

	s.mu.Lock()
	status, known := s.mcpStatus[key]

	if !known && s.mcp != nil {
		status = MCPStatus{State: mcpclient.StateFetchingTools}
		s.mcpStatus[key] = status
	}
	s.mu.Unlock()

	if !known && s.mcp != nil {
		// Bounded by the server's connect timeout; not by the request that asked, which may end first.
		go s.checkMCP(context.WithoutCancel(ctx), d, c)
	}

	status.Tools = slices.Clone(status.Tools)
	status.ConnectTimeout, status.CallTimeout = c.ConnectTimeout, c.CallTimeout

	if status.ConnectTimeout == 0 {
		status.ConnectTimeout = mcpclient.DefaultConnectTimeout
	}

	if status.CallTimeout == 0 {
		status.CallTimeout = mcpclient.DefaultCallTimeout
	}

	if srv, err := s.mcpServer(ctx, c); err == nil {
		status.Headers = headerNames(srv.Headers)
	}

	return &status
}

// checkMCPAgain reads a server's status again: the owner's "Check again".
func (s *Service) checkMCPAgain(ctx context.Context, d Definition, label string) (Connection, error) {
	if s.mcp == nil {
		return Connection{}, fmt.Errorf("%w: this control plane speaks to no MCP server", orchestration.ErrUnavailable)
	}

	conn, err := s.store.ConnectionOf(ctx, d.ID, label)
	if err != nil {
		return Connection{}, err
	}

	s.checkMCP(ctx, d, conn)

	if conn, err = s.store.ConnectionOf(ctx, d.ID, label); err != nil {
		return Connection{}, err
	}

	return s.view(ctx, d, conn), nil
}

// forgetMCP removes a server's Connection, its status and its headers.
func (s *Service) forgetMCP(ctx context.Context, d Definition, conn orchestration.Connection) error {
	if _, err := s.store.RemoveConnection(ctx, d.ID, conn.Label); err != nil {
		return err
	}

	s.mu.Lock()
	delete(s.mcpStatus, accountKey(d.ID, conn.Label))
	s.mu.Unlock()

	if err := s.vault.Delete(ctx, conn.Secret); err != nil && !errors.Is(err, vault.ErrNotFound) {
		return vaultError(err)
	}

	return nil
}
