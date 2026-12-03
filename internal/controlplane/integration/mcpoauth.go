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
// authorization server takes no metadata document; its secret is kept in the vault under the issuer too. No dynamic
// client registration: deprecated in MCP 2026-07-28 (owner, 2026-12-03).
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
	link      chan string
	callback  chan mcpCallback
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

// mcpRedirect is the address the authorization servers send the browser back to.
func (s *Service) mcpRedirect() (string, error) {
	u, err := url.Parse(s.mcpPublic)
	if s.mcpPublic == "" || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("%w: signing in to an MCP server takes the control plane's public URL "+
			"(HYPOMNEMA_PUBLIC_URL), which the browser comes back to", orchestration.ErrUnavailable)
	}

	return s.mcpPublic + MCPCallbackPath, nil
}

// mcpMetadataURL is the address of the Client ID Metadata Document: an https one only, as the draft asks; empty
// when the control plane has none.
func (s *Service) mcpMetadataURL() string {
	if !strings.HasPrefix(s.mcpPublic, "https://") {
		return ""
	}

	return s.mcpPublic + MCPClientMetadataPath
}

// MCPClientMetadata is the Client ID Metadata Document the control plane serves; ErrUnavailable when its public URL
// is not an https one.
func (s *Service) MCPClientMetadata() (mcpclient.MetadataDocument, error) {
	id := s.mcpMetadataURL()
	if id == "" {
		return mcpclient.MetadataDocument{}, fmt.Errorf("%w: the control plane's public URL (HYPOMNEMA_PUBLIC_URL) "+
			"is not an https one", orchestration.ErrUnavailable)
	}

	return mcpclient.NewMetadataDocument(id, s.mcpPublic+MCPCallbackPath), nil
}

// issuerKey is an issuer as its tokens are kept: without a trailing slash, which RFC 8414 §3.3 tells to ignore, as
// the SDK compares issuers (internal/authutil, IssuersEqual).
func issuerKey(issuer string) string { return strings.TrimSuffix(issuer, "/") }

// mcpTokensName and mcpClientName are the names of an issuer's tokens and of the client they were issued to.
func mcpTokensName(issuer string) string { return "mcp-oauth-" + issuerHash(issuer) }
func mcpClientName(issuer string) string { return "mcp-client-" + issuerHash(issuer) }

func issuerHash(issuer string) string {
	sum := sha256.Sum256([]byte(issuerKey(issuer)))

	return hex.EncodeToString(sum[:16])
}

// mcpClientRecord is what refreshing an issuer's tokens takes: the token endpoint and the client the tokens were
// issued to. Kept as one secret, since a client's secret is in it.
type mcpClientRecord struct {
	Issuer    string `json:"issuer"`
	TokenURL  string `json:"token_url"`
	ClientID  string `json:"client_id"`
	Secret    string `json:"client_secret,omitempty"`
	AuthStyle int    `json:"auth_style"`
}

func (s *Service) mcpClientOf(ctx context.Context, issuer string) (mcpClientRecord, bool, error) {
	opened, err := s.vault.Open(ctx, mcpClientName(issuer))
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

	signInClient, err := s.mcpSignInClient(ctx, found, client, redirect, label)
	if err != nil {
		return SignIn{}, err
	}

	id := s.newID("signin")
	pending := &signIn{def: d, label: label, started: s.clock.Now(), mcp: &mcpSignIn{
		link: make(chan string, 1), callback: make(chan mcpCallback, 1), done: make(chan struct{}),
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

// mcpSignInClient is the client a sign-in asks consent as: the one the owner gave; else Hypomnema's metadata
// document, where the authorization server takes one; else the client kept from an earlier sign-in there.
func (s *Service) mcpSignInClient(ctx context.Context, found mcpclient.Discovery, client MCPClient, redirect,
	label string,
) (mcpclient.SignInClient, error) {
	out := mcpclient.SignInClient{RedirectURL: redirect, ID: client.ID, Secret: client.Secret}
	if out.ID != "" {
		return out, nil
	}

	if metadata := s.mcpMetadataURL(); metadata != "" && found.MetadataDocument {
		out.MetadataDocument = metadata

		return out, nil
	}

	kept, ok, err := s.mcpClientOf(ctx, found.Issuer)
	if err != nil {
		return mcpclient.SignInClient{}, err
	}

	if ok && kept.ClientID != s.mcpMetadataURL() && issuerKey(kept.Issuer) == issuerKey(found.Issuer) {
		out.ID, out.Secret = kept.ClientID, kept.Secret

		return out, nil
	}

	why := "takes no Client ID Metadata Document"
	if found.MetadataDocument {
		why = "takes a Client ID Metadata Document, but the control plane's public URL is not an https one"
	}

	return mcpclient.SignInClient{}, fmt.Errorf("%w: the authorization server at %s %s; register a client there "+
		"whose redirect URI is %s and give it: `hypomnema integrations mcp signin %s --client-id ID "+
		"[--client-secret-file FILE]`", ErrInvalid, found.Issuer, why, redirect, label)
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
		conn, err = s.keepMCPGrant(ctx, d, label, grant, client)
	}

	if err != nil {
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

// CompleteMCPCallback takes the browser back from the authorization server, on the control plane's page: its state
// finds the sign-in that waits for it, once, and the answer is that sign-in's end. A state that no sign-in waits for
// is refused, and the sign-in that waits keeps waiting.
func (s *Service) CompleteMCPCallback(ctx context.Context, query url.Values) (Connection, error) {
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

	back := mcpCallback{got: mcpclient.Callback{Code: query.Get("code"), State: state, Iss: query.Get("iss")}}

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

// keepMCPGrant keeps what a sign-in gave: the client under the issuer, then the tokens under the issuer, then the
// issuer on the server, which is checked again with them.
func (s *Service) keepMCPGrant(ctx context.Context, d Definition, label string, g mcpclient.Grant,
	client mcpclient.SignInClient,
) (Connection, error) {
	if err := s.keepMCPTokens(ctx, d, label, g, client); err != nil {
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
	client mcpclient.SignInClient,
) error {
	s.mcpWriteMu.Lock()
	defer s.mcpWriteMu.Unlock()

	issuer := issuerKey(g.Issuer)

	rec, err := json.Marshal(mcpClientRecord{ //nolint:gosec // The record is the vault's secret, kept sealed.
		Issuer: issuer, TokenURL: g.TokenURL, ClientID: g.ClientID, Secret: client.Secret, AuthStyle: g.AuthStyle,
	})
	if err != nil {
		return fmt.Errorf("keeping the client: %w", err)
	}

	if err := s.putSecret(ctx, mcpClientName(issuer), vault.KindGeneric, vault.Refreshed{
		Payload: vault.Payload{vault.KeyValue: string(rec)},
	}, map[string]string{"issuer": issuer, "what": "the OAuth client MCP servers of this issuer are signed in with"},
	); err != nil {
		return err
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

	if err := s.putSecret(ctx, mcpTokensName(issuer), kind, vault.Refreshed{
		Payload: payload, AccessTokenExpiresAt: s.expiresAt(g),
	}, map[string]string{"issuer": issuer, "what": "the tokens of the owner's sign-in at this issuer"}); err != nil {
		return err
	}

	s.mcpMu.Lock()
	delete(s.mcpRefreshed, issuer)
	s.mcpMu.Unlock()

	conn, err := s.store.ConnectionOf(ctx, d.ID, label)
	if err != nil {
		return err
	}

	sealed, existed, err := s.openMCP(ctx, conn.Secret)
	if err != nil {
		return err
	}

	if !existed || sealed.Auth != MCPAuthOAuth {
		return fmt.Errorf("mcp:%s was changed during the sign-in; the tokens are kept for %s, sign in again", label,
			issuer)
	}

	sealed.Issuer = issuer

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

// issuerTokens are the tokens of the owner's sign-in at one issuer, as a session of any server of that issuer sends
// them (mcpclient.Tokens).
type issuerTokens struct {
	s      *Service
	issuer string
}

// signInEnded is the error of an issuer whose tokens cannot be used.
func (t issuerTokens) signInEnded(why string) error {
	return fmt.Errorf("%w: %s at %s; sign in again", mcpclient.ErrSignInRequired, why, t.issuer)
}

func (t issuerTokens) open(ctx context.Context) (vault.Opened, error) {
	opened, err := t.s.vault.Open(ctx, mcpTokensName(t.issuer))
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
	name := mcpTokensName(t.issuer)

	opened, err := t.open(ctx)
	if err != nil {
		return err
	}

	if accessOf(opened) != sent {
		return nil
	}

	t.s.mcpMu.Lock()
	refreshedAt, refreshed := t.s.mcpRefreshed[t.issuer]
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
		t.s.mcpRefreshed[t.issuer] = again.Version
		t.s.mcpMu.Unlock()
	}

	return nil
}

// refresh replaces the tokens through the vault, one refresh at a time; a refresh token the authorization server
// refuses for good ends the sign-in.
func (t issuerTokens) refresh(ctx context.Context, stale int) (string, error) {
	opened, err := t.s.vault.Refresh(ctx, mcpTokensName(t.issuer), stale, func(ctx context.Context,
		current vault.Payload,
	) (vault.Refreshed, error) {
		rec, ok, err := t.s.mcpClientOf(ctx, t.issuer)
		if err != nil {
			return vault.Refreshed{}, err
		}

		if !ok {
			return vault.Refreshed{}, fmt.Errorf("%w: no client is kept for %s", vault.ErrLoginRejected, t.issuer)
		}

		g, err := t.s.mcp.Refresh(ctx, mcpclient.Grant{
			Issuer: t.issuer, TokenURL: rec.TokenURL, AuthStyle: rec.AuthStyle, ClientID: rec.ClientID,
			RefreshToken: current[vault.KeyRefreshToken],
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
	got, err := t.s.vault.Get(ctx, mcpTokensName(t.issuer))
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

	if opened, err := t.s.vault.Open(ctx, mcpTokensName(t.issuer)); err == nil {
		out = append(out, accessOf(opened), opened.Payload[vault.KeyRefreshToken])
	}

	if rec, ok, err := t.s.mcpClientOf(ctx, t.issuer); err == nil && ok {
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

// adoptIssuer finds the issuer of a server whose auth is oauth and whose issuer is not known yet, and keeps it on
// the server when someone signed in there already, through another server: one sign-in serves them all (decision 5).
func (s *Service) adoptIssuer(ctx context.Context, d Definition, conn orchestration.Connection,
	srv mcpclient.Server,
) {
	found, err := s.mcp.Discover(ctx, srv)
	if err != nil {
		return
	}

	issuer := issuerKey(found.Issuer)
	if ok, _ := (issuerTokens{s: s, issuer: issuer}).usable(ctx); !ok {
		return
	}

	s.mcpWriteMu.Lock()
	defer s.mcpWriteMu.Unlock()

	sealed, existed, err := s.openMCP(ctx, conn.Secret)
	if err != nil || !existed || sealed.Auth != MCPAuthOAuth || sealed.Issuer != "" || sealed.URL != srv.URL {
		return
	}

	sealed.Issuer = issuer
	_ = s.sealMCP(ctx, d, conn.Label, conn.Secret, sealed, true)
}
