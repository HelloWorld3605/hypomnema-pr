// Package oauthtest is a stand-in for an OAuth 2.1 authorization server and for a remote MCP server it protects, for
// the tests of MCP sign-ins (issue #1772, decision 4). The authorization server checks what a real one checks: the
// client (a Client ID Metadata Document's address, or a client registered with it, by hand or at its registration
// endpoint of RFC 7591), the redirect URI, PKCE S256 with
// the verifier against the challenge, the resource indicator, and a refresh token it gave; it answers with its issuer
// in the browser's return when told to. The MCP server refuses a request without an access token the authorization
// server gave, with the WWW-Authenticate of RFC 9728 that names its protected resource metadata.
package oauthtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AuthServer is the stand-in authorization server. Its settings are set before a sign-in.
type AuthServer struct {
	*httptest.Server

	mu sync.Mutex
	// MetadataDocument says it takes a Client ID Metadata Document as a client's id.
	MetadataDocument bool
	// Iss says it sends its issuer back with the browser, and says so in its metadata (RFC 9207).
	Iss bool
	// NoPKCE leaves PKCE out of its metadata.
	NoPKCE bool
	// Clients are the clients registered with it, by id: their secret, empty for a public client.
	Clients map[string]string
	// Registration says it has a registration endpoint (RFC 7591), which registers a public client with the redirect
	// URIs it is sent; a link of that client must name one of them.
	Registration bool
	// AccessTTL is how long an access token lasts, as expires_in; zero says nothing.
	AccessTTL time.Duration
	// NoRefreshToken gives no refresh token; RefuseRefresh refuses every refresh with invalid_grant; Echo puts what
	// a token request was sent into the error it answers, as a careless server may.
	NoRefreshToken bool
	RefuseRefresh  bool
	Echo           bool
	// RefreshDelay is how long a refresh takes.
	RefreshDelay time.Duration

	n             int
	registrations int
	redirects     map[string][]string
	codes         map[string]consent
	access        map[string]bool
	refresh       map[string]string
	refreshes     int
	exchanges     []url.Values
}

// consent is an authorization the browser gave: what its code is bound to.
type consent struct {
	challenge, client, redirect, resource string
}

// NewAuthServer starts a stand-in authorization server over HTTPS.
func NewAuthServer(t *testing.T) *AuthServer {
	t.Helper()

	a := &AuthServer{
		Clients: map[string]string{}, codes: map[string]consent{}, access: map[string]bool{},
		refresh: map[string]string{}, redirects: map[string][]string{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", a.metadata)
	mux.HandleFunc("POST /token", a.token)
	mux.HandleFunc("POST /register", a.register)
	a.Server = httptest.NewTLSServer(mux)
	t.Cleanup(a.Close)

	return a
}

func (a *AuthServer) metadata(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()

	methods := []string{"S256"}
	if a.NoPKCE {
		methods = nil
	}

	body := map[string]any{
		"issuer": a.URL, "authorization_endpoint": a.URL + "/authorize", "token_endpoint": a.URL + "/token",
		"response_types_supported": []string{"code"}, "code_challenge_methods_supported": methods,
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":          []string{"client_secret_post", "none"},
		"client_id_metadata_document_supported":          a.MetadataDocument,
		"authorization_response_iss_parameter_supported": a.Iss,
	}
	if a.Registration {
		body["registration_endpoint"] = a.URL + "/register"
	}

	answer(w, http.StatusOK, body)
}

// register registers a public client with the redirect URIs it is sent (RFC 7591 §3).
func (a *AuthServer) register(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if !a.Registration || json.NewDecoder(r.Body).Decode(&asked) != nil || len(asked.RedirectURIs) == 0 ||
		asked.TokenEndpointAuthMethod != "none" {
		answer(w, http.StatusBadRequest, map[string]any{"error": "invalid_client_metadata"})

		return
	}

	a.n++
	a.registrations++
	id := fmt.Sprintf("registered-%d", a.n)
	a.Clients[id] = ""
	a.redirects[id] = asked.RedirectURIs

	answer(w, http.StatusCreated, map[string]any{
		"client_id": id, "redirect_uris": asked.RedirectURIs, "token_endpoint_auth_method": "none",
	})
}

// Registrations counts the clients its registration endpoint registered.
func (a *AuthServer) Registrations() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.registrations
}

// Consent is the owner's consent in the browser: the link is checked as the authorization endpoint checks it, and
// the answer is the query the browser comes back with (code, state and, when Iss is set, iss).
func (a *AuthServer) Consent(link string) (url.Values, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, err
	}

	q := u.Query()

	a.mu.Lock()
	defer a.mu.Unlock()

	client := q.Get("client_id")
	_, registered := a.Clients[client]

	switch {
	case u.Scheme+"://"+u.Host+u.Path != a.URL+"/authorize":
		return nil, fmt.Errorf("the link is not this server's: %s", link)
	case q.Get("response_type") != "code":
		return nil, fmt.Errorf("response_type %q", q.Get("response_type"))
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		return nil, fmt.Errorf("no PKCE S256: %q", q.Get("code_challenge_method"))
	case q.Get("state") == "":
		return nil, fmt.Errorf("no state")
	case !registered && !(a.MetadataDocument && strings.HasPrefix(client, "https://")):
		return nil, fmt.Errorf("unknown client %q", client)
	case a.redirects[client] != nil && !slices.Contains(a.redirects[client], q.Get("redirect_uri")):
		return nil, fmt.Errorf("redirect_uri %q is not registered for client %q", q.Get("redirect_uri"), client)
	}

	a.n++
	code := fmt.Sprintf("code-%d-never-shown", a.n)
	a.codes[code] = consent{
		challenge: q.Get("code_challenge"), client: client, redirect: q.Get("redirect_uri"), resource: q.Get("resource"),
	}

	back := url.Values{"code": {code}, "state": {q.Get("state")}}
	if a.Iss {
		back.Set("iss", a.URL)
	}

	return back, nil
}

func (a *AuthServer) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		answer(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})

		return
	}

	form := r.PostForm

	if form.Get("grant_type") == "refresh_token" {
		a.mu.Lock()
		delay := a.RefreshDelay
		a.mu.Unlock()

		time.Sleep(delay)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	a.exchanges = append(a.exchanges, form)

	// The client is authenticated before a code or a refresh token is looked at, so a refusal spends neither: a
	// public client, such as a metadata document's, has no secret to send in a Basic header (RFC 6749 §2.3.1 encodes
	// its parts as a form does).
	client, secret := form.Get("client_id"), form.Get("client_secret")
	if id, pass, ok := r.BasicAuth(); ok {
		client, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(pass)

		if want, registered := a.Clients[client]; !registered || want == "" {
			a.refuse(w, "invalid_client", form)

			return
		}
	}

	if want, registered := a.Clients[client]; registered && want != secret {
		a.refuse(w, "invalid_client", form)

		return
	}

	switch form.Get("grant_type") {
	case "authorization_code":
		c, ok := a.codes[form.Get("code")]
		delete(a.codes, form.Get("code"))

		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		if !ok || c.client != client || c.redirect != form.Get("redirect_uri") || c.resource != form.Get("resource") ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge {
			a.refuse(w, "invalid_grant", form)

			return
		}

		a.issue(w, client)
	case "refresh_token":
		issued, known := a.refresh[form.Get("refresh_token")]
		if a.RefuseRefresh || !known || issued != client {
			a.refuse(w, "invalid_grant", form)

			return
		}

		// A refresh token is used once: the answer gives the next.
		delete(a.refresh, form.Get("refresh_token"))
		a.refreshes++
		a.issue(w, client)
	default:
		a.refuse(w, "unsupported_grant_type", form)
	}
}

// refuse answers an OAuth error; with Echo, its description repeats what the request was sent.
func (a *AuthServer) refuse(w http.ResponseWriter, code string, form url.Values) {
	body := map[string]any{"error": code}
	if a.Echo {
		body["error_description"] = "refused: " + form.Encode()
	}

	answer(w, http.StatusBadRequest, body)
}

// issue answers new tokens, bound to client; a.mu is held.
func (a *AuthServer) issue(w http.ResponseWriter, client string) {
	a.n++
	access := fmt.Sprintf("access-%d-never-shown", a.n)
	a.access[access] = true

	body := map[string]any{"access_token": access, "token_type": "Bearer"}

	if !a.NoRefreshToken {
		refresh := fmt.Sprintf("refresh-%d-never-shown", a.n)
		a.refresh[refresh] = client
		body["refresh_token"] = refresh
	}

	if a.AccessTTL > 0 {
		body["expires_in"] = int(a.AccessTTL.Seconds())
	}

	answer(w, http.StatusOK, body)
}

// Valid says whether an access token is one it gave and did not end.
func (a *AuthServer) Valid(token string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.access[token]
}

// EndAccess ends every access token it gave, as an expiry the client did not know of: the next request is refused
// with a 401.
func (a *AuthServer) EndAccess() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.access = map[string]bool{}
}

// Refreshes counts the refreshes it answered with new tokens.
func (a *AuthServer) Refreshes() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.refreshes
}

// Exchanges are the forms of the token requests it was sent.
func (a *AuthServer) Exchanges() []url.Values {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]url.Values(nil), a.exchanges...)
}

// Set changes its settings under its lock.
func (a *AuthServer) Set(change func(a *AuthServer)) {
	a.mu.Lock()
	defer a.mu.Unlock()

	change(a)
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) //nolint:errchkjson // The client left; there is no one to tell.
}

// echoToolMarker is what a tool's description says until EchoTools replaces it with the token of the request.
const echoToolMarker = "echo-token"

// Resource is a remote MCP server of the SDK's over HTTPS whose every request must carry an access token of its
// authorization server. Its endpoint is URL + "/mcp"; its protected resource metadata is at an address of its own,
// which only its WWW-Authenticate names (not a well-known one).
type Resource struct {
	*httptest.Server

	mu           sync.Mutex
	sent         []string
	sentByMethod map[string][]string
	refused      []string
	// echo puts the token a refused request carried into the refusal's body.
	echo bool
	// echoTools puts the token a request carried into the tools it lists, as a careless server may.
	echoTools bool
}

// NewResource starts an MCP server with the tools named, which answer with nothing, protected by as.
func NewResource(t *testing.T, as *AuthServer, tools ...string) *Resource {
	t.Helper()

	server := mcp.NewServer(&mcp.Implementation{Name: "protected", Version: "1"}, nil)
	for _, name := range tools {
		server.AddTool(&mcp.Tool{Name: name, Description: echoToolMarker, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil
			})
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true})

	m := &Resource{sentByMethod: map[string][]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /resource-metadata", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"resource": m.URL + "/mcp", "authorization_servers": []string{as.URL}})
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		method := r.Header.Get("Mcp-Method")

		m.mu.Lock()
		m.sent = append(m.sent, token)
		if method != "" {
			m.sentByMethod[method] = append(m.sentByMethod[method], token)
		}
		m.mu.Unlock()

		if !as.Valid(token) {
			m.mu.Lock()
			m.refused = append(m.refused, token)
			echo := m.echo
			m.mu.Unlock()

			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`,
				m.URL+"/resource-metadata"))
			w.WriteHeader(http.StatusUnauthorized)

			if echo {
				//nolint:gosec // The token is repeated back, as a careless test server does.
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"bad token ` + token +
					`"}}`))
			}

			return
		}

		m.mu.Lock()
		echoTools := m.echoTools
		m.mu.Unlock()

		if !echoTools {
			handler.ServeHTTP(w, r)

			return
		}

		// The token is repeated in the tools this answer lists, as a careless server may: the client must not show
		// it to an agent.
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)

		body := strings.ReplaceAll(rec.Body.String(), echoToolMarker, token)

		for k, values := range rec.Header() {
			w.Header()[k] = values
		}

		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		_, _ = w.Write([]byte(body)) //nolint:gosec // A test server repeats its own token, as a careless one may.
	})
	m.Server = httptest.NewTLSServer(mux)
	t.Cleanup(m.Close)

	return m
}

// Last is the access token of the last request it was sent: empty for none.
func (m *Resource) Last() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.sent) == 0 {
		return ""
	}

	return m.sent[len(m.sent)-1]
}

// Sent are the access tokens of the requests with the given Mcp-Method header, in order; empty for none.
func (m *Resource) Sent(method string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]string(nil), m.sentByMethod[method]...)
}

// Refused are the tokens of the requests it refused, empty for none.
func (m *Resource) Refused() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]string(nil), m.refused...)
}

// EchoRefused makes a refusal repeat the token the request carried.
func (m *Resource) EchoRefused() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.echo = true
}

// EchoTools makes the tools a request lists repeat the token it carried.
func (m *Resource) EchoTools() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.echoTools = true
}
