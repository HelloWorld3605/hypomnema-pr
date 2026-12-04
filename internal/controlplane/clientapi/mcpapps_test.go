package clientapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// fakeMCPApps stands for the agent API that runs an app's tool calls: it answers refresh, says no to deploy as the
// owner's never would, and has no other tool for the app.
type fakeMCPApps struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeMCPApps) CallMCPApp(_ context.Context, app orchestration.MCPApp, name string, arguments json.RawMessage,
) (json.RawMessage, string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, fmt.Sprintf("%s %s %s", app.ID, name, string(arguments)))
	f.mu.Unlock()

	switch name {
	case "refresh":
		return json.RawMessage(`{"content":[{"type":"text","text":"refreshed"}]}`), "", nil
	case "deploy":
		return nil, "Refused: the owner set deploy to never.", nil
	default:
		return nil, "", fmt.Errorf("%w: no tool %s for this app", orchestration.ErrNotFound, name)
	}
}

// keptApp is an app a Bot's pi had shown in a chat of its.
func (w *world) keptApp(chat orchestration.Chat) orchestration.MCPApp {
	w.t.Helper()

	border := true
	app, err := w.svc.KeepMCPApp(w.t.Context(), orchestration.NewMCPApp{
		ChatID: chat.ID, Bot: chat.Bot, Label: "docs", Tool: "chart", Title: "Downloads chart",
		ResourceURI: "ui://docs/chart", HTML: "<!doctype html><p>chart</p>",
		CSP:           json.RawMessage(`{"connectDomains":["https://api.example.test"]}`),
		PrefersBorder: &border, ToolInput: json.RawMessage(`{"package":"left-pad"}`),
		ToolResult: json.RawMessage(`{"content":[{"type":"text","text":"chart done"}]}`),
	})
	require.NoError(w.t, err)

	return app
}

// Scenario (#1772, decision 19): the owner's web reads an app of a chat: the card's message, then the app with its
// call's arguments and result and a fresh address of its frame. The page loads from that address alone, with a
// policy that sandboxes it without this origin, lets it reach only the origins it declared and never this one, and
// lets only the web client frame it. Another chat's app, a pi and the artifacts' route read nothing of it.
func TestAnAppsPageLoadsFromItsFramesAddressOnly(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("web", bearertoken.Owner)

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	other, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	app := w.keptApp(chat)

	messages, err := owner.ListChatMessagesWithResponse(ctx, chat.ID, &openapi.ListChatMessagesParams{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, messages.StatusCode(), string(messages.Body))

	var card *openapi.ChatMessage

	for i, m := range messages.JSON200.Data {
		if m.Kind != nil && *m.Kind == openapi.ChatKindMcpApp {
			card = &messages.JSON200.Data[i]
		}
	}

	require.NotNil(t, card, "the chat shows the app")
	require.NotNil(t, card.McpApp)
	assert.Equal(t, openapi.MCPAppCard{Id: app.ID, Server: "docs", Tool: "chart", Title: "Downloads chart"},
		*card.McpApp)

	got, err := owner.GetMCPAppWithResponse(ctx, chat.ID, app.ID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, got.StatusCode(), string(got.Body))

	read := got.JSON200
	assert.Equal(t, "ui://docs/chart", read.ResourceUri)
	assert.Equal(t, map[string]any{"package": "left-pad"}, read.ToolInput)
	assert.Equal(t, []string{"https://api.example.test"}, read.Csp.ConnectDomains)
	assert.Equal(t, []string{}, read.Csp.ResourceDomains)
	require.NotNil(t, read.PrefersBorder)
	assert.True(t, *read.PrefersBorder)
	assert.True(t, strings.HasPrefix(read.FrameUrl, BasePath+"/mcp-app-frames/"))
	assert.NotContains(t, string(got.Body), "<p>chart</p>", "the page comes from its frame's address only")

	elsewhere, err := owner.GetMCPAppWithResponse(ctx, other.ID, app.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, elsewhere.StatusCode())

	pi := w.piToken(testRunCoordinator, chat.ID, chat.Bot)
	refused, err := pi.GetMCPAppWithResponse(ctx, chat.ID, app.ID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode(), "the owner's alone")

	get := func(method, url string) (int, http.Header, string) {
		t.Helper()

		req, err := http.NewRequestWithContext(ctx, method, w.url+url, nil)
		require.NoError(t, err)

		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)

		defer func() { _ = resp.Body.Close() }()

		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)

		return resp.StatusCode, resp.Header, string(b)
	}

	status, header, page := get(http.MethodGet, read.FrameUrl)
	require.Equal(t, http.StatusOK, status, page)
	assert.Equal(t, "<!doctype html><p>chart</p>", page)
	assert.Equal(t, "text/html; charset=utf-8", header.Get("Content-Type"))
	assert.Equal(t, "nosniff", header.Get("X-Content-Type-Options"))
	assert.Equal(t, "no-referrer", header.Get("Referrer-Policy"))
	assert.Equal(t, "private, no-store", header.Get("Cache-Control"))

	policy := strings.Split(header.Get("Content-Security-Policy"), "; ")
	for _, directive := range []string{
		"sandbox allow-scripts allow-forms", "default-src 'none'", "script-src 'unsafe-inline'",
		"connect-src https://api.example.test", "form-action https://api.example.test", "frame-src 'none'",
		"base-uri 'none'", "object-src 'none'", "frame-ancestors 'self'",
	} {
		assert.Contains(t, policy, directive)
	}

	for _, directive := range policy {
		assert.NotContains(t, directive, "allow-same-origin")

		if !strings.HasPrefix(directive, "frame-ancestors") {
			assert.NotContains(t, directive, "'self'", "the page reaches nothing of this origin")
		}
	}

	status, _, _ = get(http.MethodGet, read.FrameUrl)
	assert.Equal(t, http.StatusOK, status, "a reload loads it again")

	token := strings.TrimPrefix(read.FrameUrl, BasePath+"/mcp-app-frames/")
	status, _, _ = get(http.MethodGet, BasePath+"/artifact-files/"+token+"/index.html")
	assert.Equal(t, http.StatusNotFound, status, "an app's address opens no artifact")

	status, _, _ = get(http.MethodGet, BasePath+"/mcp-app-frames/not-a-token")
	assert.Equal(t, http.StatusNotFound, status)
	status, _, _ = get(http.MethodPost, read.FrameUrl)
	assert.Equal(t, http.StatusMethodNotAllowed, status)

	_, err = w.svc.DeleteChat(ctx, chat.ID)
	require.NoError(t, err)

	_, err = w.svc.GetMCPApp(ctx, app.ID)
	require.ErrorIs(t, err, orchestration.ErrNotFound, "the app goes with its chat")

	status, _, _ = get(http.MethodGet, read.FrameUrl)
	assert.Equal(t, http.StatusNotFound, status)
}

// Scenario (#1772, decisions 9 and 19): the app's page calls a tool through the owner's web. The call is passed to
// what decides and makes it with the app it is of; a refusal is the page's to show, and a tool the app may not call
// is not there.
func TestAnAppsToolCallGoesToTheControlPlane(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("web", bearertoken.Owner)

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	app := w.keptApp(chat)

	none, err := owner.CallMCPAppToolWithResponse(ctx, chat.ID, app.ID, openapi.CallMCPAppToolJSONRequestBody{
		Name: "refresh",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, none.StatusCode(), "nothing runs an app's tools yet")

	apps := &fakeMCPApps{}
	w.srv.WithMCPApps(apps)

	call := func(name string, arguments *map[string]any) *openapi.CallMCPAppToolResponse {
		t.Helper()

		resp, err := owner.CallMCPAppToolWithResponse(ctx, chat.ID, app.ID, openapi.CallMCPAppToolJSONRequestBody{
			Name: name, Arguments: arguments,
		})
		require.NoError(t, err)

		return resp
	}

	ran := call("refresh", &map[string]any{"days": 7})
	require.Equal(t, http.StatusOK, ran.StatusCode(), string(ran.Body))
	require.NotNil(t, ran.JSON200.Result)
	assert.Nil(t, ran.JSON200.Error)
	assert.Equal(t, []any{map[string]any{"type": "text", "text": "refreshed"}}, (*ran.JSON200.Result)["content"])

	refused := call("deploy", nil)
	require.Equal(t, http.StatusOK, refused.StatusCode(), string(refused.Body))
	require.NotNil(t, refused.JSON200.Error)
	assert.Equal(t, "Refused: the owner set deploy to never.", *refused.JSON200.Error)

	assert.Equal(t, http.StatusNotFound, call("other__lookup", nil).StatusCode())

	assert.Equal(t, []string{app.ID + ` refresh {"days":7}`, app.ID + " deploy ", app.ID + " other__lookup "},
		apps.calls)

	pi := w.piToken(testRunCoordinator, chat.ID, chat.Bot)
	byPi, err := pi.CallMCPAppToolWithResponse(ctx, chat.ID, app.ID, openapi.CallMCPAppToolJSONRequestBody{
		Name: "refresh",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, byPi.StatusCode(), "only the owner's web calls for a page")
}
