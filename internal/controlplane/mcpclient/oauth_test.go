package mcpclient_test

import (
	"context"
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

		cb := mcpclient.Callback{Code: back.Get("code"), State: back.Get("state"), Iss: back.Get("iss")}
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

// Scenario (#1772, review): the issuer is required before the code is exchanged even from an authorization server
// that does not advertise RFC 9207's parameter, as the spec says. The code is never sent without it.
func TestASignInRequiresTheIssuerFromAServerThatDoesNotAdvertiseIt(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t)
	w.as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, false })
	ctx := t.Context()

	found, err := w.client.Discover(ctx, w.srv)
	require.NoError(t, err)

	var links []string

	_, err = w.client.SignIn(ctx, w.srv, found, mcpclient.SignInClient{
		MetadataDocument: metadataURL, RedirectURL: redirectURL,
	}, w.browser(t, &links, nil))
	require.ErrorContains(t, err, "sent no issuer back")
	assert.Empty(t, w.as.Exchanges(), "the code is never exchanged")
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
