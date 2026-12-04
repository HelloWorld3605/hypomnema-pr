package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/safedial"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient/oauthtest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const publicURL = "https://hypomnema.example"

// oauthWorld is the control plane with an authorization server and the MCP servers it protects.
type oauthWorld struct {
	*world
	as *oauthtest.AuthServer
}

func newOAuthWorld(t *testing.T, settings func(*oauthtest.AuthServer)) *oauthWorld {
	t.Helper()

	w := newWorld(t)
	as := oauthtest.NewAuthServer(t)
	// The sign-in requires the issuer back, as the spec does; a test that leaves it out says so itself.
	as.Set(func(a *oauthtest.AuthServer) { a.Iss = true })

	if settings != nil {
		as.Set(settings)
	}

	base, ok := as.Client().Transport.(*http.Transport)
	require.True(t, ok)

	client := mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32")))
	w.svc = integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(client).
		WithMCPOAuth(publicURL)

	return &oauthWorld{world: w, as: as}
}

var oauth = integration.MCPAuthOAuth

// add adds a server protected by the authorization server, whose auth is oauth.
func (w *oauthWorld) add(label string, tools ...string) (integration.Connection, *oauthtest.Resource) {
	w.t.Helper()

	res := oauthtest.NewResource(w.t, w.as, tools...)
	// Cleanups run last first: the sessions agents keep open end before the server closes.
	w.t.Cleanup(w.svc.CloseMCP)

	added, err := w.svc.ConnectMCP(w.t.Context(), integration.MCPID, label, integration.MCPServer{
		URL: res.URL + "/mcp", Auth: &oauth,
	})
	require.NoError(w.t, err)

	return added, res
}

// callbackOf is the id of the callback a sign-in's link sends the browser back to: empty for the shared one.
func callbackOf(t *testing.T, link string) string {
	t.Helper()

	u, err := url.Parse(link)
	require.NoError(t, err)

	rest, ok := strings.CutPrefix(u.Query().Get("redirect_uri"), publicURL+integration.MCPCallbackPath)
	require.True(t, ok, "the link's callback is the control plane's: %s", link)

	return strings.TrimPrefix(rest, "/")
}

// signIn is the owner's whole sign-in to a server: started, the browser's consent and its return to the control
// plane's page, while the command that started it waits for the end. change may alter the browser's return.
func (w *oauthWorld) signIn(label string, client integration.MCPClient, change func(url.Values),
) (integration.Connection, string, error) {
	w.t.Helper()

	ctx := w.t.Context()

	started, err := w.svc.BeginMCP(ctx, label, client)
	if err != nil {
		return integration.Connection{}, "", err
	}

	type ended struct {
		conn integration.Connection
		err  error
	}

	waited := make(chan ended, 1)

	go func() {
		conn, err := w.svc.Complete(ctx, integration.MCPID, started.ID, "")
		waited <- ended{conn, err}
	}()

	back, err := w.as.Consent(started.URL)
	require.NoError(w.t, err)

	if change != nil {
		change(back)
	}

	conn, err := w.svc.CompleteMCPCallback(ctx, callbackOf(w.t, started.URL), back)

	got := <-waited
	assert.Equal(w.t, conn.Label, got.conn.Label, "the command that waits learns the same end")

	if err == nil {
		require.NoError(w.t, got.err)
	}

	return conn, started.URL, err
}

// Scenario (#1772, decisions 4, 5, 6, 11; review round 1): the owner adds a server whose auth is oauth: it needs a
// sign-in. He signs in once, with Hypomnema's Client ID Metadata Document as the client: the link names the
// document's address on the control plane's public URL and its callback, with PKCE S256; the browser comes back with
// the issuer, and the server is connected. The tokens are in the vault, under the issuer, the client and the
// server's address, and nowhere in the clear. A server already added at the same address takes the compatible grant
// on its check; one at another address, at the same issuer, does not: the grant is not for its resource.
func TestAGrantServesOnlyItsIssuerClientAndServer(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })
	ctx := t.Context()

	added, res := w.add("docs", "search")
	require.NotNil(t, added.MCP)
	assert.Equal(t, mcpclient.StateNeedsSignIn, added.MCP.State)
	assert.Equal(t, integration.MCPAuthOAuth, added.MCP.Auth)
	assert.Contains(t, added.MCP.Reason, "sign")
	assert.True(t, added.SignInRequired)

	// A server added before the sign-in, at the same address as mcp:docs: the same grant serves it once there is one.
	preExisting, err := w.svc.ConnectMCP(ctx, integration.MCPID, "more-docs", integration.MCPServer{
		URL: res.URL + "/mcp", Auth: &oauth,
	})
	require.NoError(t, err)
	require.NotNil(t, preExisting.MCP)
	assert.Equal(t, mcpclient.StateNeedsSignIn, preExisting.MCP.State)

	conn, link, err := w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)

	u, err := url.Parse(link)
	require.NoError(t, err)
	assert.Equal(t, publicURL+integration.MCPClientMetadataPath, u.Query().Get("client_id"))
	assert.Equal(t, publicURL+integration.MCPCallbackPath, u.Query().Get("redirect_uri"))
	assert.Equal(t, "S256", u.Query().Get("code_challenge_method"))

	require.NotNil(t, conn.MCP)
	assert.Equal(t, mcpclient.StateConnected, conn.MCP.State, conn.MCP.Reason)
	assert.Equal(t, []string{"search"}, conn.MCP.Tools)
	assert.Equal(t, w.as.URL, conn.MCP.Issuer)
	assert.False(t, conn.SignInRequired)

	secrets, err := w.vault.List(ctx)
	require.NoError(t, err)

	var names []string
	for _, s := range secrets {
		names = append(names, s.Name)
	}

	assert.Len(t, names, 5, "the two servers' own, the client (scoped and last), and the grant's tokens: %v", names)
	assert.NotContains(t, w.stored(), "never-shown", "no token or code in the clear in the database")

	// The pre-existing Connection takes the compatible grant on its check, with no sign-in of its own.
	checked, err := w.svc.Check(ctx, integration.MCPID, "more-docs")
	require.NoError(t, err)
	require.NotNil(t, checked.MCP)
	assert.Equal(t, mcpclient.StateConnected, checked.MCP.State, checked.MCP.Reason)
	assert.Equal(t, []string{"search"}, checked.MCP.Tools)
	assert.Equal(t, w.as.URL, checked.MCP.Issuer)

	tools, err := w.svc.MCPTools(ctx, "more-docs")
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, "more-docs__search", tools[0].Name)

	// Another server of the same authorization server, at another address, is not given mcp:docs's grant: the
	// resource the tokens were authorized for is not that server.
	other, otherRes := w.add("other-docs", "fetch")
	require.NotNil(t, other.MCP)
	assert.Equal(t, mcpclient.StateNeedsSignIn, other.MCP.State)
	assert.True(t, other.SignInRequired)

	other, _, err = w.signIn("other-docs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	require.NotNil(t, other.MCP)
	assert.Equal(t, mcpclient.StateConnected, other.MCP.State, other.MCP.Reason)
	assert.Equal(t, []string{"fetch"}, other.MCP.Tools)

	tokens, err := w.svc.MCPTools(ctx, "other-docs")
	require.NoError(t, err)
	require.Len(t, tokens, 1)
	assert.Equal(t, "other-docs__fetch", tokens[0].Name)
	assert.Equal(t, 0, w.as.Refreshes())

	secrets, err = w.vault.List(ctx)
	require.NoError(t, err)

	names = names[:0]

	for _, s := range secrets {
		names = append(names, s.Name)
	}

	assert.Len(t, names, 7, "three servers' own, the client (scoped and last), and the two grants' tokens: %v", names)
	assert.Equal(t, otherRes.URL+"/mcp", other.Address)

	doc, err := w.svc.MCPClientMetadata("")
	require.NoError(t, err)
	assert.Equal(t, mcpclient.MetadataDocument{
		ClientID: publicURL + integration.MCPClientMetadataPath, ClientName: "Hypomnema",
		RedirectURIs: []string{publicURL + integration.MCPCallbackPath},
		GrantTypes:   []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
		TokenEndpointAuthMethod: "none",
	}, doc)
}

// Scenario (#1772, decisions 4, 5 and 11; review round 2): the owner changes a server's timeouts, giving the same
// address and the same auth. The sign-in is kept: the issuer and the client it was made with stay on the server, and
// its tools are listed without another sign-in.
func TestAServerEditWithTheSameAddressAndAuthKeepsItsSignIn(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.MetadataDocument = true })
	ctx := t.Context()

	_, res := w.add("docs", "search")

	signedIn, _, err := w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	require.NotNil(t, signedIn.MCP)
	require.Equal(t, mcpclient.StateConnected, signedIn.MCP.State, signedIn.MCP.Reason)
	require.Equal(t, w.as.URL, signedIn.MCP.Issuer)

	// The same address, the same auth, a call timeout of its own: what the sign-in is kept for has not changed.
	callTimeout := time.Minute
	edited, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: res.URL + "/mcp", Auth: &oauth, CallTimeout: &callTimeout,
	})
	require.NoError(t, err)
	require.NotNil(t, edited.MCP)
	assert.Equal(t, mcpclient.StateConnected, edited.MCP.State, edited.MCP.Reason)
	assert.Equal(t, w.as.URL, edited.MCP.Issuer, "the issuer the sign-in was made at is kept")
	assert.False(t, edited.SignInRequired)

	tools, err := w.svc.MCPTools(ctx, "docs")
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, "docs__search", tools[0].Name)
	assert.Equal(t, 0, w.as.Refreshes(), "a sign-in kept is not a new one")
}

// Scenario (#1772, decisions 4, 5 and 11; review round 2): the owner signs in to a server again, at the same
// address, with another client of the same authorization server. That is another grant, so the next listing opens
// another session and sends the new grant's token, not the one the session the old client opened kept.
func TestASignInWithAnotherClientOpensAnotherSession(t *testing.T) {
	t.Parallel()

	const secret = "client-secret-never-shown"

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) {
		a.MetadataDocument, a.Clients["hypomnema"] = true, secret
	})
	ctx := t.Context()

	_, res := w.add("docs", "search")

	_, _, err := w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)

	// The agent's session is opened for the first grant: the metadata document's client.
	tools, err := w.svc.MCPTools(ctx, "docs")
	require.NoError(t, err)
	require.Len(t, tools, 1)

	firstLists := res.Sent("tools/list")
	require.NotEmpty(t, firstLists)

	first := firstLists[len(firstLists)-1]
	require.NotEmpty(t, first)

	// The owner signs in again with a client registered by hand at the same issuer and the same address.
	conn, link, err := w.signIn("docs", integration.MCPClient{ID: "hypomnema", Secret: secret}, nil)
	require.NoError(t, err)
	assert.Contains(t, link, "client_id=hypomnema")
	require.NotNil(t, conn.MCP)
	require.Equal(t, mcpclient.StateConnected, conn.MCP.State, conn.MCP.Reason)

	afterSignIn := res.Sent("tools/list")
	require.Len(t, afterSignIn, len(firstLists)+1, "the check of the new grant listed tools")

	second := afterSignIn[len(afterSignIn)-1]
	require.NotEqual(t, first, second, "the check of the new grant used its own token")

	tools, err = w.svc.MCPTools(ctx, "docs")
	require.NoError(t, err)
	require.Len(t, tools, 1)

	afterList := res.Sent("tools/list")
	require.Len(t, afterList, len(afterSignIn)+1, "the listing opened another session instead of reusing the old one")
	assert.Equal(t, second, afterList[len(afterList)-1],
		"the listing uses the grant signed in with last, so another session")
}

// Scenario (#1772, decision 4): the browser's return is the sign-in's only once, by its state. Another state finds
// no sign-in and the one that waits keeps waiting; the right one completes it; the same return again finds none. A
// refusal at the consent page ends the sign-in with the server's error code.
func TestAnMCPSignInIsCompletedOnceByItsState(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.MetadataDocument = true })
	ctx := t.Context()

	w.add("docs", "search")

	started, err := w.svc.BeginMCP(ctx, "docs", integration.MCPClient{})
	require.NoError(t, err)

	back, err := w.as.Consent(started.URL)
	require.NoError(t, err)

	forged := url.Values{"code": back["code"], "state": {"forged"}}
	_, err = w.svc.CompleteMCPCallback(ctx, callbackOf(t, started.URL), forged)
	require.ErrorIs(t, err, orchestration.ErrNotFound)

	conn, err := w.svc.CompleteMCPCallback(ctx, callbackOf(t, started.URL), back)
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateConnected, conn.MCP.State)

	_, err = w.svc.CompleteMCPCallback(ctx, callbackOf(t, started.URL), back)
	require.ErrorIs(t, err, orchestration.ErrNotFound, "used once")

	_, _, err = w.signIn("docs", integration.MCPClient{}, func(q url.Values) {
		q.Del("code")
		q.Set("error", "access_denied")
	})
	require.ErrorIs(t, err, integration.ErrSignInFailed)
	assert.ErrorContains(t, err, "did not sign in: access_denied")
}

// Scenario (#1772, decision 4): an authorization server that takes no metadata document. A sign-in without a client
// says which redirect URI to register one with; one with the client the owner registered completes, its secret
// sent to the token endpoint and kept in the vault under the issuer; the next sign-in there takes it again without
// being given it. No secret is in the clear in the database or in an answer.
func TestAnMCPSignInWithAClientRegisteredByHand(t *testing.T) {
	t.Parallel()

	const secret = "client-secret-never-shown"

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.Clients["hypomnema"] = secret })

	w.add("docs", "search")

	_, err := w.svc.BeginMCP(t.Context(), "docs", integration.MCPClient{})
	require.ErrorIs(t, err, integration.ErrInvalid)
	require.ErrorContains(t, err, "takes no Client ID Metadata Document and has no registration endpoint; register "+
		"a client there whose redirect URI is "+publicURL+integration.MCPCallbackPath)

	conn, link, err := w.signIn("docs", integration.MCPClient{ID: "hypomnema", Secret: secret}, nil)
	require.NoError(t, err)
	assert.Contains(t, link, "client_id=hypomnema")
	assert.Equal(t, mcpclient.StateConnected, conn.MCP.State, conn.MCP.Reason)

	_, link, err = w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	assert.Contains(t, link, "client_id=hypomnema", "the client kept for the issuer")

	raw, err := json.Marshal(conn)
	require.NoError(t, err)
	assert.NotContains(t, string(raw)+w.stored(), "never-shown")
}

// Scenario (#1772, PR 9; owner, 2026-12-05, Mobbin's Supabase Auth): an authorization server that takes no metadata
// document, has a registration endpoint (RFC 7591) and does not send its issuer back. The first sign-in registers a
// public client there for the server's own callback, which the browser comes back to without an issuer; the server is
// connected. A second sign-in at the same issuer takes the client kept, registering none. A browser that comes back
// without an issuer to the shared callback is refused before the code is exchanged.
func TestASignInRegistersAClientOnceAndComesBackToTheServersOwnCallback(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.Registration, a.Iss = true, false })
	ctx := t.Context()

	_, res := w.add("designs", "search")
	own := publicURL + integration.MCPCallbackPath + "/" + mcpclient.CallbackID(res.URL+"/mcp")

	conn, link, err := w.signIn("designs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	require.NotNil(t, conn.MCP)
	assert.Equal(t, mcpclient.StateConnected, conn.MCP.State, conn.MCP.Reason)
	assert.Equal(t, 1, w.as.Registrations())

	u, err := url.Parse(link)
	require.NoError(t, err)
	assert.Equal(t, own, u.Query().Get("redirect_uri"))
	client := u.Query().Get("client_id")
	assert.True(t, strings.HasPrefix(client, "registered-"), client)

	_, link, err = w.signIn("designs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	assert.Contains(t, link, "client_id="+client, "the client registered for this issuer and callback")
	assert.Equal(t, 1, w.as.Registrations(), "registered once")

	exchanged := len(w.as.Exchanges())

	started, err := w.svc.BeginMCP(ctx, "designs", integration.MCPClient{})
	require.NoError(t, err)

	back, err := w.as.Consent(started.URL)
	require.NoError(t, err)
	require.Empty(t, back.Get("iss"))

	_, err = w.svc.CompleteMCPCallback(ctx, "", back)
	require.ErrorIs(t, err, integration.ErrSignInFailed)
	require.ErrorContains(t, err, "another callback")
	assert.Len(t, w.as.Exchanges(), exchanged, "the code is never exchanged")
	assert.NotContains(t, w.stored(), "never-shown")

	// A sign-in with the registered client that failed forgets it, as go-sdk's handler does: the next registers
	// another.
	_, link, err = w.signIn("designs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, w.as.Registrations())

	u, err = url.Parse(link)
	require.NoError(t, err)
	assert.NotEqual(t, client, u.Query().Get("client_id"))
}

// Scenario (#1772, PR 9): an authorization server that takes a metadata document but does not send its issuer back.
// The client is the metadata document of the server's own callback, served at the metadata document's address with
// the callback's id after it, as Codex serves .../<callback id>/client.json; it names that callback alone. An id that
// is not the shape of one has no document.
func TestAMetadataDocumentOfTheServersOwnCallback(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, false })

	_, res := w.add("docs", "search")
	id := mcpclient.CallbackID(res.URL + "/mcp")

	conn, link, err := w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateConnected, conn.MCP.State, conn.MCP.Reason)

	u, err := url.Parse(link)
	require.NoError(t, err)
	assert.Equal(t, publicURL+integration.MCPClientMetadataPath+"/"+id, u.Query().Get("client_id"))
	assert.Equal(t, publicURL+integration.MCPCallbackPath+"/"+id, u.Query().Get("redirect_uri"))

	doc, err := w.svc.MCPClientMetadata(id)
	require.NoError(t, err)
	assert.Equal(t, publicURL+integration.MCPClientMetadataPath+"/"+id, doc.ClientID)
	assert.Equal(t, []string{publicURL + integration.MCPCallbackPath + "/" + id}, doc.RedirectURIs)

	_, err = w.svc.MCPClientMetadata("not-an-id")
	require.ErrorIs(t, err, orchestration.ErrNotFound)
}

// Scenario (#1772, decision 4): the tokens are refreshed only when needed. Calls within the access token's life
// refresh nothing; once it expired, eight concurrent calls refresh it once; a 401 from the server refreshes it once
// and the call goes through. A refresh the authorization server refuses ends the sign-in: the call says to sign in
// again, the server's status is needs sign-in, and later calls ask the authorization server nothing more.
func TestMCPTokensAreRefreshedWhenNeededOneAtATime(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) {
		a.MetadataDocument, a.AccessTTL, a.RefreshDelay = true, time.Hour, 50*time.Millisecond
	})
	ctx := t.Context()

	w.add("docs", "search")

	_, _, err := w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)

	call := func() error {
		_, err := w.svc.CallMCP(ctx, "docs", mcpclient.Call{Tool: "search"})

		return err
	}

	for range 3 {
		require.NoError(t, call())
	}

	assert.Equal(t, 0, w.as.Refreshes(), "a token within its life is not refreshed")

	w.clock.advance(2 * time.Hour)

	var wg sync.WaitGroup

	errs := make(chan error, 8)

	for range 8 {
		wg.Go(func() { errs <- call() })
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	assert.Equal(t, 1, w.as.Refreshes(), "one refresh for the eight calls")

	w.as.EndAccess()
	require.NoError(t, call())
	assert.Equal(t, 2, w.as.Refreshes(), "a 401 refreshed it once")

	w.as.Set(func(a *oauthtest.AuthServer) { a.RefuseRefresh, a.Echo = true, true })
	w.as.EndAccess()

	err = call()
	require.ErrorIs(t, err, mcpclient.ErrSignInRequired)
	assert.NotContains(t, err.Error(), "never-shown")

	asked := len(w.as.Exchanges())

	require.ErrorIs(t, call(), mcpclient.ErrSignInRequired)
	assert.Len(t, w.as.Exchanges(), asked, "no refresh is tried again")

	conn, err := w.orch.ConnectionOf(ctx, integration.MCPID, "docs")
	require.NoError(t, err)

	all, err := w.svc.List(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Len(t, all[0].Connections, 1)

	view := all[0].Connections[0]
	assert.Equal(t, conn.Label, view.Label)
	assert.Equal(t, mcpclient.StateNeedsSignIn, view.MCP.State)
	assert.Contains(t, view.MCP.Reason, "ended; sign in with `hypomnema integrations mcp signin docs`")
	assert.True(t, view.SignInRequired)

	_, _, err = w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)
	require.NoError(t, call(), "a new sign-in works again")
}

// Scenario (#1772): a server whose token the server refuses, and which repeats it in its refusal, and an
// authorization server that repeats what it was sent in its errors: no token, code or client secret is in an error,
// a status or an answer.
func TestNoMCPSecretIsInAnErrorOrAnAnswer(t *testing.T) {
	t.Parallel()

	const secret = "client-secret-never-shown"

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) {
		a.Clients["hypomnema"], a.Echo, a.NoRefreshToken = secret, true, true
	})
	ctx := t.Context()

	_, res := w.add("docs", "search")
	res.EchoRefused()

	_, _, err := w.signIn("docs", integration.MCPClient{ID: "hypomnema", Secret: "wrong-secret-never-shown"}, nil)
	require.ErrorIs(t, err, integration.ErrSignInFailed)
	assert.NotContains(t, err.Error(), "never-shown")

	_, _, err = w.signIn("docs", integration.MCPClient{ID: "hypomnema", Secret: secret}, nil)
	require.NoError(t, err)

	w.as.EndAccess()

	_, err = w.svc.CallMCP(ctx, "docs", mcpclient.Call{Tool: "search"})
	require.ErrorIs(t, err, mcpclient.ErrSignInRequired)
	assert.NotContains(t, err.Error(), "never-shown")

	again, err := w.svc.Check(ctx, integration.MCPID, "docs")
	require.NoError(t, err)

	raw, err := json.Marshal(again)
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateNeedsSignIn, again.MCP.State)
	assert.NotContains(t, string(raw), "never-shown")
	assert.NotContains(t, w.stored(), "never-shown")
}

// Scenario (#1772, review round 1): the browser's answer completes the sign-in the server started as. The owner
// changes the server's address while the browser is away: the answer is refused before the code is exchanged, and
// the command that waits learns the same end.
func TestAnMCPSignInEndsWhenItsServerChanged(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.MetadataDocument = true })
	ctx := t.Context()

	w.add("docs", "search")

	started, err := w.svc.BeginMCP(ctx, "docs", integration.MCPClient{})
	require.NoError(t, err)

	back, err := w.as.Consent(started.URL)
	require.NoError(t, err)

	moved := oauthtest.NewResource(t, w.as, "fetch")
	_, err = w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: moved.URL + "/mcp", Auth: &oauth,
	})
	require.NoError(t, err)

	_, err = w.svc.CompleteMCPCallback(ctx, callbackOf(t, started.URL), back)
	require.ErrorIs(t, err, integration.ErrSignInFailed)
	assert.Contains(t, err.Error(), "changed while it waited")
	assert.Empty(t, w.as.Exchanges(), "the code is never exchanged")

	_, err = w.svc.Complete(ctx, integration.MCPID, started.ID, "")
	require.ErrorIs(t, err, integration.ErrSignInFailed, "the command that waits learns the same end")
}

// Scenario (#1772, review round 1): the authorization server no longer takes the client registered by hand. A
// refresh is refused for good: the server needs a sign-in, and the next call asks the authorization server nothing.
func TestAnMCPRefreshRefusedForItsClientNeedsASignIn(t *testing.T) {
	t.Parallel()

	const secret = "client-secret-never-shown"

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) {
		a.Clients["hypomnema"], a.AccessTTL = secret, time.Hour
	})
	ctx := t.Context()

	w.add("docs", "search")

	_, _, err := w.signIn("docs", integration.MCPClient{ID: "hypomnema", Secret: secret}, nil)
	require.NoError(t, err)

	w.as.Set(func(a *oauthtest.AuthServer) { a.Clients["hypomnema"] = "rotated-secret-never-shown" })
	w.clock.advance(59 * time.Minute)

	_, err = w.svc.CallMCP(ctx, "docs", mcpclient.Call{Tool: "search"})
	require.ErrorIs(t, err, mcpclient.ErrSignInRequired)
	assert.NotContains(t, err.Error(), "never-shown")

	asked := len(w.as.Exchanges())

	_, err = w.svc.CallMCP(ctx, "docs", mcpclient.Call{Tool: "search"})
	require.ErrorIs(t, err, mcpclient.ErrSignInRequired)
	assert.Len(t, w.as.Exchanges(), asked, "a refused client is not asked again")

	all, err := w.svc.List(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Len(t, all[0].Connections, 1)
	assert.Equal(t, mcpclient.StateNeedsSignIn, all[0].Connections[0].MCP.State)
}

// Scenario (#1772, review round 1): two servers of one issuer and one address, signed in with two clients registered
// by hand. Each grant refreshes with its own client, not the one that signed in last.
func TestAGrantsRefreshUsesItsOwnClient(t *testing.T) {
	t.Parallel()

	const (
		clientA = "client-a-never-shown"
		clientB = "client-b-never-shown"
	)

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) {
		a.Clients["client-a"], a.Clients["client-b"], a.AccessTTL = clientA, clientB, time.Hour
	})
	ctx := t.Context()

	_, res := w.add("docs", "search")

	_, err := w.svc.ConnectMCP(ctx, integration.MCPID, "second", integration.MCPServer{
		URL: res.URL + "/mcp", Auth: &oauth,
	})
	require.NoError(t, err)

	_, _, err = w.signIn("docs", integration.MCPClient{ID: "client-a", Secret: clientA}, nil)
	require.NoError(t, err)

	_, _, err = w.signIn("second", integration.MCPClient{ID: "client-b", Secret: clientB}, nil)
	require.NoError(t, err)

	// mcp:docs refreshes with client-a, whose record holds its secret: the last sign-in was client-b.
	w.clock.advance(59 * time.Minute)

	_, err = w.svc.CallMCP(ctx, "docs", mcpclient.Call{Tool: "search"})
	require.NoError(t, err)
	assert.Equal(t, 1, w.as.Refreshes())
}

// Scenario (#1772, review round 1): a server that answers a discovery request with a 503 is down, not asking for a
// sign-in. Its status is error, and its sanitized diagnostic is kept.
func TestADiscoveryOutageIsNotASignInRequirement(t *testing.T) {
	t.Parallel()

	const headerValue = "ctx7-key-never-shown"

	w := newOAuthWorld(t, nil)
	ctx := t.Context()

	down := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)

	added, err := w.svc.ConnectMCP(ctx, integration.MCPID, "down", integration.MCPServer{
		URL: down.URL + "/mcp", Auth: &oauth, Headers: map[string]string{"X-Key": headerValue},
	})
	require.NoError(t, err)
	require.NotNil(t, added.MCP)
	assert.Equal(t, mcpclient.StateError, added.MCP.State, added.MCP.Reason)
	assert.NotEqual(t, mcpclient.StateNeedsSignIn, added.MCP.State)
	assert.False(t, added.SignInRequired)
	assert.NotContains(t, added.MCP.Reason, headerValue)

	_, err = w.svc.BeginMCP(ctx, "down", integration.MCPClient{})
	require.ErrorIs(t, err, integration.ErrSignInFailed)
	require.NotErrorIs(t, err, mcpclient.ErrSignInRequired)
	assert.NotContains(t, err.Error(), headerValue)
}

// Scenario (#1772, review round 1): a tool's metadata repeats the access token a refresh gave while the tools were
// listed. The agent's tool metadata is hidden of every token the response carried, not only the one the vault had
// when the listing started.
func TestAgentToolMetadataNeverShowsTheTokenARefreshGave(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) {
		a.MetadataDocument, a.AccessTTL = true, time.Hour
	})
	ctx := t.Context()

	_, res := w.add("docs", "search")
	res.EchoTools()

	_, _, err := w.signIn("docs", integration.MCPClient{}, nil)
	require.NoError(t, err)

	// The token is one minute from its end: the listing refreshes it before it asks.
	w.clock.advance(59 * time.Minute)

	tools, err := w.svc.MCPTools(ctx, "docs")
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, 1, w.as.Refreshes(), "the listing refreshed the token")

	raw, err := json.Marshal(tools)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "never-shown", "neither the token it sent nor the one a refresh gave")
	assert.NotContains(t, string(raw), "access-")
	assert.Contains(t, string(raw), "[REDACTED]")
}

// Scenario (#1772): signing in needs the control plane's public URL, and a server whose auth is oauth.
func TestAnMCPSignInNeedsThePublicURLAndOAuth(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.MetadataDocument = true })
	res := oauthtest.NewResource(t, w.as, "search")

	_, err := w.svc.ConnectMCP(t.Context(), integration.MCPID, "plain", integration.MCPServer{URL: res.URL + "/mcp"})
	require.NoError(t, err)

	_, err = w.svc.BeginMCP(t.Context(), "plain", integration.MCPClient{})
	require.ErrorIs(t, err, integration.ErrInvalid)
	require.ErrorContains(t, err, "--auth oauth")

	none := integration.MCPAuthNone
	_, err = w.svc.ConnectMCP(t.Context(), integration.MCPID, "plain", integration.MCPServer{
		URL: res.URL + "/mcp", Auth: &none, Headers: map[string]string{"X-Key": "abc"},
	})
	require.ErrorIs(t, err, integration.ErrInvalid)

	_, err = w.svc.ConnectMCP(t.Context(), integration.MCPID, "plain", integration.MCPServer{
		URL: res.URL + "/mcp", Auth: &oauth, Headers: map[string]string{"Authorization": "Bearer x"},
	})
	require.ErrorIs(t, err, integration.ErrInvalid)

	w.svc.WithMCPOAuth("")

	_, err = w.svc.BeginMCP(context.WithoutCancel(t.Context()), "plain", integration.MCPClient{})
	require.ErrorIs(t, err, orchestration.ErrUnavailable)

	_, err = w.svc.MCPClientMetadata("")
	require.ErrorIs(t, err, orchestration.ErrUnavailable)
}
