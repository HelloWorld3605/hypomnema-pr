package clientapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"testing"

	"github.com/coder/safedial"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient/oauthtest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario (#1772, decision 4): Hypomnema's Client ID Metadata Document is served to anyone, as authorization servers
// fetch it; only the owner starts a sign-in to an MCP server, and only the owner's session or token opens the page
// the browser comes back to: a coordinator's token and a Bot's are refused at both, and the sign-in still completes
// for the owner. No answer holds a token or a code.
func TestOnlyTheOwnerSignsInToAnMCPServer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	as := oauthtest.NewAuthServer(t)
	as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, true })
	res := oauthtest.NewResource(t, as, "search")

	base, ok := as.Client().Transport.(*http.Transport)
	require.True(t, ok)

	svc := integration.New(w.svc, w.secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32")))).
		WithMCPOAuth("https://hypomnema.example")
	t.Cleanup(svc.CloseMCP)
	w.srv.WithIntegrations(svc)

	owner, _ := w.token("owner", bearertoken.Owner)
	coordinator, _ := w.token("coordinator", bearertoken.Coordinator)

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	botSecret, err := w.svc.AddBotToken(ctx, "coordinator", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	bot := w.client(botSecret)

	resp, err := http.Get(w.url + integration.MCPClientMetadataPath) //nolint:noctx // test
	require.NoError(t, err)

	defer resp.Body.Close() //nolint:errcheck // test

	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))

	var doc map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&doc))
	assert.Equal(t, "https://hypomnema.example"+integration.MCPClientMetadataPath, doc["client_id"])
	assert.Equal(t, []any{"https://hypomnema.example" + integration.MCPCallbackPath}, doc["redirect_uris"])
	assert.Equal(t, "none", doc["token_endpoint_auth_method"])

	oauth := openapi.NewAccountConnectionAuthOauth
	address := res.URL + "/mcp"

	added, err := owner.PutIntegrationConnectionWithResponse(ctx, integration.MCPID, "docs",
		openapi.NewAccountConnection{Address: &address, Auth: &oauth})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, added.StatusCode(), string(added.Body))
	assert.Equal(t, openapi.McpServerStatusAuthOauth, added.JSON200.Mcp.Auth)
	assert.Equal(t, openapi.McpServerStatusStateNeedsSignIn, added.JSON200.Mcp.State)

	for name, c := range map[string]*openapi.ClientWithResponses{"coordinator": coordinator, "bot": bot} {
		refused, err := c.BeginIntegrationSignInWithResponse(ctx, integration.MCPID, openapi.NewSignIn{Label: "docs"})
		require.NoError(t, err)
		assert.Equal(t, http.StatusForbidden, refused.StatusCode(), name)
	}

	begun, err := owner.BeginIntegrationSignInWithResponse(ctx, integration.MCPID, openapi.NewSignIn{Label: "docs"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, begun.StatusCode(), string(begun.Body))

	back, err := as.Consent(begun.JSON200.Url)
	require.NoError(t, err)

	callback := w.url + integration.MCPCallbackPath + "?" + back.Encode()

	page := func(secret string) (int, string) {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, callback, nil)
		require.NoError(t, err)

		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)

		defer resp.Body.Close() //nolint:errcheck // test

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))

		return resp.StatusCode, string(body)
	}

	status, body := page("")
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Contains(t, body, "Sign in to Hypomnema in this browser first")

	status, _ = page(botSecret)
	assert.Equal(t, http.StatusForbidden, status)

	_, ownerSecret, err := w.svc.AddToken(ctx, "owner-browser", bearertoken.Owner)
	require.NoError(t, err)

	status, body = page(ownerSecret)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "mcp:docs</code> is\nconnected")
	assert.NotContains(t, body, "never-shown")

	done, err := owner.CompleteIntegrationSignInWithResponse(ctx, integration.MCPID, begun.JSON200.Id,
		openapi.SignInCallback{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, done.StatusCode(), string(done.Body))
	assert.Equal(t, openapi.McpServerStatusStateConnected, done.JSON200.Mcp.State)
	assert.Equal(t, as.URL, *done.JSON200.Mcp.Issuer)
	assert.NotContains(t, string(done.Body), "never-shown")

	status, body = page(ownerSecret)
	assert.Equal(t, http.StatusBadRequest, status, "the same return again finds no sign-in")
	assert.Contains(t, body, "no sign-in waits for this answer")
}

// Scenario (#1772, PR 9): an authorization server that does not send its issuer back. The metadata document of a
// server's own callback is served at the shared one's address with the callback's id after it; an id that is not one
// has none. The browser comes back to the server's own callback page, where the owner's session completes the
// sign-in without an issuer.
func TestAServerThatSendsNoIssuerComesBackToItsOwnCallbackPage(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	as := oauthtest.NewAuthServer(t)
	as.Set(func(a *oauthtest.AuthServer) { a.MetadataDocument, a.Iss = true, false })
	res := oauthtest.NewResource(t, as, "search")

	base, ok := as.Client().Transport.(*http.Transport)
	require.True(t, ok)

	svc := integration.New(w.svc, w.secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32")))).
		WithMCPOAuth("https://hypomnema.example")
	t.Cleanup(svc.CloseMCP)
	w.srv.WithIntegrations(svc)

	owner, _ := w.token("owner", bearertoken.Owner)
	_, ownerSecret, err := w.svc.AddToken(ctx, "owner-browser", bearertoken.Owner)
	require.NoError(t, err)

	id := mcpclient.CallbackID(res.URL + "/mcp")

	get := func(path, secret string) (int, string) {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+path, nil)
		require.NoError(t, err)

		if secret != "" {
			req.Header.Set("Authorization", "Bearer "+secret)
		}

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)

		defer resp.Body.Close() //nolint:errcheck // test

		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		return resp.StatusCode, string(body)
	}

	status, body := get(integration.MCPClientMetadataPath+"/"+id, "")
	require.Equal(t, http.StatusOK, status, body)

	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &doc))
	assert.Equal(t, "https://hypomnema.example"+integration.MCPClientMetadataPath+"/"+id, doc["client_id"])
	assert.Equal(t, []any{"https://hypomnema.example" + integration.MCPCallbackPath + "/" + id}, doc["redirect_uris"])

	status, _ = get(integration.MCPClientMetadataPath+"/not-an-id", "")
	assert.Equal(t, http.StatusNotFound, status)

	oauth := openapi.NewAccountConnectionAuthOauth
	address := res.URL + "/mcp"

	added, err := owner.PutIntegrationConnectionWithResponse(ctx, integration.MCPID, "docs",
		openapi.NewAccountConnection{Address: &address, Auth: &oauth})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, added.StatusCode(), string(added.Body))

	begun, err := owner.BeginIntegrationSignInWithResponse(ctx, integration.MCPID, openapi.NewSignIn{Label: "docs"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, begun.StatusCode(), string(begun.Body))

	back, err := as.Consent(begun.JSON200.Url)
	require.NoError(t, err)
	require.Empty(t, back.Get("iss"))

	status, body = get(integration.MCPCallbackPath+"/"+id+"?"+back.Encode(), ownerSecret)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "mcp:docs</code> is\nconnected")
}
