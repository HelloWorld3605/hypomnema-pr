package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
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

	conn, err := w.svc.CompleteMCPCallback(ctx, back)

	got := <-waited
	assert.Equal(w.t, conn.Label, got.conn.Label, "the command that waits learns the same end")

	if err == nil {
		require.NoError(w.t, got.err)
	}

	return conn, started.URL, err
}

// Scenario (#1772, decisions 4, 5, 6, 11): the owner adds a server whose auth is oauth: it needs a sign-in. He signs
// in once, with Hypomnema's Client ID Metadata Document as the client: the link names the document's address on
// the control plane's public URL and its callback, with PKCE S256; the browser comes back with the issuer, and the
// server is connected, with its issuer. The tokens are in the vault, under the issuer, and nowhere in the clear. A
// second server of the same authorization server is connected as it is added, with no sign-in of its own.
func TestTheOwnerSignsInOnceForEveryMCPServerOfAnIssuer(t *testing.T) {
	t.Parallel()

	w := newOAuthWorld(t, func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })
	ctx := t.Context()

	added, _ := w.add("docs", "search")
	require.NotNil(t, added.MCP)
	assert.Equal(t, mcpclient.StateNeedsSignIn, added.MCP.State)
	assert.Equal(t, integration.MCPAuthOAuth, added.MCP.Auth)
	assert.Contains(t, added.MCP.Reason, "sign")
	assert.True(t, added.SignInRequired)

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

	assert.Len(t, names, 3, "the server's own, and the issuer's tokens and client: %v", names)
	assert.NotContains(t, w.stored(), "never-shown", "no token or code in the clear in the database")

	other, _ := w.add("more-docs", "fetch")
	require.NotNil(t, other.MCP)
	assert.Equal(t, mcpclient.StateConnected, other.MCP.State, other.MCP.Reason)
	assert.Equal(t, []string{"fetch"}, other.MCP.Tools)
	assert.Equal(t, w.as.URL, other.MCP.Issuer)
	assert.Equal(t, 0, w.as.Refreshes())

	tools, err := w.svc.MCPTools(ctx, "more-docs")
	require.NoError(t, err)
	require.Len(t, tools, 1)
	assert.Equal(t, "more-docs__fetch", tools[0].Name)

	doc, err := w.svc.MCPClientMetadata()
	require.NoError(t, err)
	assert.Equal(t, mcpclient.MetadataDocument{
		ClientID: publicURL + integration.MCPClientMetadataPath, ClientName: "Hypomnema",
		RedirectURIs: []string{publicURL + integration.MCPCallbackPath},
		GrantTypes:   []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
		TokenEndpointAuthMethod: "none",
	}, doc)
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
	_, err = w.svc.CompleteMCPCallback(ctx, forged)
	require.ErrorIs(t, err, orchestration.ErrNotFound)

	conn, err := w.svc.CompleteMCPCallback(ctx, back)
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateConnected, conn.MCP.State)

	_, err = w.svc.CompleteMCPCallback(ctx, back)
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
	require.ErrorContains(t, err, "takes no Client ID Metadata Document; register a client there whose redirect URI "+
		"is "+publicURL+integration.MCPCallbackPath)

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

	_, err = w.svc.MCPClientMetadata()
	require.ErrorIs(t, err, orchestration.ErrUnavailable)
}
