package mcpclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// OAuth 2.1 for a remote MCP server (issue #1772, decisions 4, 5 and 15). The sign-in is go-sdk's
// AuthorizationCodeHandler (auth/authorization_code.go), which is marked experimental, so the SDK is pinned in go.mod
// and every step it takes is covered by this package's tests against a fake authorization server:
//   - discovery: the server's WWW-Authenticate names its protected resource metadata (RFC 9728), else its well-known
//     addresses are tried; then the authorization server's metadata (RFC 8414, with OpenID Connect discovery after,
//     auth/shared.go:22-67);
//   - the client: Hypomnema's Client ID Metadata Document when the authorization server takes one
//     (client_id_metadata_document_supported), else a client the owner registered there by hand, else one registered
//     at its registration_endpoint (RFC 7591, Register), as Codex falls back from CIMD to dynamic registration
//     (codex-rs/rmcp-client/src/oauth_client_registration.rs, McpOAuthClientRegistration::Auto; owner, 2026-12-04);
//   - PKCE S256 always, an authorization server that does not offer it refused (authorization_code.go:340-346), the
//     state compared (:699-701), and the resource indicator of RFC 8707 sent with the authorization and the token
//     requests (:689-691, :741-744);
//   - the mix-up defense of RFC 9700 §4.4.2 as Codex takes it (codex-rs/rmcp-client/src/oauth_callback.rs): iss is
//     required and checked when the authorization server advertises authorization_response_iss_parameter_supported
//     (RFC 9207 §2.4); otherwise the browser comes back to a callback of the server's own (CallbackID), the defense of
//     RFC 9700 §4.4.2.2, and a response without iss is taken only there. An iss that is sent is always checked.
//
// The SDK's handler runs the whole flow in one call, with the browser's step a function it waits on: the control
// plane gives the owner the link and waits for the callback, which its own page receives, as Onyx resumes the SDK's
// flow from its callback (backend/onyx/server/features/mcp/oauth.py, run_with_authorization_handoff). Tokens are kept
// by the caller (the integration package, in the vault), and given back to a session through Tokens: a refresh is the
// caller's, one at a time.

// ErrRefreshRefused says the authorization server refused a refresh token for good (invalid_grant, invalid_client,
// or GitHub's bad_refresh_token, as Coder takes them: coderd/x/chatd/mcpclient/mcpclient.go,
// IsPermanentRefreshError).
var ErrRefreshRefused = errors.New("the authorization server refused the refresh token")

// ErrServerUnavailable says a server answered that it is down (a 5xx to a discovery request), which is not a sign-in
// requirement: the owner tries again later, rather than registering a client or signing in.
var ErrServerUnavailable = errors.New("the server is unavailable")

// errNoSignIn: a server answered a request without a credential, so it asks for no sign-in.
var errNoSignIn = errors.New("the server does not ask for a sign-in")

// Tokens gives a session the access token it sends a server as Authorization: Bearer, through the SDK's OAuthHandler
// (auth/client.go:14-40), and hears when the server refused one.
type Tokens interface {
	// Token is the access token to send, refreshed first when it has expired. ErrSignInRequired when there is none.
	Token(ctx context.Context) (string, error)
	// Refused says the server refused sent with a 401: nil when another token may be sent instead (it was refreshed,
	// or another request refreshed it), ErrSignInRequired when there is none. The SDK sends the request once more
	// after nil, and never asks again for that request (mcp/streamable.go:2557-2585).
	Refused(ctx context.Context, sent string) error
}

// tokenHandler is the SDK's OAuthHandler of a session whose server is signed in to with OAuth.
type tokenHandler struct {
	tokens Tokens
	watch  *authWatch
}

func (h *tokenHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	return tokenSource{ctx: ctx, h: h}, nil
}

// Authorize is called by the SDK on a 401 or 403. A 401 refreshes the token, once; a 403 is a refusal no refresh
// mends (the token's scope is not enough: a new sign-in is), as is a refresh that fails.
func (h *tokenHandler) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	defer resp.Body.Close() //nolint:errcheck // Read to its end below; closing adds nothing.

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))

	if resp.StatusCode != http.StatusUnauthorized {
		return ErrSignInRequired
	}

	sent, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if err := h.tokens.Refused(ctx, sent); err != nil {
		return err
	}

	// The request is sent again with the new token: the 401 it got is not the answer.
	h.watch.refused.Store(false)

	return nil
}

// tokenSource asks Tokens for the token of each request, so that one refreshed for another session is taken at once.
type tokenSource struct {
	ctx context.Context //nolint:containedctx // The SDK's TokenSource gives a context and asks Token for none.
	h   *tokenHandler
}

func (t tokenSource) Token() (*oauth2.Token, error) {
	token, err := t.h.tokens.Token(t.ctx)
	if err != nil {
		if errors.Is(err, ErrSignInRequired) {
			t.h.watch.refused.Store(true)
		}

		return nil, err
	}

	t.h.watch.note(token)

	return &oauth2.Token{AccessToken: token, TokenType: "Bearer"}, nil
}

// maxAnswerBytes bounds what is read of an answer that is not used.
const maxAnswerBytes = 1 << 16

// maxMetadataBytes bounds a protected resource metadata document, matching go-sdk's oauthex.GetProtectedResourceMetadata.
const maxMetadataBytes = 1 << 20

// Discovery is what a server says of its sign-in, before one starts.
type Discovery struct {
	// Issuer is its authorization server's issuer, the key its tokens are kept under (decision 4).
	Issuer string
	// MetadataDocument says the authorization server takes a Client ID Metadata Document as a client's id.
	MetadataDocument bool
	// TokenURL is the authorization server's token endpoint.
	TokenURL string
	// IssuerBound says the authorization server sends its issuer back with the browser and says so
	// (authorization_response_iss_parameter_supported, RFC 9207): the browser may come back to the callback every
	// server shares. Otherwise it comes back to the server's own (RedirectURL).
	IssuerBound bool
	// RegistrationURL is the authorization server's dynamic client registration endpoint (RFC 7591), empty when it
	// has none.
	RegistrationURL string

	challenge http.Header
}

// callbackIDBytes is how much of the hash of a server's address its callback's id keeps: Codex's 9 bytes, 12
// characters in base64url (codex-rs/rmcp-client/src/oauth_callback.rs, callback_id_from_server_url).
const callbackIDBytes = 9

// CallbackID is the id of a server's own callback: the SHA-256 of its whole address without a fragment, cut to 9
// bytes and written in base64url without padding, as Codex derives it (oauth_callback.rs:92-104).
func CallbackID(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err == nil {
		u.Fragment, u.RawFragment = "", ""
		serverURL = u.String()
	}

	sum := sha256.Sum256([]byte(serverURL))

	return base64.RawURLEncoding.EncodeToString(sum[:callbackIDBytes])
}

// ValidCallbackID says whether id has the shape CallbackID gives.
func ValidCallbackID(id string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(id)

	return err == nil && len(raw) == callbackIDBytes
}

// RedirectURL is where the browser comes back to for a sign-in to the server at serverURL: the shared callback when
// the authorization server binds its answer to its issuer, else the callback with the server's own id after it
// (Codex's append_callback_id_to_redirect_uri).
func (d Discovery) RedirectURL(callback, serverURL string) string {
	if d.IssuerBound {
		return callback
	}

	return strings.TrimSuffix(callback, "/") + "/" + CallbackID(serverURL)
}

// Discover asks a server, without a credential, how it is signed in to: its 401's WWW-Authenticate, its protected
// resource metadata and its authorization server's metadata, found as the SDK's handler finds them, which the sign-in
// then reads again (authorization_code.go:321-357, 476-545). A server that answers without a credential asks for no
// sign-in.
func (c *Client) Discover(ctx context.Context, srv Server) (Discovery, error) {
	if _, err := CheckURL(srv.URL); err != nil {
		return Discovery{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, srv.connectTimeout())
	defer cancel()

	probed, err := c.probe(ctx, srv)
	if err != nil {
		return Discovery{}, err
	}

	prm := probed.prm
	if prm == nil {
		challenges, err := oauthex.ParseWWWAuthenticate(probed.challenge.Values("WWW-Authenticate"))
		if err != nil {
			return Discovery{}, fmt.Errorf("the server's WWW-Authenticate cannot be read: %w", err)
		}

		prm, err = c.resourceMetadata(ctx, challenges, srv)
		if err != nil {
			return Discovery{}, err
		}
	}

	if len(prm.AuthorizationServers) == 0 {
		return Discovery{}, errors.New("the server's protected resource metadata names no authorization server")
	}

	issuer := prm.AuthorizationServers[0]

	asm, err := auth.GetAuthServerMetadata(ctx, issuer, c.http)
	if err != nil {
		return Discovery{}, fmt.Errorf("reading the authorization server's metadata at %s: %w", issuer, err)
	}

	d := Discovery{challenge: probed.challenge}

	if asm == nil {
		// The 2025-03-26 fallback the SDK takes too: the endpoints at their default paths (authorization_code.go:347-357).
		d.Issuer, d.TokenURL = issuer, strings.TrimSuffix(issuer, "/")+"/token"

		return d, nil
	}

	if !slices.Contains(asm.CodeChallengeMethodsSupported, "S256") {
		return Discovery{}, fmt.Errorf("the authorization server at %s does not offer PKCE with S256, which MCP "+
			"requires", issuer)
	}

	d.Issuer, d.TokenURL, d.MetadataDocument = asm.Issuer, asm.TokenEndpoint, asm.ClientIDMetadataDocumentSupported
	d.IssuerBound = asm.AuthorizationResponseIssParameterSupported

	if asm.RegistrationEndpoint != "" {
		if _, err := CheckURL(asm.RegistrationEndpoint); err == nil {
			d.RegistrationURL = asm.RegistrationEndpoint
		}
	}

	return d, nil
}

const probeProtocolVersion = "2026-07-28"

// closeProbeSessionTimeout bounds the best-effort session-termination DELETE sent when a fallback initialize
// probe opens a server session, matching go-sdk's closeDeleteTimeout (mcp/streamable.go:2259-2263).
const closeProbeSessionTimeout = 5 * time.Second

type probeAttempt struct {
	body            []byte
	protocolVersion string
	methodHeader    string
}

type probeResult struct {
	challenge http.Header
	prm       *oauthex.ProtectedResourceMetadata
}

func legacyProbeProtocolVersion() string {
	for _, v := range mcp.SupportedProtocolVersions() {
		if v < probeProtocolVersion {
			return v
		}
	}

	return "2025-11-25"
}

func isProbeRetryable(status int) bool {
	return status == http.StatusBadRequest ||
		status == http.StatusNotFound ||
		status == http.StatusMethodNotAllowed ||
		status == http.StatusNotAcceptable
}

func (c *Client) initializeProbeBody(protocolVersion string) ([]byte, error) {
	name, version := "hypomnema", ""
	if c.impl != nil {
		if c.impl.Name != "" {
			name = c.impl.Name
		}

		version = c.impl.Version
	}

	return json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  struct {
			ProtocolVersion string   `json:"protocolVersion"`
			Capabilities    struct{} `json:"capabilities"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		} `json:"params"`
	}{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "initialize",
		Params: struct {
			ProtocolVersion string   `json:"protocolVersion"`
			Capabilities    struct{} `json:"capabilities"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}{
			ProtocolVersion: protocolVersion,
			ClientInfo: struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			}{Name: name, Version: version},
		},
	})
}

// probe sends a server a request without a credential and gives back the headers of its refusal. If the server
// rejects the 2026-07-28 probe before authorization (400/404/405/406), it falls back to a legacy initialize
// (go-sdk mcp/client.go:384-399), then without Mcp-Protocol-Version, and finally to RFC 9728 path metadata
// (bounded to at most 4 requests for the probe, and at most 6 for the whole Discover call). Any server session
// opened by an unauthenticated probe (Mcp-Session-Id) is closed with DELETE.
func (c *Client) probe(ctx context.Context, srv Server) (probeResult, error) {
	legacyVersion := legacyProbeProtocolVersion()

	initBody, err := c.initializeProbeBody(legacyVersion)
	if err != nil {
		return probeResult{}, fmt.Errorf("building discovery request: %w", err)
	}

	attempts := []probeAttempt{
		{
			body:            []byte(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`),
			protocolVersion: probeProtocolVersion,
			methodHeader:    "server/discover",
		},
		{
			body:            initBody,
			protocolVersion: legacyVersion,
		},
		{
			body: initBody,
		},
	}

	var lastStatus int

	for _, attempt := range attempts {
		status, hdr, err := c.doProbe(ctx, srv, attempt)
		if err != nil {
			return probeResult{}, err
		}

		if sid := hdr.Get("Mcp-Session-Id"); sid != "" {
			c.closeProbeSession(ctx, srv, attempt.protocolVersion, sid)
		}

		switch {
		case status == http.StatusUnauthorized:
			return probeResult{challenge: hdr}, nil
		case status >= http.StatusInternalServerError:
			// A server that is down says nothing of how it is signed in to: it is not a sign-in requirement.
			return probeResult{}, fmt.Errorf("%w: it answered %d to a discovery request", ErrServerUnavailable, status)
		case isProbeRetryable(status):
			lastStatus = status
		default:
			return probeResult{}, fmt.Errorf("%w: it answered %d to a request without one", errNoSignIn, status)
		}
	}

	at := pathResourceMetadataURL(srv.URL)
	prm, found, err := c.fetchResourceMetadata(ctx, at)
	if err != nil {
		if ctx.Err() != nil {
			return probeResult{}, &redactedError{
				text: newRedactor(srv.Headers, srv.Secrets...).text("asking the server how to sign in: " + err.Error()),
				err:  err,
			}
		}
	} else if found && sameResource(prm.Resource, srv.URL) {
		if err := validateAuthorizationServers(prm, at, newRedactor(srv.Headers, srv.Secrets...)); err != nil {
			return probeResult{}, err
		}

		return probeResult{challenge: http.Header{}, prm: prm}, nil
	}

	return probeResult{}, fmt.Errorf("%w: it answered %d to a request without one", errNoSignIn, lastStatus)
}

// closeProbeSession terminates a server session opened by an unauthenticated fallback initialize probe,
// matching go-sdk's streamableClientConn.Close (mcp/streamable.go:3054-3067). Best-effort: errors are ignored
// so the caller still reports the probe's outcome.
func (c *Client) closeProbeSession(ctx context.Context, srv Server, protocolVersion, sessionID string) {
	delCtx, cancel := context.WithTimeout(ctx, closeProbeSessionTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(delCtx, http.MethodDelete, srv.URL, nil)
	if err != nil {
		return
	}

	for k, v := range srv.Headers {
		if !strings.EqualFold(k, "Authorization") {
			req.Header.Set(k, v)
		}
	}

	req.Header.Set("Mcp-Session-Id", sessionID)

	if protocolVersion != "" {
		req.Header.Set("Mcp-Protocol-Version", protocolVersion)
	} else {
		req.Header.Del("Mcp-Protocol-Version")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return
	}

	defer resp.Body.Close() //nolint:errcheck // Read to its end below; closing adds nothing.

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))
}

func (c *Client) doProbe(ctx context.Context, srv Server, attempt probeAttempt) (int, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewReader(attempt.body))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	for k, v := range srv.Headers {
		if !strings.EqualFold(k, "Authorization") {
			req.Header.Set(k, v)
		}
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	if attempt.protocolVersion != "" {
		req.Header.Set("Mcp-Protocol-Version", attempt.protocolVersion)
	} else {
		req.Header.Del("Mcp-Protocol-Version")
	}

	if attempt.methodHeader != "" {
		req.Header.Set("Mcp-Method", attempt.methodHeader)
	} else {
		req.Header.Del("Mcp-Method")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, &redactedError{
			text: newRedactor(srv.Headers, srv.Secrets...).text("asking the server how to sign in: " + err.Error()),
			err:  err,
		}
	}

	defer resp.Body.Close() //nolint:errcheck // Read to its end below; closing adds nothing.

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))

	return resp.StatusCode, resp.Header.Clone(), nil
}

func pathResourceMetadataURL(serverURL string) string {
	ru, _ := url.Parse(serverURL) // CheckURL read it.
	mu := *ru
	mu.RawQuery, mu.Fragment = "", ""
	mu.Path = "/.well-known/oauth-protected-resource/" + strings.TrimLeft(ru.Path, "/")

	return mu.String()
}

func validateAuthorizationServers(prm *oauthex.ProtectedResourceMetadata, at string, redact redactor) error {
	for _, as := range prm.AuthorizationServers {
		if _, err := CheckURL(as); err != nil {
			return fmt.Errorf("the protected resource metadata at %s names a non-https authorization "+
				"server %s", redact.text(at), redact.text(as))
		}
	}

	return nil
}

// resourceMetadata is the server's protected resource metadata (RFC 9728), at the address its challenge names, else at
// the path of its endpoint, else at its root; else its root is its authorization server, as MCP 2025-03-26 had it. The
// order and the fallback are the SDK's (authorization_code.go:476-545), which does not export them. Duplicate candidate
// URLs are not requested again (and when probe itself reads path metadata, it returns prm directly so Discover skips
// resourceMetadata). A resource_metadata address in WWW-Authenticate must use https, and any document returned must
// name this server as its resource (RFC 9728 §3.3, ignoring a trailing slash as RFC 8414 §3.3 compares issuers): a
// mismatch is refused before any authorization server is contacted.
func (c *Client) resourceMetadata(ctx context.Context, challenges []oauthex.Challenge, srv Server,
) (*oauthex.ProtectedResourceMetadata, error) {
	redact := newRedactor(srv.Headers, srv.Secrets...)

	var candidates []string
	addCandidate := func(u string) {
		if u != "" && !slices.Contains(candidates, u) {
			candidates = append(candidates, u)
		}
	}

	for _, ch := range challenges {
		if u := ch.Params["resource_metadata"]; u != "" && strings.EqualFold(ch.Scheme, "bearer") {
			if _, err := CheckURL(u); err != nil {
				return nil, fmt.Errorf("the server's protected resource metadata address %s must be an https:// "+
					"address", redact.text(u))
			}

			addCandidate(u)

			break
		}
	}

	ru, _ := url.Parse(srv.URL) // CheckURL read it.
	addCandidate(pathResourceMetadataURL(srv.URL))

	root := *ru
	root.Path, root.RawQuery, root.Fragment = "", "", ""
	mu := *ru
	mu.RawQuery, mu.Fragment = "", ""
	mu.Path = "/.well-known/oauth-protected-resource"
	addCandidate(mu.String())

	for _, at := range candidates {
		prm, found, err := c.fetchResourceMetadata(ctx, at)
		if err != nil {
			return nil, fmt.Errorf("reading the protected resource metadata at %s: %s",
				redact.text(at), redact.text(err.Error()))
		}

		if !found {
			continue
		}

		if !sameResource(prm.Resource, srv.URL) {
			return nil, fmt.Errorf("the protected resource metadata at %s is for %q, not %s",
				redact.text(at), redact.text(prm.Resource), redact.text(srv.URL))
		}

		if err := validateAuthorizationServers(prm, at, redact); err != nil {
			return nil, err
		}

		return prm, nil
	}

	return &oauthex.ProtectedResourceMetadata{AuthorizationServers: []string{root.String()}, Resource: srv.URL}, nil
}

// fetchResourceMetadata reads a protected resource metadata JSON document from metadataURL. A non-200 or non-JSON
// response is reported as not found so discovery can try the next well-known location or fall back to 2025-03-26.
func (c *Client) fetchResourceMetadata(ctx context.Context, metadataURL string,
) (*oauthex.ProtectedResourceMetadata, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataURL, nil)
	if err != nil {
		return nil, false, err
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, err
	}

	defer resp.Body.Close() //nolint:errcheck // Read to its end below; closing adds nothing.

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))

		return nil, false, nil
	}

	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))

		return nil, false, nil
	}

	var prm oauthex.ProtectedResourceMetadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadataBytes)).Decode(&prm); err != nil {
		return nil, false, err
	}

	return &prm, true, nil
}

// SignInClient is the client a sign-in asks the authorization server's consent as.
type SignInClient struct {
	// MetadataDocument is the address of Hypomnema's Client ID Metadata Document, its client's id where the
	// authorization server takes one; empty when the control plane has none.
	MetadataDocument string
	// ID and Secret are a client the owner registered at the authorization server by hand; ID is empty when none.
	// Secret is empty for a public client.
	ID     string
	Secret string
	// RedirectURL is where the authorization server sends the browser back: the control plane's callback.
	RedirectURL string
}

// Callback is what the authorization server sent the browser back with: the code, the state and the issuer, and the
// address it came back to (the callback without its query).
type Callback struct{ Code, State, Iss, Redirect string }

// Grant is what a sign-in or a refresh gave: the tokens, and what refreshing them takes.
type Grant struct {
	Issuer   string
	TokenURL string
	// AuthStyle is how the client is told to the token endpoint (oauth2.AuthStyle).
	AuthStyle int
	ClientID  string
	// AccessToken and RefreshToken are secrets; RefreshToken is empty when the server gave none.
	AccessToken  string
	RefreshToken string
	// ExpiresIn is how long the access token lasts from when it was given, the server's expires_in; zero when it did
	// not say. The caller makes it a time by its own clock.
	ExpiresIn time.Duration
	// Scope is what the authorization server says it granted, when it said.
	Scope string
	// Resource is the server the authorization server was asked for (RFC 8707): the tokens are for that server only.
	Resource string
}

// SignIn runs the authorization code flow with the SDK's handler. open gives the owner the link and waits for the
// browser to come back to the control plane; what it returns is checked: the address it came back to, the issuer
// (checkIssuer), then the SDK checks the state it sent and exchanges the code with the PKCE verifier and the
// resource. The authorization server must be the one Discover found, else the sign-in is refused: its issuer is the
// key the tokens are kept under. No error holds a code, a verifier, a token or a client's secret.
func (c *Client) SignIn(ctx context.Context, srv Server, d Discovery, client SignInClient,
	open func(ctx context.Context, link string) (Callback, error),
) (Grant, error) {
	if d.Issuer == "" {
		return Grant{}, fmt.Errorf("%w: discovery named no authorization server", ErrInvalid)
	}

	// An authorization server that does not bind its answer to its issuer is told apart by the callback (RFC 9700
	// §4.4.2.2): without the server's own, a code sent back to it could be another server's (Codex's
	// validate_callback_redirect).
	if !d.IssuerBound && !strings.HasSuffix(client.RedirectURL, "/"+CallbackID(srv.URL)) {
		return Grant{}, fmt.Errorf("%w: the authorization server at %s does not send its issuer back, so the browser "+
			"must come back to the server's own callback", ErrInvalid, d.Issuer)
	}

	var (
		mu  sync.Mutex
		cfg *oauth2.Config
		tok *oauth2.Token
		cb  Callback
	)

	config := &auth.AuthorizationCodeHandlerConfig{
		RedirectURL: client.RedirectURL,
		AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult,
			error,
		) {
			got, err := open(ctx, args.URL)
			if err != nil {
				return nil, err
			}

			// Checked before the SDK exchanges the code: the tokens are kept under the issuer, so a browser sent
			// back by another server would sign in to the wrong one.
			if got.Redirect != client.RedirectURL {
				return nil, errors.New("the browser came back to another callback than this sign-in's; the sign-in " +
					"is refused")
			}

			if err := checkIssuer(got.Iss, d); err != nil {
				return nil, err
			}

			mu.Lock()
			cb = got
			mu.Unlock()

			return &auth.AuthorizationResult{Code: got.Code, State: got.State, Iss: got.Iss}, nil
		},
		// offline_access is asked for when the authorization server offers it (SEP-2207).
		RequestRefreshToken: true,
		// An issuer the authorization server sends without advertising it is checked (checkIssuer), not refused:
		// RFC 9207 §2.4 asks a client to compare any iss it is sent.
		AcceptUnadvertisedIss: true,
		Client:                c.http,
		// The tokens are kept by the caller, not by the handler, which lives for this sign-in only.
		NewTokenSource: func(_ context.Context, c *oauth2.Config, t *oauth2.Token) (oauth2.TokenSource, error) {
			mu.Lock()
			cfg, tok = c, t
			mu.Unlock()

			return oauth2.StaticTokenSource(t), nil
		},
	}

	switch {
	case client.ID != "":
		config.PreregisteredClient = &oauthex.ClientCredentials{ClientID: client.ID, Issuer: d.Issuer}
		if client.Secret != "" {
			config.PreregisteredClient.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: client.Secret}
		}
	case client.MetadataDocument != "" && d.MetadataDocument:
		config.ClientIDMetadataDocumentConfig = &auth.ClientIDMetadataDocumentConfig{URL: client.MetadataDocument}
	default:
		return Grant{}, fmt.Errorf("%w: the authorization server at %s takes no Client ID Metadata Document; register "+
			"a client there whose redirect URI is %s, and give its id", ErrInvalid, d.Issuer, client.RedirectURL)
	}

	handler, err := auth.NewAuthorizationCodeHandler(config)
	if err != nil {
		return Grant{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	endpoint, _ := url.Parse(srv.URL) // Discover read it.
	req := &http.Request{Method: http.MethodPost, URL: endpoint, Header: http.Header{}}
	resp := &http.Response{StatusCode: http.StatusUnauthorized, Header: d.challenge, Body: http.NoBody}

	if err := handler.Authorize(ctx, req, resp); err != nil {
		mu.Lock()
		code := cb.Code
		mu.Unlock()

		return Grant{}, signInError(err, newRedactor(srv.Headers, append([]string{code, client.Secret},
			srv.Secrets...)...))
	}

	mu.Lock()
	defer mu.Unlock()

	if cfg == nil || tok == nil {
		return Grant{}, errors.New("the sign-in gave no token")
	}

	if cfg.Endpoint.TokenURL != d.TokenURL {
		return Grant{}, errors.New("the sign-in went to another authorization server than the server named")
	}

	return grantOf(d.Issuer, srv.URL, cfg, tok), nil
}

// checkIssuer is the issuer an authorization response came back with, checked as RFC 9207 §2.4 asks and Codex takes
// it (oauth_callback.rs): required from an authorization server that advertises it; from one that does not, a missing
// one is taken, since the browser came back to the server's own callback (SignIn checked it); a present one is always
// compared with the issuer discovery found.
func checkIssuer(iss string, d Discovery) error {
	switch {
	case iss == "" && d.IssuerBound:
		return errors.New("the authorization server sent no issuer back, though it says it does; the sign-in is " +
			"refused")
	case iss == "":
		return nil
	case !sameIssuer(iss, d.Issuer):
		return fmt.Errorf("the browser came back from %s, which does not match the authorization server at %s; the "+
			"sign-in is refused", iss, d.Issuer)
	default:
		return nil
	}
}

// Registered is a client registered at an authorization server's registration endpoint (RFC 7591).
type Registered struct {
	ID string
	// Secret is empty for a public client, which is what is asked for; an authorization server may give one anyway.
	Secret string
	// SecretExpiresAt is when Secret ends; zero when it does not, or there is none.
	SecretExpiresAt time.Time
}

// Register registers a public client at the authorization server's registration endpoint (RFC 7591): PKCE and no
// secret (token_endpoint_auth_method none), the authorization code and refresh token grants, and redirect as its one
// redirect URI, the fields Hypomnema's metadata document has. It is what a sign-in falls back to when the
// authorization server takes no metadata document, as Codex's client does (oauth_client_registration.rs) and go-sdk's
// handler would (authorization_code.go:630-653), whose registration lives only as long as the handler; the caller
// keeps this one. No error holds what the authorization server answered beyond its error code.
func (c *Client) Register(ctx context.Context, d Discovery, redirect string) (Registered, error) {
	if d.RegistrationURL == "" {
		return Registered{}, fmt.Errorf("%w: the authorization server at %s has no registration endpoint", ErrInvalid,
			d.Issuer)
	}

	reg, err := oauthex.RegisterClient(ctx, d.RegistrationURL, &oauthex.ClientRegistrationMetadata{
		RedirectURIs: []string{redirect}, TokenEndpointAuthMethod: "none",
		GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
		ClientName: "Hypomnema",
	}, c.http)
	if err != nil {
		var refused *oauthex.ClientRegistrationError
		if errors.As(err, &refused) {
			return Registered{}, fmt.Errorf("the authorization server at %s refused to register a client (%s)",
				d.Issuer, codeOf(refused.ErrorCode))
		}

		if ctx.Err() != nil {
			return Registered{}, fmt.Errorf("registering a client at %s: %w", d.Issuer, ctx.Err())
		}

		// The SDK's error may hold the answer, and with it a secret it gave: not repeated.
		return Registered{}, fmt.Errorf("the authorization server at %s did not register a client", d.Issuer)
	}

	return Registered{ID: reg.ClientID, Secret: reg.ClientSecret, SecretExpiresAt: reg.ClientSecretExpiresAt}, nil
}

// sameIssuer is two issuer identifiers as RFC 8414 §3.3 compares them: a trailing slash is not part of it.
func sameIssuer(a, b string) bool {
	return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/")
}

// sameResource is two resource identifiers as RFC 9728 §3.3 compares them, ignoring a trailing slash as RFC 8414 §3.3
// compares issuers.
func sameResource(a, b string) bool {
	return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/")
}

func grantOf(issuer, resource string, cfg *oauth2.Config, tok *oauth2.Token) Grant {
	g := Grant{
		Issuer: issuer, Resource: resource, TokenURL: cfg.Endpoint.TokenURL, AuthStyle: int(cfg.Endpoint.AuthStyle),
		ClientID:    cfg.ClientID,
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken,
		ExpiresIn: time.Duration(max(tok.ExpiresIn, 0)) * time.Second,
	}

	if scope, ok := tok.Extra("scope").(string); ok {
		g.Scope = scope
	}

	return g
}

// oauthCode is the shape of an OAuth error code (RFC 6749 §5.2): one that is not is not repeated.
var oauthCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

// codeOf is an OAuth error code as it may be repeated.
func codeOf(code string) string {
	if oauthCode.MatchString(code) {
		return code
	}

	return "unknown"
}

// signInError is a sign-in's error in words that hold no secret. A token endpoint's refusal is said by its status and
// its error code only: x/oauth2 puts the endpoint's whole answer in its error (RetrieveError.Error), which may repeat
// the code or the verifier it was sent. Any other error is the SDK's own words, hidden of what was sent.
func signInError(err error, r redactor) error {
	var refused *oauth2.RetrieveError
	if errors.As(err, &refused) {
		status := 0
		if refused.Response != nil {
			status = refused.Response.StatusCode
		}

		return fmt.Errorf("the authorization server refused the code (%d, %s)", status, codeOf(refused.ErrorCode))
	}

	return &redactedError{text: r.text("signing in: " + err.Error()), err: err}
}

// Refresh exchanges a refresh token at its authorization server's token endpoint, with the client the tokens were
// issued to: x/oauth2's refresh, as the SDK's handler's token source does (authorization_code.go:760-771). A refresh
// token the server does not send again is kept. ErrRefreshRefused when the server refused it for good; no error
// holds a token or the client's secret.
func (c *Client) Refresh(ctx context.Context, g Grant, clientSecret string) (Grant, error) {
	cfg := &oauth2.Config{
		ClientID: g.ClientID, ClientSecret: clientSecret,
		Endpoint: oauth2.Endpoint{TokenURL: g.TokenURL, AuthStyle: oauth2.AuthStyle(g.AuthStyle)},
	}

	// Redirects of a token request stay on its origin (safedial's RedirectSameOrigin, as New set it).
	ctx = context.WithValue(ctx, oauth2.HTTPClient, c.http)

	tok, err := cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: g.RefreshToken, Expiry: time.Unix(1, 0)}).Token()
	if err != nil {
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) {
			status := 0
			if refused.Response != nil {
				status = refused.Response.StatusCode
			}

			// invalid_client is a manual client's secret the authorization server no longer takes: a refresh never
			// mends it, and trying again only spends the refresh token.
			if refused.ErrorCode == "invalid_grant" || refused.ErrorCode == "invalid_client" ||
				refused.ErrorCode == "bad_refresh_token" {
				return Grant{}, fmt.Errorf("%w (%d, %s)", ErrRefreshRefused, status, refused.ErrorCode)
			}

			return Grant{}, fmt.Errorf("the authorization server did not refresh the token (%d, %s)", status,
				codeOf(refused.ErrorCode))
		}

		return Grant{}, &redactedError{
			text: newRedactor(nil, g.RefreshToken, g.AccessToken, clientSecret).text("refreshing the token: " +
				err.Error()),
			err: err,
		}
	}

	return grantOf(g.Issuer, g.Resource, cfg, tok), nil
}

// MetadataDocument is Hypomnema's Client ID Metadata Document (draft-ietf-oauth-client-id-metadata-document, MCP
// SEP-991): its id is the address it is served at, and it says where the browser comes back. The fields are the ones
// Onyx and OpenClaw publish (onyx backend/onyx/server/features/mcp/client_metadata.py:47-56, openclaw
// src/agents/mcp-oauth-provider.ts:171-181): a public client (no secret: token_endpoint_auth_method none) that uses
// the authorization code and refresh token grants.
type MetadataDocument struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

// NewMetadataDocument is the document served at id, whose browser comes back to redirect.
func NewMetadataDocument(id, redirect string) MetadataDocument {
	return MetadataDocument{
		ClientID: id, ClientName: "Hypomnema", RedirectURIs: []string{redirect},
		GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
		TokenEndpointAuthMethod: "none",
	}
}
