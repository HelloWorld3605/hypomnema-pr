package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// Remote MCP servers as an Integration (issue #1772, decisions 1, 6, 8 and 11): each server is a Connection
// mcp:<label>, with its address, the headers it is sent with and its timeouts. The control plane is the client
// (mcpclient): no agent and no node ever holds a server's credential, as Coder's chat loop, Onyx and Omnigent keep
// it on their server. The headers are sealed in the vault, as every Connection's credential, together with the
// address they are sent to: a check reads both from one version of the secret, so a key is never sent to an address
// it was not given for, even while the owner moves the server. The Connection keeps the address too, to be shown,
// and the timeouts. A server's status is read when it is added, when the owner checks it again, and once after a
// restart, as Coder lists a server's tools when it connects (agent/x/agentmcp/manager.go:761-850).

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
	// Auth is how the server is signed in to (MCPAuthNone, MCPAuthHeaders or MCPAuthOAuth); nil keeps a label's
	// own, and a new one is headers when it has some, else none. none clears the headers; oauth keeps them, but
	// for Authorization, which OAuth sends.
	Auth *string
	// ConnectTimeout and CallTimeout are the server's own; nil keeps a label's own, and zero is the client's default
	// (10 s, 60 s).
	ConnectTimeout *time.Duration
	CallTimeout    *time.Duration
	// Chats is the owner's choice of "Use in chats" (issue #1412); nil keeps a label's own, and a new one starts
	// off, as every Connection that is not the owner's own account.
	Chats *bool
	// ToolsInclude and ToolsExclude are the names of the server's tools agents are given, or are not (decision 9):
	// nil keeps a label's own, and an empty list clears it.
	ToolsInclude *[]string
	ToolsExclude *[]string
	// Events is the owner's switch for the server's events (decision 20, mcpevents.go): nil keeps a label's own,
	// and a new server starts off.
	Events *bool
	// Workers is the owner's switch that gives the server to every worker (PR 9; orchestration's
	// connectionworkers.go): nil keeps a label's own, and a new server starts off.
	Workers *bool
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
	// Auth is how it is signed in to: none, headers or oauth. Issuer is, for oauth, the authorization server whose
	// sign-in it uses, once known.
	Auth   string
	Issuer string
	// ConnectTimeout and CallTimeout are the ones in force: the server's own, or the defaults.
	ConnectTimeout time.Duration
	CallTimeout    time.Duration
	// ToolsInclude and ToolsExclude are the names of the tools agents are given, or are not: none is every tool.
	ToolsInclude []string
	ToolsExclude []string
	// Events is what the control plane holds of its events (decision 20); nil when it takes none.
	Events *MCPEventsStatus
	// Workers says the server is given to every worker (PR 9), the owner's switch.
	Workers bool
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

	if m.ConnectTimeout != nil {
		if err := mcpclient.CheckConnectTimeout(*m.ConnectTimeout); err != nil {
			return Connection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}

	if m.CallTimeout != nil {
		if err := mcpclient.CheckTimeout(*m.CallTimeout); err != nil {
			return Connection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}

	if m.Headers != nil {
		if err := checkHeaders(m.Headers); err != nil {
			return Connection{}, err
		}
	}

	if m.Auth != nil {
		switch *m.Auth {
		case MCPAuthNone, MCPAuthHeaders, MCPAuthOAuth:
		default:
			return Connection{}, fmt.Errorf("%w: a server's auth is none, headers or oauth", ErrInvalid)
		}
	}

	for _, names := range []*[]string{m.ToolsInclude, m.ToolsExclude} {
		if names != nil {
			if err := checkToolFilter(*names); err != nil {
				return Connection{}, err
			}
		}
	}

	saved, err := s.saveMCP(ctx, d, label, u.String(), u.Host, m)
	if err != nil {
		return Connection{}, err
	}

	s.checkMCP(ctx, d, saved)
	s.pokeEvents()

	if again, err := s.store.ConnectionOf(ctx, d.ID, label); err == nil {
		saved = again
	}

	return s.view(ctx, d, saved), nil
}

// sealedMCP is what the vault holds of a server: the address its headers are sent to, and the headers; for a server
// signed in to with OAuth, its auth and the issuer whose sign-in it uses, once known. The tokens are the issuer's,
// kept apart (mcpoauth.go).
type sealedMCP struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Auth    string            `json:"auth,omitempty"`
	Issuer  string            `json:"issuer,omitempty"`
	// ClientID is the client the grant at Issuer was issued to; with the address it is what the grant is scoped to.
	ClientID string `json:"client_id,omitempty"`
	// EventsBinding and EventsSecret are the callback binding and the whsec_ signing secret of the server's event
	// subscriptions (mcpevents.go), made at its first subscribe. They are kept while the address and the credential
	// stay; a change of either makes new ones, so the subscriptions of the one before are refused.
	EventsBinding string `json:"events_binding,omitempty"`
	EventsSecret  string `json:"events_secret,omitempty"`
}

// sameCredential says two versions of a server are spoken to at the same address with the same credential.
func (m sealedMCP) sameCredential(other sealedMCP) bool {
	return m.URL == other.URL && m.auth() == other.auth() && m.Issuer == other.Issuer &&
		m.ClientID == other.ClientID && maps.Equal(m.Headers, other.Headers)
}

// auth is how the server is signed in to.
func (m sealedMCP) auth() string {
	switch {
	case m.Auth == MCPAuthOAuth:
		return MCPAuthOAuth
	case len(m.Headers) > 0:
		return MCPAuthHeaders
	default:
		return MCPAuthNone
	}
}

// withAuth is what a change makes of a server's auth: its headers, its auth, its issuer and the client its sign-in
// was made with, which a new address or another auth forgets, since the new one may have another authorization
// server and another grant. A change that keeps both keeps them, so its sign-in stays.
// givenHeaders says the change gave headers of its own.
func (m sealedMCP) withAuth(before sealedMCP, auth *string, givenHeaders bool) (sealedMCP, error) {
	m.Auth, m.Issuer, m.ClientID = before.Auth, before.Issuer, before.ClientID

	if auth != nil {
		switch *auth {
		case MCPAuthNone:
			if givenHeaders {
				return sealedMCP{}, fmt.Errorf("%w: auth none sends no header; give headers with auth headers",
					ErrInvalid)
			}

			m.Headers, m.Auth = map[string]string{}, ""
		case MCPAuthHeaders:
			m.Auth = ""
		case MCPAuthOAuth:
			m.Auth = MCPAuthOAuth
		}
	}

	if auth != nil && *auth == MCPAuthHeaders && len(m.Headers) == 0 {
		return sealedMCP{}, fmt.Errorf("%w: auth headers needs the headers the server is sent with", ErrInvalid)
	}

	if m.Auth == MCPAuthOAuth {
		kept := map[string]string{}

		for name, value := range m.Headers {
			if http.CanonicalHeaderKey(name) != "Authorization" {
				kept[name] = value
			} else if givenHeaders {
				return sealedMCP{}, fmt.Errorf("%w: a server signed in to with OAuth is sent its token as "+
					"Authorization; give it no Authorization header", ErrInvalid)
			}
		}

		// The headers it kept from before OAuth lose their Authorization.
		m.Headers = kept
	}

	if m.Auth != MCPAuthOAuth || m.URL != before.URL {
		m.Issuer, m.ClientID = "", ""
	}

	return m, nil
}

// saveMCP keeps a server's Connection, then seals its address with its headers. One change at a time: the headers a
// change keeps are the ones of the change before it. The vault is written last, since a check takes the address and
// the headers from it alone (mcpServer): until it is written, checks use the old pair, and once it is, the new.
// When anything after the Connection's first write fails, the Connection is put back as it was (restoreMCP), with
// a context of its own, so a request canceled half way leaves both the old address.
func (s *Service) saveMCP(ctx context.Context, d Definition, label, address, host string, m MCPServer,
) (orchestration.Connection, error) {
	s.mcpWriteMu.Lock()
	defer s.mcpWriteMu.Unlock()

	secret := connectionSecretName(d.ID, label)

	before, existed, err := s.openMCP(ctx, secret)
	if err != nil {
		return orchestration.Connection{}, err
	}

	previous, err := s.store.ConnectionOf(ctx, d.ID, label)
	hadPrevious := err == nil

	if err != nil && !errors.Is(err, orchestration.ErrNotFound) {
		return orchestration.Connection{}, err
	}

	sealed := sealedMCP{URL: address, Headers: m.Headers}
	if sealed.Headers == nil {
		sealed.Headers = before.Headers
	}

	if sealed.Headers == nil {
		sealed.Headers = map[string]string{}
	}

	if sealed, err = sealed.withAuth(before, m.Auth, len(m.Headers) > 0); err != nil {
		return orchestration.Connection{}, err
	}

	if sealed.sameCredential(before) {
		sealed.EventsBinding, sealed.EventsSecret = before.EventsBinding, before.EventsSecret
	}

	if m.Events != nil && s.events == nil {
		return orchestration.Connection{}, fmt.Errorf("%w: this control plane takes no MCP events",
			orchestration.ErrUnavailable)
	}

	saved, err := s.store.SaveServiceConnection(ctx, orchestration.Connection{
		Integration: d.ID, Label: label, Account: host, Secret: secret, Address: address,
	}, m.Chats)
	// A save is one transaction, but it reads the Connection back after its commit: a save that failed may have
	// been written, so it is put back as any other step that failed (issue #1796).
	if err == nil && (m.ConnectTimeout != nil || m.CallTimeout != nil) {
		saved, err = s.store.SetConnectionTimeouts(ctx, d.ID, label, m.ConnectTimeout, m.CallTimeout)
	}

	if err == nil && (m.ToolsInclude != nil || m.ToolsExclude != nil) {
		saved, err = s.store.SetConnectionToolFilter(ctx, d.ID, label, m.ToolsInclude, m.ToolsExclude)
	}

	if err == nil && m.Events != nil {
		saved, err = s.events.store.SetConnectionEvents(ctx, d.ID, label, *m.Events)
	}

	if err == nil && m.Workers != nil {
		saved, err = s.store.SetConnectionWorkers(ctx, d.ID, label, *m.Workers)
	}

	if err == nil {
		err = s.sealMCP(ctx, d, label, secret, sealed, existed)
	}

	if err != nil {
		s.restoreMCP(ctx, d, label, previous, hadPrevious)

		return orchestration.Connection{}, err
	}

	return saved, nil
}

// restoreTimeout bounds putting a Connection back after a change of it failed.
const restoreTimeout = 10 * time.Second

// restoreMCP puts a server's Connection back as it was before a change that failed after writing it, or removes it
// when there was none: its address, timeouts, tool lists and whether it needs a sign-in, which a save clears and its status,
// unchanged, still says (issue #1796). It runs on a context of its own: the change's may be what ended it. A restore
// that fails leaves the Connection showing the new address while the vault, never written, keeps the old pair, which
// checks use; the change already failed and says so.
func (s *Service) restoreMCP(ctx context.Context, d Definition, label string, previous orchestration.Connection,
	hadPrevious bool,
) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
	defer cancel()

	if !hadPrevious {
		_, _ = s.store.RemoveConnection(ctx, d.ID, label)

		return
	}

	chats := previous.Chats

	if _, err := s.store.SaveServiceConnection(ctx, previous, &chats); err != nil {
		return
	}

	_, _ = s.store.SetConnectionTimeouts(ctx, d.ID, label, &previous.ConnectTimeout, &previous.CallTimeout)
	_, _ = s.store.SetConnectionToolFilter(ctx, d.ID, label, &previous.ToolsInclude, &previous.ToolsExclude)
	_ = s.store.SetConnectionSignInFailed(ctx, d.ID, label, previous.SignInFailed)
	_, _ = s.store.SetConnectionWorkers(ctx, d.ID, label, previous.Workers)

	if s.events != nil {
		_, _ = s.events.store.SetConnectionEvents(ctx, d.ID, label, previous.Events)
	}
}

// openMCP is what the vault holds of a server; existed is false when it holds nothing.
func (s *Service) openMCP(ctx context.Context, secret string) (sealedMCP, bool, error) {
	opened, err := s.vault.Open(ctx, secret)
	if errors.Is(err, vault.ErrNotFound) {
		return sealedMCP{}, false, nil
	}

	if err != nil {
		return sealedMCP{}, false, vaultError(err)
	}

	var sealed sealedMCP
	if err := json.Unmarshal([]byte(opened.Payload[vault.KeyValue]), &sealed); err != nil || sealed.URL == "" {
		return sealedMCP{}, true, errors.New("what is kept of this server cannot be read; remove it and add it again")
	}

	return sealed, true, nil
}

// sealMCP writes a server's address and headers as one version of its secret.
func (s *Service) sealMCP(ctx context.Context, d Definition, label, secret string, sealed sealedMCP, existed bool,
) error {
	raw, err := json.Marshal(sealed)
	if err != nil {
		return fmt.Errorf("sealing the headers: %w", err)
	}

	payload := vault.Payload{vault.KeyValue: string(raw)}

	if existed {
		_, err = s.vault.Rotate(ctx, secret, payload)
	} else {
		_, err = s.vault.Create(ctx, vault.NewSecret{
			Name: secret, Kind: vault.KindGeneric, Payload: payload,
			Metadata: map[string]string{
				"integration": d.ID, "connection": label, "what": "an MCP server's address and the headers it is sent with",
			},
		})
	}

	if err != nil {
		return vaultError(err)
	}

	return nil
}

// checkHeaders refuses what is not a header a request can carry, before anything is kept: a name and a value as Go's
// HTTP transport sends them (httpguts, which it checks a request's headers with: no control byte but a tab, no DEL),
// and a value that is not empty.
func checkHeaders(headers map[string]string) error {
	if len(headers) > maxMCPHeaders {
		return fmt.Errorf("%w: an MCP server is sent at most %d headers", ErrInvalid, maxMCPHeaders)
	}

	size := 0

	for name, value := range headers {
		size += len(name) + len(value)

		if !httpguts.ValidHeaderFieldName(name) {
			return fmt.Errorf("%w: %q is not a header's name", ErrInvalid, name)
		}

		if strings.TrimSpace(value) == "" || !httpguts.ValidHeaderFieldValue(value) {
			// The value is a secret: the error names the header only.
			return fmt.Errorf("%w: the value of header %s is empty or holds a control character", ErrInvalid, name)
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

func headerNames(headers map[string]string) []string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, http.CanonicalHeaderKey(name))
	}

	sort.Strings(names)

	return names
}

// mcpServer is a server as the client speaks to it: its address and headers from one version of its secret, never
// the address of the Connection, which a change may have saved before or after them; for a server signed in to
// with OAuth, the tokens of its issuer, or none while its issuer is not known.
func (s *Service) mcpServer(ctx context.Context, conn orchestration.Connection) (mcpclient.Server, error) {
	srv, _, err := s.mcpSealedServer(ctx, conn)

	return srv, err
}

func (s *Service) mcpSealedServer(ctx context.Context, conn orchestration.Connection) (mcpclient.Server, sealedMCP,
	error,
) {
	sealed, existed, err := s.openMCP(ctx, conn.Secret)
	if err != nil {
		return mcpclient.Server{}, sealedMCP{}, err
	}

	if !existed {
		return mcpclient.Server{}, sealedMCP{}, errors.New("nothing is kept of this server's headers; add it again")
	}

	srv := mcpclient.Server{
		URL: sealed.URL, Headers: sealed.Headers, ConnectTimeout: conn.ConnectTimeout, CallTimeout: conn.CallTimeout,
	}

	if sealed.auth() == MCPAuthOAuth {
		srv.Issuer, srv.OAuthClient = sealed.Issuer, sealed.ClientID

		if sealed.Issuer == "" || sealed.ClientID == "" {
			srv.OAuth = noSignIn{label: conn.Label}
		} else {
			tokens := issuerTokens{s: s, issuer: sealed.Issuer, clientID: sealed.ClientID, resource: sealed.URL}
			srv.OAuth, srv.Secrets = tokens, tokens.secrets(ctx)
		}
	}

	return srv, sealed, nil
}

// checkMCP reads a server's status and keeps it: a server that asks for a sign-in marks its Connection as needing
// one, as an account the service refused, and one that answers clears it. Each check takes a generation as it
// starts; one that a later check, or the server's removal, superseded while it ran keeps nothing.
func (s *Service) checkMCP(ctx context.Context, d Definition, conn orchestration.Connection) {
	key := accountKey(d.ID, conn.Label)

	s.mcpMu.Lock()
	s.mcpSeq++
	generation := s.mcpSeq
	s.mcpGen[key] = generation
	s.mcpStatus[key] = MCPStatus{State: mcpclient.StateFetchingTools}
	s.mcpMu.Unlock()

	var got mcpclient.Status

	srv, sealed, err := s.mcpSealedServer(ctx, conn)
	if err == nil && sealed.auth() == MCPAuthOAuth && sealed.Issuer == "" {
		// Someone may have signed in at its authorization server already, through another server. Discovery also
		// tells an authorization server that is down (a 503) from one that asks for a sign-in.
		if err = s.adoptIssuer(ctx, d, conn, srv); err == nil {
			srv, _, err = s.mcpSealedServer(ctx, conn)
		}
	}

	if err != nil {
		got = mcpclient.Status{State: mcpclient.StateError, Reason: err.Error()}
	} else {
		got = s.mcp.Check(ctx, srv)
	}

	status := MCPStatus{
		State: got.State, Reason: got.Reason, Protocol: got.Protocol, CheckedAt: s.clock.Now(),
		// The names as they may be shown: one that holds a value of the headers sent has it hidden.
		Tools: append(make([]string, 0, len(got.ToolNames)), got.ToolNames...),
	}

	// Held while the flag is written too, so that a later check's flag is never written before this one's.
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()

	if s.mcpGen[key] != generation {
		return
	}

	s.mcpStatus[key] = status
	_ = s.store.SetConnectionSignInFailed(ctx, d.ID, conn.Label, got.State == mcpclient.StateNeedsSignIn)
}

// mcpView is a server's status as last read. A server not read since the control plane started is read now, in
// the background, and is fetching tools until then.
func (s *Service) mcpView(ctx context.Context, d Definition, c orchestration.Connection) *MCPStatus {
	key := accountKey(d.ID, c.Label)

	s.mcpMu.Lock()
	status, known := s.mcpStatus[key]

	if !known && s.mcp != nil {
		status = MCPStatus{State: mcpclient.StateFetchingTools}
		s.mcpStatus[key] = status
	}
	s.mcpMu.Unlock()

	if !known && s.mcp != nil {
		// Bounded by the server's connect timeout; not by the request that asked, which may end first.
		go s.checkMCP(context.WithoutCancel(ctx), d, c)
	}

	status.Tools = slices.Clone(status.Tools)
	status.ConnectTimeout, status.CallTimeout = c.ConnectTimeout, c.CallTimeout
	status.ToolsInclude, status.ToolsExclude = slices.Clone(c.ToolsInclude), slices.Clone(c.ToolsExclude)
	status.Events = s.eventsView(c)
	status.Workers = c.Workers

	if status.ConnectTimeout == 0 {
		status.ConnectTimeout = mcpclient.DefaultConnectTimeout
	}

	if status.CallTimeout == 0 {
		status.CallTimeout = mcpclient.DefaultCallTimeout
	}

	if sealed, existed, err := s.openMCP(ctx, c.Secret); err == nil && existed {
		status.Headers = headerNames(sealed.Headers)
		status.Auth, status.Issuer = sealed.auth(), sealed.Issuer

		// A sign-in that ended since the last check (a refused refresh) is said at once, with what starts another.
		// A server whose last check failed for another cause, such as a 503, keeps that reason: it asks for no
		// sign-in.
		if status.Auth == MCPAuthOAuth && status.State != mcpclient.StateFetchingTools {
			ok, why := false, "nobody signed in"
			if sealed.Issuer != "" && sealed.ClientID != "" {
				ok, why = (issuerTokens{
					s: s, issuer: sealed.Issuer, clientID: sealed.ClientID, resource: sealed.URL,
				}).usable(ctx)
			}

			ended := sealed.Issuer != "" && !ok
			if status.State == mcpclient.StateNeedsSignIn || ended || (status.State == mcpclient.StateConnected && !ok) {
				if ok {
					why = status.Reason
				}

				status.State, status.Protocol, status.Tools = mcpclient.StateNeedsSignIn, "", []string{}
				status.Reason = fmt.Sprintf("%s; sign in with `hypomnema integrations mcp signin %s`", why, c.Label)
			}
		}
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

	// The agents' list of its tools is read again too.
	s.listAgain(label)
	s.checkMCP(ctx, d, conn)

	if conn, err = s.store.ConnectionOf(ctx, d.ID, label); err != nil {
		return Connection{}, err
	}

	return s.view(ctx, d, conn), nil
}

// forgetMCP removes a server's Connection, its status and its headers. The headers go last, since the vault keeps a
// secret a Connection names; when they cannot go, the removal fails and a later one deletes them
// (forgetMCPHeaders), so it never says done while they stay.
func (s *Service) forgetMCP(ctx context.Context, d Definition, conn orchestration.Connection) error {
	// Its events end first, while its credential is in the vault; no pass subscribes it again until it is gone.
	if s.events != nil {
		s.events.run.Lock()
		defer s.events.run.Unlock()

		s.stopEvents(ctx, conn)
	}

	s.mcpWriteMu.Lock()
	defer s.mcpWriteMu.Unlock()

	if _, err := s.store.RemoveConnection(ctx, d.ID, conn.Label); err != nil {
		return err
	}

	s.mcpMu.Lock()
	key := accountKey(d.ID, conn.Label)
	delete(s.mcpStatus, key)
	delete(s.mcpGen, key)
	s.mcpMu.Unlock()
	s.forgetLive(conn.Label)

	if err := s.vault.Delete(ctx, conn.Secret); err != nil && !errors.Is(err, vault.ErrNotFound) {
		return fmt.Errorf("the server is removed, but its headers are still in the vault; remove it again: %w",
			vaultError(err))
	}

	return nil
}

// forgetMCPHeaders deletes the headers a removal left in the vault; false when there were none.
func (s *Service) forgetMCPHeaders(ctx context.Context, d Definition, label string) (bool, error) {
	s.mcpWriteMu.Lock()
	defer s.mcpWriteMu.Unlock()

	if _, err := s.store.ConnectionOf(ctx, d.ID, label); err == nil {
		return false, nil
	}

	err := s.vault.Delete(ctx, connectionSecretName(d.ID, label))
	if errors.Is(err, vault.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, vaultError(err)
	}

	return true, nil
}
