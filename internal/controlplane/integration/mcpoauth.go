package integration

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// OAuth for remote MCP servers (issue #1772, decisions 4, 5, 6 and 11). A server whose auth is oauth is signed in to
// by the owner, once, at its authorization server; the tokens are kept in the vault under that server's issuer, so
// that every server of one issuer, and every Bot and worker given any of them, uses the one sign-in (decision 5;
// Onyx's shared mode). The client Hypomnema signs in as is its Client ID Metadata Document, served by the control
// plane at MCPClientMetadataPath on its public URL, as Onyx serves its own (onyx
// backend/onyx/server/features/mcp/client_metadata.py:9-24), or a client the owner registered by hand when the
// authorization server takes no metadata document; its secret is kept in the vault under the issuer too. When the
// owner gave none and the authorization server has a registration endpoint (RFC 7591), a public client is registered
// there once and kept in the vault for its issuer and callback, as Codex falls back to dynamic registration
// (codex-rs/rmcp-client/src/oauth_client_registration.rs; owner, 2026-12-04, after Mobbin's Supabase Auth took no
// metadata document).
//
// The browser comes back to MCPCallbackPath when the authorization server sends its issuer back and says so (RFC
// 9207); otherwise to MCPCallbackPath/<the server's callback id> (mcpclient.CallbackID), the mix-up defense of RFC
// 9700 §4.4.2.2 that Codex takes (oauth_callback.rs), and the metadata document of such a sign-in is served at
// MCPClientMetadataPath/<the same id>, naming that callback, as Codex's is at .../<callback id>/client.json.
//
// The sign-in runs go-sdk's handler (mcpclient.SignIn) on the control plane: it starts from the owner's request,
// which gets the link; the authorization server sends the browser back to MCPCallbackPath, a page of the owner's
// session, whose state finds the sign-in waiting for it. The attempt lasts ten minutes and is used once, and it is
// the owner's: Onyx keeps an attempt by its user and its state, ten minutes at most, consumed once
// (backend/onyx/oauth/authorization_attempt.py:22, 96-124); Hypomnema has one owner, and only the owner may start it
// or come back to it.
//
// A token is refreshed only when it is needed: when it has expired, or when the server refused it with a 401; and
// one refresh at a time per issuer, through the vault's refresh of a token set, which lets one refresher exchange a
// refresh token and the others take its answer (vault/refresh.go). A refresh the authorization server refuses marks
// the tokens as needing a sign-in, as Coder marks a refresh's permanent failure
// (coderd/x/chatd/mcpclient/mcpclient.go, refreshClaimedUserToken); a token that a refresh after a 401 gave, refused
// too, does the same, so a server that refuses every token never makes the control plane refresh again and again.

// Where the control plane serves the metadata document and receives the browser, under its public URL.
const (
	MCPClientMetadataPath = "/api/v1/integrations/mcp/oauth/client-metadata"
	MCPCallbackPath       = "/api/v1/integrations/mcp/oauth/callback"
)

// The auth of a remote MCP server.
const (
	MCPAuthNone    = "none"
	MCPAuthHeaders = "headers"
	MCPAuthOAuth   = "oauth"
)

// mcpSignInTimeout is how long an MCP sign-in waits for the browser: Onyx's attempt lasts ten minutes at most
// (MAX_AUTHORIZATION_ATTEMPT_TTL_SECONDS).
const mcpSignInTimeout = 10 * time.Minute

// MCPClient is a client the owner registered at an authorization server by hand: its id, and its secret when it is
// a confidential one.
type MCPClient struct {
	ID     string
	Secret string
}

// mcpSignIn is an MCP sign-in waiting for the browser, then its result.
type mcpSignIn struct {
	// state is the state of the link, which the callback must bring back; delivered says a callback came.
	state     string
	delivered bool
	// registered says the client was registered at the authorization server's registration endpoint
	// (registeredClient).
	registered bool
	// config is the server as the sign-in started: its address, headers, auth and issuer, hashed. A completion whose
	// server is not that one anymore is refused before the code is exchanged.
	config   string
	link     chan string
	callback chan mcpCallback
	// done is closed when the sign-in ended, with conn or err.
	done chan struct{}
	conn Connection
	err  error
}

// mcpCallback is what the browser came back with.
type mcpCallback struct {
	got mcpclient.Callback
	err error
}

// WithMCPOAuth sets the control plane's public URL, where the authorization servers send the browser back and read
// its Client ID Metadata Document; without it no MCP server can be signed in to.
func (s *Service) WithMCPOAuth(publicURL string) *Service {
	s.mcpPublic = strings.TrimSuffix(strings.TrimSpace(publicURL), "/")

	return s
}

// mcpRedirect is the callback the authorization servers send the browser back to, which a server that is not
// issuer-bound has its own path under (mcpclient.Discovery.RedirectURL).
func (s *Service) mcpRedirect() (string, error) {
	u, err := url.Parse(s.mcpPublic)
	if s.mcpPublic == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("%w: signing in to an MCP server takes the control plane's public URL "+
			"(HYPOMNEMA_PUBLIC_URL), which the browser comes back to", orchestration.ErrUnavailable)
	}

	return s.mcpPublic + MCPCallbackPath, nil
}

// mcpMetadataURL is the address of the Client ID Metadata Document a sign-in to the server at serverURL uses: the
// shared one when its authorization server is issuer-bound, else the server's own, whose callback is the server's
// (Codex's .../<callback id>/client.json). An https one only, as the draft asks; empty when the control plane has none.
func (s *Service) mcpMetadataURL(found mcpclient.Discovery, serverURL string) string {
	if !strings.HasPrefix(s.mcpPublic, "https://") {
		return ""
	}

	return found.RedirectURL(s.mcpPublic+MCPClientMetadataPath, serverURL)
}

// isMetadataDocument says whether a client's id is one of Hypomnema's metadata documents.
func (s *Service) isMetadataDocument(clientID string) bool {
	base := s.mcpPublic + MCPClientMetadataPath

	return strings.HasPrefix(s.mcpPublic, "https://") && (clientID == base || strings.HasPrefix(clientID, base+"/"))
}

// MCPClientMetadata is the Client ID Metadata Document the control plane serves: the shared one for an empty
// callbackID, else the one of the server whose callback id it is. ErrUnavailable when its public URL is not an https
// one; ErrNotFound for an id that is not the shape of one.
func (s *Service) MCPClientMetadata(callbackID string) (mcpclient.MetadataDocument, error) {
	if !strings.HasPrefix(s.mcpPublic, "https://") {
		return mcpclient.MetadataDocument{}, fmt.Errorf("%w: the control plane's public URL (HYPOMNEMA_PUBLIC_URL) "+
			"is not an https one", orchestration.ErrUnavailable)
	}

	id, redirect := s.mcpPublic+MCPClientMetadataPath, s.mcpPublic+MCPCallbackPath
	if callbackID != "" {
		if !mcpclient.ValidCallbackID(callbackID) {
			return mcpclient.MetadataDocument{}, fmt.Errorf("%w: no metadata document %q", ErrNotFound, callbackID)
		}

		id, redirect = id+"/"+callbackID, redirect+"/"+callbackID
	}

	return mcpclient.NewMetadataDocument(id, redirect), nil
}

// issuerKey is an issuer as its tokens are kept: without a trailing slash, which RFC 8414 §3.3 tells to ignore, as
// the SDK compares issuers (internal/authutil, IssuersEqual).
func issuerKey(issuer string) string { return strings.TrimSuffix(issuer, "/") }

// mcpTokensName is the name of a grant's tokens: one authorization server, one client and one authorized server
// (RFC 8707's resource). A grant is never sent to another server or by another client, even at the same issuer.
func mcpTokensName(issuer, clientID, resource string) string {
	sum := sha256.Sum256([]byte(issuerKey(issuer) + "\x00" + clientID + "\x00" + resource))

	return "mcp-oauth-" + hex.EncodeToString(sum[:16])
}

// mcpClientName is a grant's client: one authorization server and one client id. Its secret is here for a refresh.
func mcpClientName(issuer, clientID string) string {
	sum := sha256.Sum256([]byte(issuerKey(issuer) + "\x00" + clientID))

	return "mcp-client-" + hex.EncodeToString(sum[:16])
}

// mcpClientLast is the client signed in with last at an issuer, which a later sign-in there takes again when it is
// given none.
func mcpClientLast(issuer string) string { return "mcp-client-" + issuerHash(issuer) }

func issuerHash(issuer string) string {
	sum := sha256.Sum256([]byte(issuerKey(issuer)))

	return hex.EncodeToString(sum[:16])
}

// mcpConfigKey is a server as a sign-in started it, hashed: a completion can tell its configuration changed.
func mcpConfigKey(sealed sealedMCP) string {
	raw, _ := json.Marshal(sealed) //nolint:errchkjson // strings and maps of strings always encode
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:16])
}

// mcpClientRecord is what refreshing an issuer's tokens takes: the token endpoint and the client the tokens were
// issued to. Kept as one secret, since a client's secret is in it. Registered says the client was registered at the
// issuer's registration endpoint for one callback, so the next sign-in there takes it again only for that callback
// (registeredClient), not as a client the owner gave.
type mcpClientRecord struct {
	Issuer     string `json:"issuer"`
	TokenURL   string `json:"token_url"`
	ClientID   string `json:"client_id"`
	Secret     string `json:"client_secret,omitempty"`
	AuthStyle  int    `json:"auth_style"`
	Registered bool   `json:"registered,omitempty"`
}

// mcpRegistration is a client registered at an issuer's registration endpoint for one callback (RFC 7591), kept so
// every later sign-in there takes it again. Kept as one secret, since a secret the authorization server gave is in it.
type mcpRegistration struct {
	Issuer          string    `json:"issuer"`
	Redirect        string    `json:"redirect_uri"`
	ClientID        string    `json:"client_id"`
	Secret          string    `json:"client_secret,omitempty"`
	SecretExpiresAt time.Time `json:"client_secret_expires_at,omitzero"`
}

// mcpRegistrationName is the vault secret of the client registered at an issuer for a callback.
func mcpRegistrationName(issuer, redirect string) string {
	sum := sha256.Sum256([]byte(issuerKey(issuer) + "\x00" + redirect))

	return "mcp-registered-" + hex.EncodeToString(sum[:16])
}

// mcpClientOf is the client a grant at issuer was issued to. A grant kept before its client was scoped (or whose
// scoped record went) falls back to the client last signed in with there, when it is the same client.
func (s *Service) mcpClientOf(ctx context.Context, issuer, clientID string) (mcpClientRecord, bool, error) {
	rec, ok, err := s.mcpClientRecord(ctx, mcpClientName(issuer, clientID))
	if err != nil || ok {
		return rec, ok, err
	}

	last, ok, err := s.mcpClientRecord(ctx, mcpClientLast(issuer))
	if err != nil || !ok || last.ClientID != clientID {
		return mcpClientRecord{}, false, err
	}

	return last, true, nil
}

// mcpClientLastOf is the client last signed in with at an issuer, which a later sign-in there takes again.
func (s *Service) mcpClientLastOf(ctx context.Context, issuer string) (mcpClientRecord, bool, error) {
	return s.mcpClientRecord(ctx, mcpClientLast(issuer))
}

func (s *Service) mcpClientRecord(ctx context.Context, name string) (mcpClientRecord, bool, error) {
	opened, err := s.vault.Open(ctx, name)
	if errors.Is(err, vault.ErrNotFound) {
		return mcpClientRecord{}, false, nil
	}

	if err != nil {
		return mcpClientRecord{}, false, vaultError(err)
	}

	var rec mcpClientRecord
	if err := json.Unmarshal([]byte(opened.Payload[vault.KeyValue]), &rec); err != nil {
		return mcpClientRecord{}, false, errors.New("the client kept for this authorization server cannot be read; " +
			"sign in again")
	}

	return rec, true, nil
}

// BeginMCP starts the owner's sign-in to the server mcp:<label>, whose auth is oauth: the server is asked how, and
// the answer is the link to open, once the SDK's handler has made it. client is a client registered by hand at the
// authorization server; without one, Hypomnema's metadata document is its client, or the client given at an earlier
// sign-in of the same authorization server when it takes no metadata document.
func (s *Service) BeginMCP(ctx context.Context, label string, client MCPClient) (SignIn, error) {
	d, err := s.definition(MCPID)
	if err != nil {
		return SignIn{}, err
	}

	if s.mcp == nil {
		return SignIn{}, fmt.Errorf("%w: this control plane speaks to no MCP server", orchestration.ErrUnavailable)
	}

	redirect, err := s.mcpRedirect()
	if err != nil {
		return SignIn{}, err
	}

	client.ID, client.Secret = strings.TrimSpace(client.ID), strings.TrimSpace(client.Secret)
	if len(client.ID) > maxClientBytes || len(client.Secret) > maxClientBytes ||
		strings.ContainsAny(client.ID+client.Secret, " \t\r\n") || (client.ID == "" && client.Secret != "") {
		return SignIn{}, fmt.Errorf("%w: a client is its id, and its secret when it has one, each one line without "+
			"spaces", ErrInvalid)
	}

	conn, err := s.store.ConnectionOf(ctx, d.ID, label)
	if err != nil {
		return SignIn{}, err
	}

	sealed, existed, err := s.openMCP(ctx, conn.Secret)
	if err != nil {
		return SignIn{}, err
	}

	if !existed || sealed.Auth != MCPAuthOAuth {
		return SignIn{}, fmt.Errorf("%w: mcp:%s is not signed in to with OAuth; set it so with `hypomnema "+
			"integrations mcp add %s --auth oauth`", ErrInvalid, label, label)
	}

	config := mcpConfigKey(sealed)

	srv := mcpclient.Server{
		URL: sealed.URL, Headers: sealed.Headers, ConnectTimeout: conn.ConnectTimeout, CallTimeout: conn.CallTimeout,
		Secrets: []string{client.Secret},
	}

	// Discovery and the link come within the server's connect timeout, within the request that asked.
	linkCtx, cancelLink := context.WithTimeout(ctx, srv.Timeout())
	defer cancelLink()

	found, err := s.mcp.Discover(linkCtx, srv)
	if err != nil {
		return SignIn{}, fmt.Errorf("%w: %w", ErrSignInFailed, err)
	}

	redirect = found.RedirectURL(redirect, srv.URL)

	signInClient, registered, err := s.mcpSignInClient(linkCtx, found, client, redirect, srv.URL, label)
	if err != nil {
		return SignIn{}, err
	}

	id := s.newID("signin")
	pending := &signIn{def: d, label: label, started: s.clock.Now(), mcp: &mcpSignIn{
		config: config, registered: registered, link: make(chan string, 1),
		callback: make(chan mcpCallback, 1), done: make(chan struct{}),
	}}

	flowCtx, cancelFlow := context.WithTimeout(context.WithoutCancel(ctx), mcpSignInTimeout)

	go s.runMCPSignIn(flowCtx, cancelFlow, id, pending, d, label, srv, found, signInClient)

	select {
	case link := <-pending.mcp.link:
		return SignIn{ID: id, URL: link, ExpiresIn: mcpSignInTimeout}, nil
	case <-pending.mcp.done:
		return SignIn{}, pending.mcp.err
	case <-linkCtx.Done():
		cancelFlow()

		return SignIn{}, fmt.Errorf("%w: the authorization server did not answer within the server's connect "+
			"timeout", ErrSignInFailed)
	}
}

// mcpSignInClient is the client a sign-in asks consent as, in the order MCP 2026-07-28 and Codex take them
// (oauth_client_registration.rs): the one the owner gave; else Hypomnema's metadata document, where the
// authorization server takes one; else the client the owner gave at an earlier sign-in there; else the client
// registered there for this callback, registered now when the authorization server has a registration endpoint
// (registered is true then). Without any, the owner is asked for one.
func (s *Service) mcpSignInClient(ctx context.Context, found mcpclient.Discovery, client MCPClient, redirect,
	serverURL, label string,
) (out mcpclient.SignInClient, registered bool, err error) {
	out = mcpclient.SignInClient{RedirectURL: redirect, ID: client.ID, Secret: client.Secret}
	if out.ID != "" {
		return out, false, nil
	}

	if metadata := s.mcpMetadataURL(found, serverURL); metadata != "" && found.MetadataDocument {
		out.MetadataDocument = metadata

		return out, false, nil
	}

	kept, ok, err := s.mcpClientLastOf(ctx, found.Issuer)
	if err != nil {
		return mcpclient.SignInClient{}, false, err
	}

	if ok && !kept.Registered && !s.isMetadataDocument(kept.ClientID) &&
		issuerKey(kept.Issuer) == issuerKey(found.Issuer) {
		out.ID, out.Secret = kept.ClientID, kept.Secret

		return out, false, nil
	}

	reg, ok, err := s.registeredClient(ctx, found, redirect)
	if err != nil {
		return mcpclient.SignInClient{}, false, err
	}

	if ok {
		out.ID, out.Secret = reg.ClientID, reg.Secret

		return out, true, nil
	}

	why := "takes no Client ID Metadata Document and has no registration endpoint"
	if found.MetadataDocument {
		why = "takes a Client ID Metadata Document, but the control plane's public URL is not an https one"
	}

	return mcpclient.SignInClient{}, false, fmt.Errorf("%w: the authorization server at %s %s; register a client "+
		"there whose redirect URI is %s and give it: `hypomnema integrations mcp signin %s --client-id ID "+
		"[--client-secret-file FILE]`", ErrInvalid, found.Issuer, why, redirect, label)
}

// registeredClient is the client registered at found's authorization server for redirect: the one kept, else one
// registered now and kept, when the authorization server has a registration endpoint. One whose secret ended is
// registered again. One registration at a time, so two sign-ins that start together register one client.
func (s *Service) registeredClient(ctx context.Context, found mcpclient.Discovery, redirect string,
) (mcpRegistration, bool, error) {
	s.mcpRegisterMu.Lock()
	defer s.mcpRegisterMu.Unlock()

	name := mcpRegistrationName(found.Issuer, redirect)

	opened, err := s.vault.Open(ctx, name)
	switch {
	case err == nil:
		var reg mcpRegistration
		if json.Unmarshal([]byte(opened.Payload[vault.KeyValue]), &reg) == nil && reg.ClientID != "" &&
			issuerKey(reg.Issuer) == issuerKey(found.Issuer) && reg.Redirect == redirect &&
			(reg.SecretExpiresAt.IsZero() || s.clock.Now().Before(reg.SecretExpiresAt)) {
			return reg, true, nil
		}
	case !errors.Is(err, vault.ErrNotFound):
		return mcpRegistration{}, false, vaultError(err)
	}

	if found.RegistrationURL == "" {
		return mcpRegistration{}, false, nil
	}

	got, err := s.mcp.Register(ctx, found, redirect)
	if err != nil {
		return mcpRegistration{}, false, fmt.Errorf("%w: %w", ErrSignInFailed, err)
	}

	reg := mcpRegistration{
		Issuer: issuerKey(found.Issuer), Redirect: redirect, ClientID: got.ID, Secret: got.Secret,
		SecretExpiresAt: got.SecretExpiresAt,
	}

	raw, err := json.Marshal(reg) //nolint:gosec // The record is the vault's secret, kept sealed.
	if err != nil {
		return mcpRegistration{}, false, fmt.Errorf("keeping the registered client: %w", err)
	}

	if err := s.putSecret(ctx, name, vault.KindGeneric, vault.Refreshed{
		Payload: vault.Payload{vault.KeyValue: string(raw)},
	}, map[string]string{
		"issuer": reg.Issuer, "client_id": reg.ClientID, "redirect_uri": redirect,
		"what": "the OAuth client registered at this issuer for this callback (RFC 7591)",
	}); err != nil {
		return mcpRegistration{}, false, err
	}

	return reg, true, nil
}

// forgetRegistration deletes the client registered at issuer for redirect, unless another replaced it since.
func (s *Service) forgetRegistration(ctx context.Context, issuer, redirect, clientID string) {
	s.mcpRegisterMu.Lock()
	defer s.mcpRegisterMu.Unlock()

	name := mcpRegistrationName(issuer, redirect)

	opened, err := s.vault.Open(ctx, name)
	if err != nil {
		return
	}

	var reg mcpRegistration
	if json.Unmarshal([]byte(opened.Payload[vault.KeyValue]), &reg) == nil && reg.ClientID != clientID {
		return
	}

	_ = s.vault.Delete(ctx, name)
}

// runMCPSignIn runs a sign-in to its end and keeps what it gave.
func (s *Service) runMCPSignIn(ctx context.Context, cancel context.CancelFunc, id string, pending *signIn,
	d Definition, label string, srv mcpclient.Server, found mcpclient.Discovery, client mcpclient.SignInClient,
) {
	defer cancel()

	grant, err := s.mcp.SignIn(ctx, srv, found, client, func(ctx context.Context, link string) (mcpclient.Callback,
		error,
	) {
		u, err := url.Parse(link)
		if err != nil || u.Query().Get("state") == "" {
			return mcpclient.Callback{}, errors.New("the sign-in's link has no state")
		}

		s.mu.Lock()
		s.dropOldSignIns(pending.started)
		pending.mcp.state = u.Query().Get("state")
		s.signIns[id] = pending
		s.mu.Unlock()

		pending.mcp.link <- link

		select {
		case back := <-pending.mcp.callback:
			return back.got, back.err
		case <-ctx.Done():
			return mcpclient.Callback{}, fmt.Errorf("the browser did not come back within %d minutes; start again",
				int(mcpSignInTimeout.Minutes()))
		}
	})

	var conn Connection
	if err == nil {
		conn, err = s.keepMCPGrant(ctx, d, label, grant, client, pending.mcp.registered, pending.mcp.config)
	}

	if err != nil {
		// A registered client may be why the sign-in failed (the authorization server deleted it since): it is
		// forgotten, so the next sign-in registers another, as go-sdk's handler forgets its registration when an
		// authorization fails (authorization_code.go:363-371).
		if pending.mcp.registered {
			s.forgetRegistration(context.WithoutCancel(ctx), found.Issuer, client.RedirectURL, client.ID)
		}

		err = fmt.Errorf("%w: %w", ErrSignInFailed, err)
	}

	pending.mcp.conn, pending.mcp.err = conn, err
	close(pending.mcp.done)
}

// dropOldSignIns forgets the sign-ins older than their time; s.mu is held.
func (s *Service) dropOldSignIns(now time.Time) {
	for old, p := range s.signIns {
		if now.Sub(p.started) > signInTimeout {
			delete(s.signIns, old)
		}
	}
}

// CompleteMCPCallback takes the browser back from the authorization server, on the control plane's page: the shared
// callback for an empty callbackID, else the server's own; its state finds the sign-in that waits for it, once, and
// the answer is that sign-in's end. A state that no sign-in waits for is refused, and the sign-in that waits keeps
// waiting; one that came back to another callback than its own is refused (mcpclient.SignIn).
func (s *Service) CompleteMCPCallback(ctx context.Context, callbackID string, query url.Values) (Connection, error) {
	state := query.Get("state")

	s.mu.Lock()

	var pending *signIn

	for _, p := range s.signIns {
		if p.mcp != nil && p.mcp.state != "" && !p.mcp.delivered &&
			subtle.ConstantTimeCompare([]byte(p.mcp.state), []byte(state)) == 1 &&
			s.clock.Now().Sub(p.started) <= mcpSignInTimeout {
			pending = p
		}
	}

	if pending != nil {
		pending.mcp.delivered = true
	}

	s.mu.Unlock()

	if pending == nil || len(query["state"]) != 1 {
		return Connection{}, fmt.Errorf("%w: no sign-in waits for this answer: it was completed, is older than %d "+
			"minutes, or the control plane restarted. Start it again", ErrNotFound, int(mcpSignInTimeout.Minutes()))
	}

	// The sign-in is the one the server was when it started: a server changed meanwhile would take a grant for
	// another address, client or auth. Refused before the code is exchanged.
	if err := s.checkMCPSignInConfig(ctx, pending); err != nil {
		pending.mcp.callback <- mcpCallback{err: err}

		return Connection{}, err
	}

	redirect := s.mcpPublic + MCPCallbackPath
	if callbackID != "" {
		redirect += "/" + callbackID
	}

	back := mcpCallback{got: mcpclient.Callback{Code: query.Get("code"), State: state, Iss: query.Get("iss"),
		Redirect: redirect}}

	switch {
	case query.Get("error") != "":
		back.err = fmt.Errorf("the authorization server did not sign in: %s", oauthErrorCode(query.Get("error")))
	case len(query["code"]) != 1 || back.got.Code == "":
		back.err = errors.New("the authorization server sent no code back")
	case len(query["iss"]) > 1:
		back.err = errors.New("the authorization server sent more than one issuer back")
	}

	pending.mcp.callback <- back

	return waitMCPSignIn(ctx, pending)
}

// checkMCPSignInConfig says whether the server a sign-in waits for is still the one it started with. A completion of
// another is refused: its code is for an authorization server and a resource the server no longer has.
func (s *Service) checkMCPSignInConfig(ctx context.Context, pending *signIn) error {
	if pending.mcp.config == "" {
		return nil
	}

	sealed, existed, err := s.openMCP(ctx, connectionSecretName(pending.def.ID, pending.label))
	if err != nil {
		return err
	}

	if existed && sealed.Auth == MCPAuthOAuth && mcpConfigKey(sealed) == pending.mcp.config {
		return nil
	}

	return fmt.Errorf("%w: mcp:%s was changed while it waited for the browser; start the sign-in again",
		ErrSignInFailed, pending.label)
}

// oauthErrorCode is an OAuth error code as it may be repeated (RFC 6749 §4.1.2.1): its own words, which the
// authorization server and whoever sent the browser control, only when they are a code.
func oauthErrorCode(code string) string {
	for _, r := range code {
		if (r < 'a' || r > 'z') && r != '_' {
			return "an error"
		}
	}

	if len(code) > 64 {
		return "an error"
	}

	return code
}

// waitMCPSignIn waits for a sign-in's end.
func waitMCPSignIn(ctx context.Context, pending *signIn) (Connection, error) {
	select {
	case <-pending.mcp.done:
		return pending.mcp.conn, pending.mcp.err
	case <-ctx.Done():
		return Connection{}, fmt.Errorf("waiting for the sign-in: %w", ctx.Err())
	}
}

// completeMCP waits for a sign-in the browser completes on the control plane's page: the owner's command or page
// that started it learns how it ended. A wait that ends first leaves the sign-in for a later one.
func (s *Service) completeMCP(ctx context.Context, id string, pending *signIn) (Connection, error) {
	conn, err := waitMCPSignIn(ctx, pending)
	if ctx.Err() == nil {
		s.mu.Lock()
		delete(s.signIns, id)
		s.mu.Unlock()
	}

	return conn, err
}

// keepMCPGrant keeps what a sign-in gave: the client, then the grant's tokens, then the issuer and client on the
// server, which is checked again with them.
func (s *Service) keepMCPGrant(ctx context.Context, d Definition, label string, g mcpclient.Grant,
	client mcpclient.SignInClient, registered bool, config string,
) (Connection, error) {
	if err := s.keepMCPTokens(ctx, d, label, g, client, registered, config); err != nil {
		return Connection{}, err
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

func (s *Service) keepMCPTokens(ctx context.Context, d Definition, label string, g mcpclient.Grant,
	client mcpclient.SignInClient, registered bool, config string,
) error {
	s.mcpWriteMu.Lock()
	defer s.mcpWriteMu.Unlock()

	if g.ClientID == "" || g.Resource == "" {
		return errors.New("the sign-in gave no client or server its tokens are for; sign in again")
	}

	conn, err := s.store.ConnectionOf(ctx, d.ID, label)
	if err != nil {
		return err
	}

	sealed, existed, err := s.openMCP(ctx, conn.Secret)
	if err != nil {
		return err
	}

	if !existed || sealed.Auth != MCPAuthOAuth || sealed.URL != g.Resource || mcpConfigKey(sealed) != config {
		return fmt.Errorf("%w: mcp:%s was changed during the sign-in; start it again", ErrSignInFailed, label)
	}

	issuer := issuerKey(g.Issuer)
	name := mcpTokensName(issuer, g.ClientID, g.Resource)

	rec, err := json.Marshal(mcpClientRecord{ //nolint:gosec // The record is the vault's secret, kept sealed.
		Issuer: issuer, TokenURL: g.TokenURL, ClientID: g.ClientID, Secret: client.Secret, AuthStyle: g.AuthStyle,
		Registered: registered,
	})
	if err != nil {
		return fmt.Errorf("keeping the client: %w", err)
	}

	for _, name := range []string{mcpClientLast(issuer), mcpClientName(issuer, g.ClientID)} {
		if err := s.putSecret(ctx, name, vault.KindGeneric, vault.Refreshed{
			Payload: vault.Payload{vault.KeyValue: string(rec)},
		}, map[string]string{
			"issuer": issuer, "client_id": g.ClientID,
			"what": "the OAuth client a grant of this issuer is refreshed with",
		}); err != nil {
			return err
		}
	}

	// A server that gives no refresh token gives an access token alone: kept as one value, which expires.
	kind, payload := vault.KindGeneric, vault.Payload{vault.KeyValue: g.AccessToken}
	if g.RefreshToken != "" {
		kind, payload = vault.KindOAuthTokenSet, vault.Payload{
			vault.KeyAccessToken: g.AccessToken, vault.KeyRefreshToken: g.RefreshToken,
		}
		if g.Scope != "" {
			payload[vault.KeyScope] = g.Scope
		}
	}

	if err := s.putSecret(ctx, name, kind, vault.Refreshed{
		Payload: payload, AccessTokenExpiresAt: s.expiresAt(g),
	}, map[string]string{
		"issuer": issuer, "client_id": g.ClientID, "resource": g.Resource,
		"what": "the tokens of the owner's sign-in at this issuer, for this server",
	}); err != nil {
		return err
	}

	s.mcpMu.Lock()
	delete(s.mcpRefreshed, name)
	s.mcpMu.Unlock()

	sealed.Issuer, sealed.ClientID = issuer, g.ClientID

	return s.sealMCP(ctx, d, label, conn.Secret, sealed, true)
}

// expiresAt is when a grant's access token ends, by the service's clock; zero when the server did not say.
func (s *Service) expiresAt(g mcpclient.Grant) time.Time {
	if g.ExpiresIn <= 0 {
		return time.Time{}
	}

	return s.clock.Now().Add(g.ExpiresIn)
}

// putSecret creates a secret, or gives it its next version; one of another kind is made again.
func (s *Service) putSecret(ctx context.Context, name string, kind vault.Kind, value vault.Refreshed,
	metadata map[string]string,
) error {
	got, err := s.vault.Get(ctx, name)
	if err == nil && got.Kind != kind {
		if err := s.vault.Delete(ctx, name); err != nil {
			return vaultError(err)
		}

		err = vault.ErrNotFound
	}

	switch {
	case err == nil:
		_, err = s.vault.RotateTokenSet(ctx, name, value)
	case errors.Is(err, vault.ErrNotFound):
		_, err = s.vault.Create(ctx, vault.NewSecret{
			Name: name, Kind: kind, Payload: value.Payload, Metadata: metadata,
			AccessTokenExpiresAt: value.AccessTokenExpiresAt,
		})
	}

	if err != nil {
		return vaultError(err)
	}

	return nil
}

// issuerTokens are the tokens of one grant—an authorization server, the client they were issued to and the server
// they are for—as a session of that server sends them (mcpclient.Tokens).
type issuerTokens struct {
	s        *Service
	issuer   string
	clientID string
	resource string
}

// name is the grant's tokens in the vault.
func (t issuerTokens) name() string { return mcpTokensName(t.issuer, t.clientID, t.resource) }

// signInEnded is the error of an issuer whose tokens cannot be used.
func (t issuerTokens) signInEnded(why string) error {
	return fmt.Errorf("%w: %s at %s; sign in again", mcpclient.ErrSignInRequired, why, t.issuer)
}

func (t issuerTokens) open(ctx context.Context) (vault.Opened, error) {
	opened, err := t.s.vault.Open(ctx, t.name())
	if errors.Is(err, vault.ErrNotFound) {
		return vault.Opened{}, fmt.Errorf("%w: nobody signed in at %s", mcpclient.ErrSignInRequired, t.issuer)
	}

	if err != nil {
		return vault.Opened{}, vaultError(err)
	}

	if opened.LoginRequired {
		return vault.Opened{}, t.signInEnded("the sign-in ended")
	}

	return opened, nil
}

func accessOf(o vault.Opened) string {
	if a := o.Payload[vault.KeyAccessToken]; a != "" {
		return a
	}

	return o.Payload[vault.KeyValue]
}

// Token is the access token, refreshed first when it has expired, or has less than refreshLead left.
func (t issuerTokens) Token(ctx context.Context) (string, error) {
	opened, err := t.open(ctx)
	if err != nil {
		return "", err
	}

	if opened.AccessTokenExpiresAt == nil || opened.AccessTokenExpiresAt.Sub(t.s.clock.Now()) > refreshLead {
		return accessOf(opened), nil
	}

	if opened.Payload[vault.KeyRefreshToken] == "" {
		if opened.AccessTokenExpiresAt.After(t.s.clock.Now()) {
			return accessOf(opened), nil
		}

		return "", t.signInEnded("the access token expired and there is no refresh token")
	}

	return t.refresh(ctx, opened.Version)
}

// Refused hears that a server refused sent with a 401: it refreshes the tokens, unless they moved on since, or the
// token was itself what a refresh after a 401 gave, which then ends the sign-in.
func (t issuerTokens) Refused(ctx context.Context, sent string) error {
	name := t.name()

	opened, err := t.open(ctx)
	if err != nil {
		return err
	}

	if accessOf(opened) != sent {
		return nil
	}

	t.s.mcpMu.Lock()
	refreshedAt, refreshed := t.s.mcpRefreshed[name]
	t.s.mcpMu.Unlock()

	if opened.Payload[vault.KeyRefreshToken] == "" || (refreshed && refreshedAt == opened.Version) {
		if err := t.s.vault.MarkLoginRequired(ctx, name, opened.Version); err != nil {
			return vaultError(err)
		}

		return t.signInEnded("the server refused the access token")
	}

	if _, err := t.refresh(ctx, opened.Version); err != nil {
		return err
	}

	if again, err := t.s.vault.Open(ctx, name); err == nil {
		t.s.mcpMu.Lock()
		t.s.mcpRefreshed[name] = again.Version
		t.s.mcpMu.Unlock()
	}

	return nil
}

// refresh replaces the tokens through the vault, one refresh at a time; a refresh token the authorization server
// refuses for good ends the sign-in.
func (t issuerTokens) refresh(ctx context.Context, stale int) (string, error) {
	opened, err := t.s.vault.Refresh(ctx, t.name(), stale, func(ctx context.Context,
		current vault.Payload,
	) (vault.Refreshed, error) {
		rec, ok, err := t.s.mcpClientOf(ctx, t.issuer, t.clientID)
		if err != nil {
			return vault.Refreshed{}, err
		}

		if !ok {
			return vault.Refreshed{}, fmt.Errorf("%w: no client is kept for %s", vault.ErrLoginRejected, t.issuer)
		}

		if rec.ClientID != t.clientID {
			return vault.Refreshed{}, fmt.Errorf("%w: the client kept at %s is another; sign in again",
				vault.ErrLoginRejected, t.issuer)
		}

		g, err := t.s.mcp.Refresh(ctx, mcpclient.Grant{
			Issuer: t.issuer, Resource: t.resource, TokenURL: rec.TokenURL, AuthStyle: rec.AuthStyle,
			ClientID: rec.ClientID, RefreshToken: current[vault.KeyRefreshToken],
		}, rec.Secret)
		if errors.Is(err, mcpclient.ErrRefreshRefused) {
			return vault.Refreshed{}, fmt.Errorf("%w: %w", vault.ErrLoginRejected, err)
		}

		if err != nil {
			return vault.Refreshed{}, err
		}

		payload := vault.Payload{vault.KeyAccessToken: g.AccessToken, vault.KeyRefreshToken: g.RefreshToken}
		if g.RefreshToken == "" {
			payload[vault.KeyRefreshToken] = current[vault.KeyRefreshToken]
		}

		if scope := g.Scope; scope != "" {
			payload[vault.KeyScope] = scope
		} else if scope := current[vault.KeyScope]; scope != "" {
			payload[vault.KeyScope] = scope
		}

		return vault.Refreshed{Payload: payload, AccessTokenExpiresAt: t.s.expiresAt(g)}, nil
	})
	if errors.Is(err, vault.ErrLoginRequired) {
		return "", t.signInEnded("the authorization server refused the refresh token")
	}

	if err != nil {
		return "", fmt.Errorf("refreshing the token of %s: %w", t.issuer, err)
	}

	return accessOf(opened), nil
}

// usable says whether an issuer's tokens may be sent, and why not.
func (t issuerTokens) usable(ctx context.Context) (bool, string) {
	got, err := t.s.vault.Get(ctx, t.name())
	if err != nil {
		return false, "nobody signed in at " + t.issuer
	}

	if got.LoginRequired || got.KeyMissing {
		return false, "the sign-in at " + t.issuer + " ended"
	}

	return true, ""
}

// secrets are the values of an issuer's sign-in no text may show: its access token and its client's secret.
func (t issuerTokens) secrets(ctx context.Context) []string {
	var out []string

	if opened, err := t.s.vault.Open(ctx, t.name()); err == nil {
		out = append(out, accessOf(opened), opened.Payload[vault.KeyRefreshToken])
	}

	if rec, ok, err := t.s.mcpClientOf(ctx, t.issuer, t.clientID); err == nil && ok {
		out = append(out, rec.Secret)
	}

	return out
}

// noSignIn is the Tokens of a server whose auth is oauth and whose issuer is not known yet: nobody signed in.
type noSignIn struct{ label string }

func (n noSignIn) err() error {
	return fmt.Errorf("%w: nobody signed in; sign in with `hypomnema integrations mcp signin %s`",
		mcpclient.ErrSignInRequired, n.label)
}

func (n noSignIn) Token(context.Context) (string, error) { return "", n.err() }
func (n noSignIn) Refused(context.Context, string) error { return n.err() }

// mcpSignInClientID is the client a sign-in to the server at serverURL would use at found's authorization server,
// without registering one: Hypomnema's metadata document where it is taken, else the client the owner gave at an
// earlier sign-in there, else the one registered there for the server's callback. Empty when none is there.
func (s *Service) mcpSignInClientID(ctx context.Context, found mcpclient.Discovery, serverURL string) (string, error) {
	if metadata := s.mcpMetadataURL(found, serverURL); metadata != "" && found.MetadataDocument {
		return metadata, nil
	}

	kept, ok, err := s.mcpClientLastOf(ctx, found.Issuer)
	if err != nil {
		return "", err
	}

	if ok && !kept.Registered && !s.isMetadataDocument(kept.ClientID) {
		return kept.ClientID, nil
	}

	redirect, err := s.mcpRedirect()
	if err != nil {
		return "", nil //nolint:nilerr // Without a public URL no sign-in was made, so there is no client to take.
	}

	found.RegistrationURL = "" // Only the one kept: a check never registers a client.

	reg, ok, err := s.registeredClient(ctx, found, found.RedirectURL(redirect, serverURL))
	if err != nil || !ok {
		return "", err
	}

	return reg.ClientID, nil
}

// adoptIssuer finds the issuer of a server whose auth is oauth and whose issuer is not known yet, and keeps it on
// the server when a compatible grant already exists, through another server: a sign-in serves every server of its
// issuer, client and resource (decision 5). A grant of another resource is not taken. It says why the authorization
// server could not be read, when it could not: an outage is not a sign-in requirement, and the reason is kept as the
// server's status.
func (s *Service) adoptIssuer(ctx context.Context, d Definition, conn orchestration.Connection,
	srv mcpclient.Server,
) error {
	found, err := s.mcp.Discover(ctx, srv)
	if err != nil {
		return err
	}

	clientID, err := s.mcpSignInClientID(ctx, found, srv.URL)
	if err != nil || clientID == "" {
		return err
	}

	issuer := issuerKey(found.Issuer)
	tokens := issuerTokens{s: s, issuer: issuer, clientID: clientID, resource: srv.URL}

	if ok, _ := tokens.usable(ctx); !ok {
		return nil
	}

	s.mcpWriteMu.Lock()
	defer s.mcpWriteMu.Unlock()

	sealed, existed, err := s.openMCP(ctx, conn.Secret)
	if err != nil || !existed || sealed.Auth != MCPAuthOAuth || sealed.Issuer != "" || sealed.ClientID != "" ||
		sealed.URL != srv.URL {
		return err
	}

	sealed.Issuer, sealed.ClientID = issuer, clientID
	_ = s.sealMCP(ctx, d, conn.Label, conn.Secret, sealed, true)

	return nil
}
