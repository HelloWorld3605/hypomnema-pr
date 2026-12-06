package mcpclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient/oauthtest"
)

const (
	metadataURL = "https://hypomnema.example/api/v1/integrations/mcp/oauth/client-metadata"
	redirectURL = "https://hypomnema.example/api/v1/integrations/mcp/oauth/callback"
)

// oauthWorld is an authorization server, the MCP server it protects, and a client that may reach both.
type oauthWorld struct {
	as     *oauthtest.AuthServer
	res    *oauthtest.Resource
	client *mcpclient.Client
	srv    mcpclient.Server
}

func newOAuthWorld(t *testing.T) *oauthWorld {
	t.Helper()

	as := oauthtest.NewAuthServer(t)
	res := oauthtest.NewResource(t, as, "search")

	return &oauthWorld{
		as: as, res: res, client: clientOf(t, res.Server, netip.MustParsePrefix("127.0.0.1/32")),
		srv: mcpclient.Server{URL: res.URL + "/mcp"},
	}
}

// browser is the owner's browser: it consents at the authorization server and comes back with what it was given,
// which change may alter first. links collects the links it was given.
func (w *oauthWorld) browser(t *testing.T, links *[]string, change func(*mcpclient.Callback),
) func(context.Context, string) (mcpclient.Callback, error) {
	t.Helper()

	return func(_ context.Context, link string) (mcpclient.Callback, error) {
		*links = append(*links, link)

		back, err := w.as.Consent(link)
		if err != nil {
			return mcpclient.Callback{}, err
		}

		u, err := url.Parse(link)
		if err != nil {
			return mcpclient.Callback{}, err
		}

		cb := mcpclient.Callback{Code: back.Get("code"), State: back.Get("state"), Iss: back.Get("iss"),
			Redirect: u.Query().Get("redirect_uri")}
		if change != nil {
			change(&cb)
		}

		return cb, nil
	}
}

// Scenario (#1772, decision 4): a server refuses a request without a token; its WWW-Authenticate names its
// protected resource metadata at an address of its own, which names the authorization server. That server takes a
// Client ID Metadata Document, so Hypomnema's document's address is the client's id. The link asks for a code with
// PKCE S256, the state and the resource; the browser comes back with the code, the state and the issuer, which the
// server says it sends; the code is exchanged with the verifier and the resource; the tokens open the server.
func TestASignInFindsItsServerThroughWWWAuthenticateAndUsesTheMetadataDocument(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })
	ctx := t.Context()

	found, err := w.client.Discover(ctx, w.srv)
	require.NoError(t, err)
	assert.Equal(t, w.as.URL, found.Issuer,
		"found through the metadata the WWW-Authenticate named, at no well-known address")
	assert.True(t, found.MetadataDocument)
	assert.Equal(t, w.as.URL+"/token", found.TokenURL)

	var links []string

	grant, err := w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
		MetadataDocument: metadataURL, RedirectURL: redirectURL,
	}, w.browser(t, &links, nil))
	require.NoError(t, err)

	require.Len(t, links, 1)
	link, err := url.Parse(links[0])
	require.NoError(t, err)

	q := link.Query()
	assert.Equal(t, metadataURL, q.Get("client_id"))
	assert.Equal(t, redirectURL, q.Get("redirect_uri"))
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.NotEmpty(t, q.Get("code_challenge"))
	assert.NotEmpty(t, q.Get("state"))
	assert.Equal(t, w.srv.URL, q.Get("resource"), "the resource indicator of RFC 8707")

	// x/oauth2 tries the client in a Basic header first, which a public client cannot be, then in the form.
	exchanges := w.as.Exchanges()
	require.NotEmpty(t, exchanges)
	last := exchanges[len(exchanges)-1]
	assert.Equal(t, metadataURL, last.Get("client_id"))
	assert.NotEmpty(t, last.Get("code_verifier"))
	assert.Equal(t, w.srv.URL, last.Get("resource"))

	assert.Equal(t, w.as.URL, grant.Issuer)
	assert.Equal(t, w.as.URL+"/token", grant.TokenURL)
	assert.Equal(t, metadataURL, grant.ClientID)
	assert.True(t, w.as.Valid(grant.AccessToken))
	assert.NotEmpty(t, grant.RefreshToken)

	tokens := &fixedTokens{token: grant.AccessToken}
	srv := w.srv
	srv.OAuth = tokens

	status := w.client.Check(ctx, srv)
	require.Equal(t, mcpclient.StateConnected, status.State, status.Reason)
	assert.Equal(t, []string{"search"}, status.ToolNames)
}

// Scenario (#1772, decision 4): an authorization server that takes no metadata document. A sign-in without a client
// says which redirect URI to register one with; with the client the owner registered, its id is in the link and its
// secret goes with the code to the token endpoint.
func TestASignInWithAClientRegisteredByHand(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.Clients["hypomnema"], a.Iss = "client-secret-never-shown", true })
	ctx := t.Context()

	found, err := w.client.Discover(ctx, w.srv)
	require.NoError(t, err)
	assert.False(t, found.MetadataDocument)

	var links []string

	_, err = w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
		MetadataDocument: metadataURL, RedirectURL: redirectURL,
	}, w.browser(t, &links, nil))
	require.ErrorIs(t, err, mcpclient.ErrInvalid)
	require.ErrorContains(t, err, "takes no Client ID Metadata Document; register a client there whose redirect "+
		"URI is "+redirectURL)
	assert.Empty(t, links, "no browser is sent to a sign-in that cannot complete")

	grant, err := w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
		ID: "hypomnema", Secret: "client-secret-never-shown", RedirectURL: redirectURL,
	}, w.browser(t, &links, nil))
	require.NoError(t, err)

	require.Len(t, links, 1)
	assert.Contains(t, links[0], "client_id=hypomnema")
	assert.Equal(t, "hypomnema", grant.ClientID)
	assert.Equal(t, "client-secret-never-shown", w.as.Exchanges()[0].Get("client_secret"))
	assert.True(t, w.as.Valid(grant.AccessToken))
}

// Scenario (#1772, decision 4): what the browser comes back with is checked before the code is exchanged. Another
// state is refused; so is another issuer, or none from a server that says it sends one (RFC 9207). An authorization
// server that does not offer PKCE S256 is refused before any link.
func TestASignInRefusesAWrongStateOrIssuerAndAServerWithoutPKCE(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(*mcpclient.Callback)
		want   string
	}{
		{"another state", func(cb *mcpclient.Callback) { cb.State = "forged" }, "state mismatch"},
		{"another issuer", func(cb *mcpclient.Callback) { cb.Iss = "https://evil.example" }, "does not match"},
		{"no issuer", func(cb *mcpclient.Callback) { cb.Iss = "" }, "sent no issuer back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newOAuthWorld(t)
			w.as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })

			found, err := w.client.Discover(t.Context(), w.srv)
			require.NoError(t, err)

			var links []string

			_, err = w.client.SignIn(t.Context(), w.srv, found, mcpclient.SignInClient{
				MetadataDocument: metadataURL, RedirectURL: redirectURL,
			}, w.browser(t, &links, tc.change))
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "never-shown", "the code is in no error")
			assert.Empty(t, w.as.Exchanges(), "the code is never exchanged")
		})
	}

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.NoPKCE = true, true })

	_, err := w.client.Discover(t.Context(), w.srv)
	require.ErrorContains(t, err, "does not offer PKCE with S256")
}

// Scenario (#1772, decision 4): a refresh token is exchanged with the client the tokens were issued to; one the
// authorization server refused for good says so (ErrRefreshRefused), and the error, which the server filled with
// what it was sent, holds no token and no client secret.
func TestARefreshIsRefusedForGoodWithoutRepeatingItsTokens(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.Clients["hypomnema"], a.Iss = "client-secret-never-shown", true })
	ctx := t.Context()

	found, err := w.client.Discover(ctx, w.srv)
	require.NoError(t, err)

	var links []string

	grant, err := w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
		ID: "hypomnema", Secret: "client-secret-never-shown", RedirectURL: redirectURL,
	}, w.browser(t, &links, nil))
	require.NoError(t, err)

	next, err := w.client.Refresh(ctx, grant, "client-secret-never-shown")
	require.NoError(t, err)
	assert.NotEqual(t, grant.AccessToken, next.AccessToken)
	assert.True(t, w.as.Valid(next.AccessToken))
	assert.Equal(t, 1, w.as.Refreshes())

	w.as.Set(func(a *oauthtest.AuthServer) { a.RefuseRefresh, a.Echo = true, true })

	_, err = w.client.Refresh(ctx, next, "client-secret-never-shown")
	require.ErrorIs(t, err, mcpclient.ErrRefreshRefused)
	assert.NotContains(t, err.Error(), "never-shown")
}

// Scenario (#1772, PR 9; owner, 2026-12-05): the issuer of an authorization response is checked as Codex checks it
// (codex-rs/rmcp-client/src/oauth_callback.rs; RFC 9207 §2.4, RFC 9700 §4.4.2). From an authorization server that
// advertises it, it is required and must be its own. From one that does not, the browser comes back to the server's
// own callback, where a response without one is taken; on the shared callback, or another server's, it is refused; and
// an issuer that is sent anyway is still compared. A refused response's code is never exchanged.
func TestTheIssuerIsRequiredOnlyWhereAdvertisedAndTheCallbackIsTheServersOwnOtherwise(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		advertised bool
		redirect   func(own string) string
		back       func(cb *mcpclient.Callback, issuer string)
		want       string
	}{
		{name: "advertised and missing", advertised: true,
			back: func(cb *mcpclient.Callback, _ string) { cb.Iss = "" }, want: "sent no issuer back"},
		{name: "advertised and wrong", advertised: true,
			back: func(cb *mcpclient.Callback, _ string) { cb.Iss = "https://evil.example" }, want: "does not match"},
		{name: "not advertised, missing, on the server's own callback"},
		{name: "not advertised, present and right, on the server's own callback",
			back: func(cb *mcpclient.Callback, issuer string) { cb.Iss = issuer }},
		{name: "not advertised, present and wrong",
			back: func(cb *mcpclient.Callback, _ string) { cb.Iss = "https://evil.example" }, want: "does not match"},
		{name: "not advertised, missing, back on the shared callback",
			back: func(cb *mcpclient.Callback, _ string) { cb.Redirect = redirectURL },
			want: "came back to another callback"},
		{name: "not advertised, the sign-in on the shared callback",
			redirect: func(string) string { return redirectURL }, want: "the server's own callback"},
		{name: "not advertised, the sign-in on another server's callback",
			redirect: func(string) string {
				return redirectURL + "/" + mcpclient.CallbackID("https://other.example/mcp")
			}, want: "the server's own callback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newOAuthWorld(t)
			w.as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, tc.advertised })
			ctx := t.Context()

			found, err := w.client.Discover(ctx, w.srv)
			require.NoError(t, err)
			assert.Equal(t, tc.advertised, found.IssuerBound)

			own := found.RedirectURL(redirectURL, w.srv.URL)
			if tc.advertised {
				assert.Equal(t, redirectURL, own, "an issuer-bound server shares the callback")
			} else {
				assert.Equal(t, redirectURL+"/"+mcpclient.CallbackID(w.srv.URL), own)
			}

			redirect := own
			if tc.redirect != nil {
				redirect = tc.redirect(own)
			}

			var links []string

			grant, err := w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
				MetadataDocument: metadataURL, RedirectURL: redirect,
			}, w.browser(t, &links, func(cb *mcpclient.Callback) {
				if tc.back != nil {
					tc.back(cb, w.as.URL)
				}
			}))

			if tc.want == "" {
				require.NoError(t, err)
				assert.True(t, w.as.Valid(grant.AccessToken))
				assert.Equal(t, redirect, w.as.Exchanges()[len(w.as.Exchanges())-1].Get("redirect_uri"))

				return
			}

			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "never-shown", "the code is in no error")
			assert.Empty(t, w.as.Exchanges(), "the code is never exchanged")
		})
	}
}

// Scenario (#1772, PR 9; owner, 2026-12-04): an authorization server that takes no metadata document but has a
// registration endpoint (RFC 7591) registers a public client for the callback asked, without a secret, as Codex's
// client falls back to dynamic registration; the client signs in with PKCE. One without the endpoint cannot register.
func TestAClientIsRegisteredWhereTheAuthorizationServerHasARegistrationEndpoint(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.Registration = true })
	ctx := t.Context()

	found, err := w.client.Discover(ctx, w.srv)
	require.NoError(t, err)
	assert.False(t, found.MetadataDocument)
	assert.Equal(t, w.as.URL+"/register", found.RegistrationURL)

	redirect := found.RedirectURL(redirectURL, w.srv.URL)

	reg, err := w.client.Register(ctx, found, redirect)
	require.NoError(t, err)
	assert.NotEmpty(t, reg.ID)
	assert.Empty(t, reg.Secret, "a public client")
	assert.Equal(t, 1, w.as.Registrations())

	var links []string

	grant, err := w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{ID: reg.ID, RedirectURL: redirect},
		w.browser(t, &links, nil))
	require.NoError(t, err)
	assert.Equal(t, reg.ID, grant.ClientID)
	assert.True(t, w.as.Valid(grant.AccessToken))

	w.as.Set(func(a *oauthtest.AuthServer) { a.Registration = false })

	found, err = w.client.Discover(ctx, w.srv)
	require.NoError(t, err)
	assert.Empty(t, found.RegistrationURL)

	_, err = w.client.Register(ctx, found, redirect)
	require.ErrorIs(t, err, mcpclient.ErrInvalid)
}

// Scenario (#1772, review): an authorization server that answered a discovery request with a 5xx is down, not asking
// for a sign-in. Its answer is kept as the diagnostic, with nothing of the headers sent.
func TestDiscoverTellsAnUnavailableServerFromASignIn(t *testing.T) {
	t.Parallel()

	const headerValue = "ctx7-key-never-shown"

	down := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)

	client := clientOf(t, down, netip.MustParsePrefix("127.0.0.1/32"))

	_, err := client.Discover(t.Context(), mcpclient.Server{
		URL: down.URL, Headers: map[string]string{"X-Key": headerValue},
	})
	require.ErrorIs(t, err, mcpclient.ErrServerUnavailable)
	require.NotErrorIs(t, err, mcpclient.ErrSignInRequired)
	require.ErrorContains(t, err, "503")
	assert.NotContains(t, err.Error(), headerValue)
}

// Scenario (#1772, review): a manual client's secret the authorization server no longer takes is a refusal for good:
// a refresh never mends it, and the error holds neither the secret nor a token.
func TestARefreshRefusedForItsClientIsRefusedForGood(t *testing.T) {
	t.Parallel()

	const secret = "client-secret-never-shown"

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.Clients["hypomnema"], a.Iss = secret, true })
	ctx := t.Context()

	found, err := w.client.Discover(ctx, w.srv)
	require.NoError(t, err)

	var links []string

	grant, err := w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
		ID: "hypomnema", Secret: secret, RedirectURL: redirectURL,
	}, w.browser(t, &links, nil))
	require.NoError(t, err)

	w.as.Set(func(a *oauthtest.AuthServer) { a.Clients["hypomnema"] = "rotated-secret-never-shown" })

	_, err = w.client.Refresh(ctx, grant, secret)
	require.ErrorIs(t, err, mcpclient.ErrRefreshRefused)
	require.ErrorContains(t, err, "invalid_client")
	assert.NotContains(t, err.Error(), "never-shown")
}

// fixedTokens gives one token, and on a refusal the token refresh gives, when there is one.
type fixedTokens struct {
	mu       sync.Mutex
	token    string
	refresh  func() (string, error)
	refusals atomic.Int32
}

func (f *fixedTokens) Token(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.token, nil
}

func (f *fixedTokens) Refused(_ context.Context, sent string) error {
	f.refusals.Add(1)

	if f.refresh == nil {
		return mcpclient.ErrSignInRequired
	}

	token, err := f.refresh()
	if err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if token == sent {
		// Nothing newer: the request is sent again with the same token, once.
		return nil
	}

	f.token = token

	return nil
}

// Scenario (#1772, decision 4): a session's server ends its token (a 401). The session asks for another once and
// sends the request again with it. When the new one is refused too, the request fails as needing a sign-in after
// one more ask, never in a loop, and its error holds no token, though the server repeated it.
func TestASessionAsksForANewTokenOnceWhenTheServerRefusesIt(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })
	w.res.EchoRefused()
	ctx := t.Context()

	found, err := w.client.Discover(ctx, w.srv)
	require.NoError(t, err)

	var links []string

	grant, err := w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
		MetadataDocument: metadataURL, RedirectURL: redirectURL,
	}, w.browser(t, &links, nil))
	require.NoError(t, err)

	tokens := &fixedTokens{token: grant.AccessToken, refresh: func() (string, error) {
		next, err := w.client.Refresh(ctx, grant, "")
		if err != nil {
			return "", err
		}

		grant = next

		return next.AccessToken, nil
	}}
	srv := w.srv
	srv.OAuth = tokens

	session, err := w.client.Connect(ctx, srv)
	require.NoError(t, err)

	defer session.Close() //nolint:errcheck // test

	w.as.EndAccess()

	_, err = session.List(ctx)
	require.NoError(t, err, "listed with the new token")
	assert.Equal(t, int32(1), tokens.refusals.Load())
	assert.Equal(t, 1, w.as.Refreshes())

	stale := tokens.token
	tokens.refresh = func() (string, error) { return stale, nil }

	w.as.EndAccess()

	_, err = session.List(ctx)
	require.ErrorIs(t, err, mcpclient.ErrSignInRequired)
	assert.Equal(t, int32(2), tokens.refusals.Load(), "asked once for this request, then it failed")
	assert.NotContains(t, err.Error(), stale)
	assert.NotContains(t, err.Error(), "never-shown")
}

// Scenario (#1772): a server that answers without a credential asks for no sign-in, and Discover says so.
func TestDiscoverSaysWhenAServerAsksForNoSignIn(t *testing.T) {
	t.Parallel()

	_, srv, client := serve(t, nil, nil)

	_, err := client.Discover(t.Context(), mcpclient.Server{URL: srv.URL})
	require.Error(t, err)
	require.NotErrorIs(t, err, mcpclient.ErrSignInRequired)
	assert.ErrorContains(t, err, "does not ask for a sign-in")
}

// Scenario (#1830): RFC 9728 §3.3 requires the protected resource metadata's resource member to match the server's
// address. A challenge pointing at metadata for another resource, or well-known metadata whose resource differs (or is
// empty), is refused before any request reaches the authorization server.
func TestDiscoverRefusesMismatchedProtectedResourceMetadata(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		setup   func(mux *http.ServeMux, baseURL, asURL string) (wantMetaURL string)
		wantErr string
	}{
		{
			name: "challenge resource_metadata for another resource",
			setup: func(mux *http.ServeMux, baseURL, asURL string) string {
				metaURL := baseURL + "/resource-metadata"
				mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /resource-metadata", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              "https://other.example/mcp",
						"authorization_servers": []string{asURL},
					})
				})

				return metaURL
			},
			wantErr: "https://other.example/mcp",
		},
		{
			name: "path well-known resource differs",
			setup: func(mux *http.ServeMux, baseURL, asURL string) string {
				metaURL := baseURL + "/.well-known/oauth-protected-resource/mcp"
				mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("WWW-Authenticate", "Bearer")
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              "https://other.example/mcp",
						"authorization_servers": []string{asURL},
					})
				})

				return metaURL
			},
			wantErr: "https://other.example/mcp",
		},
		{
			name: "root well-known resource differs from endpoint path",
			setup: func(mux *http.ServeMux, baseURL, asURL string) string {
				metaURL := baseURL + "/.well-known/oauth-protected-resource"
				mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("WWW-Authenticate", "Bearer")
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL,
						"authorization_servers": []string{asURL},
					})
				})

				return metaURL
			},
			wantErr: "is for",
		},
		{
			name: "empty resource in metadata",
			setup: func(mux *http.ServeMux, baseURL, asURL string) string {
				metaURL := baseURL + "/resource-metadata"
				mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /resource-metadata", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"authorization_servers": []string{asURL},
					})
				})

				return metaURL
			},
			wantErr: `is for ""`,
		},
		{
			name: "non-https authorization server in metadata",
			setup: func(mux *http.ServeMux, baseURL, _ string) string {
				metaURL := baseURL + "/resource-metadata"
				mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /resource-metadata", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{"http://auth.example"},
					})
				})

				return metaURL
			},
			wantErr: "non-https authorization server http://auth.example",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var asRequests atomic.Int32

			as := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asRequests.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(as.Close)

			mux := http.NewServeMux()
			srv := httptest.NewTLSServer(mux)
			t.Cleanup(srv.Close)

			wantMetaURL := tc.setup(mux, srv.URL, as.URL)
			client := clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))

			_, err := client.Discover(t.Context(), mcpclient.Server{URL: srv.URL + "/mcp"})
			require.Error(t, err)
			require.ErrorContains(t, err, wantMetaURL)
			require.ErrorContains(t, err, tc.wantErr)
			assert.Zero(t, asRequests.Load(), "no request reaches the authorization server on a metadata mismatch")
		})
	}
}

// Scenario (#1830): a resource_metadata address in WWW-Authenticate must use https. A non-https address is refused
// immediately, named in the sanitized reason without leaking header secrets, with no request to the authorization
// server or fallback well-known endpoints.
func TestDiscoverRefusesNonHTTPSResourceMetadata(t *testing.T) {
	t.Parallel()

	const headerValue = "ctx7-key-never-shown"

	var (
		asRequests       atomic.Int32
		wellKnownFetched atomic.Int32
	)

	as := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asRequests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(as.Close)

	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	badMeta := "http://meta.example/prm?k=" + headerValue
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, badMeta))
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("GET /.well-known/", func(w http.ResponseWriter, _ *http.Request) {
		wellKnownFetched.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              srv.URL + "/mcp",
			"authorization_servers": []string{as.URL},
		})
	})

	client := clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))

	_, err := client.Discover(t.Context(), mcpclient.Server{
		URL: srv.URL + "/mcp", Headers: map[string]string{"X-Key": headerValue},
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "http://meta.example/prm")
	require.ErrorContains(t, err, "https://")
	assert.NotContains(t, err.Error(), headerValue)
	assert.Zero(t, wellKnownFetched.Load(), "must not fall back to well-known on a non-https resource_metadata")
	assert.Zero(t, asRequests.Load(), "no request reaches the authorization server")
}

// Scenario (#1830): trailing slash differences between prm.Resource and srv.URL are normalized as RFC 8414 §3.3
// compares issuers.
func TestDiscoverAcceptsResourceWithTrailingSlashDifference(t *testing.T) {
	t.Parallel()

	as := oauthtest.NewAuthServer(t)
	as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })

	mux := http.NewServeMux()
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)

	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/resource-metadata"`, srv.URL))
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("GET /resource-metadata", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              srv.URL + "/mcp/",
			"authorization_servers": []string{as.URL},
		})
	})

	client := clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))

	found, err := client.Discover(t.Context(), mcpclient.Server{URL: srv.URL + "/mcp"})
	require.NoError(t, err)
	assert.Equal(t, as.URL, found.Issuer)
	assert.True(t, found.MetadataDocument)
}

// Scenario (#2236): a server that answers 400 to an unknown protocol version on the initial probe (such as
// Mcp-Protocol-Version: 2026-07-28) before checking credentials. Discovery falls back to a legacy initialize
// (2025-11-25, then without Mcp-Protocol-Version) and finally to RFC 9728 path metadata, bounded to at most 4
// requests to the resource server while preserving 200 (no sign-in), 400 without metadata (no sign-in), and 5xx
// (unavailable) behavior and stripping Authorization headers on every probe.
func TestDiscoverFallsBackWhenServerRejectsProtocolVersion(t *testing.T) {
	t.Parallel()

	const (
		authSecret  = "bearer-secret-never-shown"
		customValue = "ops-team"
	)

	for _, tc := range []struct {
		name      string
		setup     func(mux *http.ServeMux, baseURL, asURL string)
		wantFound bool
		wantErr   string
		wantIs    error
		maxReqs   int32
	}{
		{
			name: "version 400 then 401 with resource_metadata",
			setup: func(mux *http.ServeMux, baseURL, asURL string) {
				metaURL := baseURL + "/.well-known/oauth-protected-resource/mcp"
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Mcp-Protocol-Version") == "2026-07-28" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}

					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{asURL},
					})
				})
			},
			wantFound: true,
			maxReqs:   4,
		},
		{
			name: "any protocol version header 400 then 401 without header",
			setup: func(mux *http.ServeMux, baseURL, asURL string) {
				metaURL := baseURL + "/.well-known/oauth-protected-resource/mcp"
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Mcp-Protocol-Version") != "" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}

					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{asURL},
					})
				})
			},
			wantFound: true,
			maxReqs:   4,
		},
		{
			name: "400 to everything with path protected resource metadata",
			setup: func(mux *http.ServeMux, baseURL, asURL string) {
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{asURL},
					})
				})
			},
			wantFound: true,
			maxReqs:   4,
		},
		{
			name: "400 to everything and no metadata",
			setup: func(mux *http.ServeMux, _, _ string) {
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
				})
			},
			wantErr: "the server does not ask for a sign-in: it answered 400 to a request without one",
			maxReqs: 4,
		},
		{
			name: "200 to probe with no auth",
			setup: func(mux *http.ServeMux, baseURL, asURL string) {
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{asURL},
					})
				})
			},
			wantErr: "the server does not ask for a sign-in: it answered 200 to a request without one",
			maxReqs: 1,
		},
		{
			name: "5xx stays unavailable",
			setup: func(mux *http.ServeMux, _, _ string) {
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Mcp-Protocol-Version") == "2026-07-28" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}

					w.WriteHeader(http.StatusServiceUnavailable)
				})
			},
			wantErr: "503",
			wantIs:  mcpclient.ErrServerUnavailable,
			maxReqs: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			as := oauthtest.NewAuthServer(t)
			as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })

			var (
				reqs    atomic.Int32
				sawAuth atomic.Bool
				mux     = http.NewServeMux()
			)

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				if r.Header.Get("Authorization") != "" {
					sawAuth.Store(true)
				}

				mux.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)

			tc.setup(mux, srv.URL, as.URL)

			client := clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))
			found, err := client.Discover(t.Context(), mcpclient.Server{
				URL:     srv.URL + "/mcp",
				Headers: map[string]string{"Authorization": "Bearer " + authSecret, "X-Team": customValue},
			})

			assert.False(t, sawAuth.Load(), "Authorization header must be stripped on every discovery request")
			assert.LessOrEqual(t, reqs.Load(), tc.maxReqs, "discovery requests to resource server must stay bounded")

			if tc.wantFound {
				require.NoError(t, err)
				assert.Equal(t, as.URL, found.Issuer)
				assert.True(t, found.MetadataDocument)

				return
			}

			require.Error(t, err)
			require.NotErrorIs(t, err, mcpclient.ErrSignInRequired)
			if tc.wantIs != nil {
				require.ErrorIs(t, err, tc.wantIs)
			}

			require.ErrorContains(t, err, tc.wantErr)
			assert.NotContains(t, err.Error(), authSecret)
		})
	}
}

// Scenario (#2240): the request bound covers the whole OAuth discovery against the resource server (at most 6
// requests: 3 probe POSTs plus up to 3 distinct RFC 9728 metadata GETs), and duplicate metadata candidate URLs
// (such as WWW-Authenticate resource_metadata matching the path well-known address) are not fetched twice.
func TestDiscoverBoundsWholeDiscoveryRequests(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		setup        func(mux *http.ServeMux, baseURL, asURL string, pathReqs *atomic.Int32)
		wantReqs     int32
		wantPathReqs int32
	}{
		{
			name: "401 on 3rd attempt with resource_metadata equal to path returning 404 skips duplicate path fetch",
			setup: func(mux *http.ServeMux, baseURL, asURL string, pathReqs *atomic.Int32) {
				metaURL := baseURL + "/.well-known/oauth-protected-resource/mcp"
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Mcp-Protocol-Version") != "" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}

					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					pathReqs.Add(1)
					w.WriteHeader(http.StatusNotFound)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{asURL},
					})
				})
			},
			wantReqs:     5,
			wantPathReqs: 1,
		},
		{
			name: "401 on 3rd attempt with custom resource_metadata 404 and path 404 falls back to root within 6 requests",
			setup: func(mux *http.ServeMux, baseURL, asURL string, pathReqs *atomic.Int32) {
				metaURL := baseURL + "/custom-prm"
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Mcp-Protocol-Version") != "" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}

					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /custom-prm", func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNotFound)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					pathReqs.Add(1)
					w.WriteHeader(http.StatusNotFound)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{asURL},
					})
				})
			},
			wantReqs:     6,
			wantPathReqs: 1,
		},
		{
			name: "401 on 3rd attempt without resource_metadata and path 404 falls back to root within 5 requests",
			setup: func(mux *http.ServeMux, baseURL, asURL string, pathReqs *atomic.Int32) {
				mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Mcp-Protocol-Version") != "" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}

					w.Header().Set("WWW-Authenticate", "Bearer")
					w.WriteHeader(http.StatusUnauthorized)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
					pathReqs.Add(1)
					w.WriteHeader(http.StatusNotFound)
				})
				mux.HandleFunc("GET /.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"resource":              baseURL + "/mcp",
						"authorization_servers": []string{asURL},
					})
				})
			},
			wantReqs:     5,
			wantPathReqs: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			as := oauthtest.NewAuthServer(t)
			as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })

			var (
				reqs     atomic.Int32
				pathReqs atomic.Int32
				mux      = http.NewServeMux()
			)

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				mux.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)

			tc.setup(mux, srv.URL, as.URL, &pathReqs)

			client := clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))
			found, err := client.Discover(t.Context(), mcpclient.Server{URL: srv.URL + "/mcp"})
			require.NoError(t, err)
			assert.Equal(t, as.URL, found.Issuer)
			assert.Equal(t, tc.wantReqs, reqs.Load(), "whole discovery must stay within the resource-server request bound")
			assert.Equal(t, tc.wantPathReqs, pathReqs.Load(), "path metadata URL must not be fetched twice")
		})
	}
}

// Scenario (#2240): when an older server that needs no sign-in answers a fallback initialize probe with
// Mcp-Session-Id, discovery closes the opened session with DELETE carrying Mcp-Session-Id (matching the
// SDK's streamableClientConn.Close) while stripping Authorization headers.
func TestDiscoverClosesFallbackInitializeSession(t *testing.T) {
	t.Parallel()

	const (
		authSecret  = "bearer-secret-never-sent-on-delete"
		customValue = "ops-team"
	)

	for _, tc := range []struct {
		name            string
		rejectAllHeader bool
		sessionID       string
		deleteStatus    int
		wantDelete      bool
		wantProtocolHdr string
	}{
		{
			name:            "fallback initialize with 2025-11-25 closes session via DELETE",
			sessionID:       "sess-legacy-2025",
			deleteStatus:    http.StatusNoContent,
			wantDelete:      true,
			wantProtocolHdr: "2025-11-25",
		},
		{
			name:            "fallback initialize without protocol header closes session via DELETE without version header",
			rejectAllHeader: true,
			sessionID:       "sess-legacy-no-hdr",
			deleteStatus:    http.StatusNoContent,
			wantDelete:      true,
			wantProtocolHdr: "",
		},
		{
			name:         "stateless fallback initialize without Mcp-Session-Id sends no DELETE",
			sessionID:    "",
			deleteStatus: http.StatusNoContent,
			wantDelete:   false,
		},
		{
			name:            "DELETE returning 405 still reports no sign-in required",
			sessionID:       "sess-405",
			deleteStatus:    http.StatusMethodNotAllowed,
			wantDelete:      true,
			wantProtocolHdr: "2025-11-25",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				mu            sync.Mutex
				deleteCount   int
				deleteSession string
				deleteProto   string
				deleteTeam    string
				sawAuth       atomic.Bool
				mux           = http.NewServeMux()
			)

			mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
				pv := r.Header.Get("Mcp-Protocol-Version")
				if pv == "2026-07-28" || (tc.rejectAllHeader && pv != "") {
					w.WriteHeader(http.StatusBadRequest)
					return
				}

				if tc.sessionID != "" {
					w.Header().Set("Mcp-Session-Id", tc.sessionID)
				}

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`))
			})

			mux.HandleFunc("DELETE /mcp", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				deleteCount++
				deleteSession = r.Header.Get("Mcp-Session-Id")
				deleteProto = r.Header.Get("Mcp-Protocol-Version")
				deleteTeam = r.Header.Get("X-Team")
				mu.Unlock()

				w.WriteHeader(tc.deleteStatus)
			})

			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					sawAuth.Store(true)
				}

				mux.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)

			client := clientOf(t, srv, netip.MustParsePrefix("127.0.0.1/32"))
			_, err := client.Discover(t.Context(), mcpclient.Server{
				URL:     srv.URL + "/mcp",
				Headers: map[string]string{"Authorization": "Bearer " + authSecret, "X-Team": customValue},
			})

			require.Error(t, err)
			require.ErrorContains(t, err, "the server does not ask for a sign-in: it answered 200 to a request without one")
			assert.False(t, sawAuth.Load(), "Authorization header must be stripped on POST and DELETE")

			mu.Lock()
			defer mu.Unlock()

			if tc.wantDelete {
				assert.Equal(t, 1, deleteCount, "must send DELETE once to close opened fallback initialize session")
				assert.Equal(t, tc.sessionID, deleteSession)
				assert.Equal(t, tc.wantProtocolHdr, deleteProto)
				assert.Equal(t, customValue, deleteTeam)
			} else {
				assert.Zero(t, deleteCount, "must not send DELETE when no Mcp-Session-Id was returned")
			}
		})
	}
}
