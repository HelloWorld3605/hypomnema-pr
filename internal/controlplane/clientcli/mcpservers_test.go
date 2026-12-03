package clientcli

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coder/safedial"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (#1772): the owner adds Context7 from the terminal, its key in a headers file read from standard input.
// The answer says it is connected, with its tools and the name of its header; the key is in no output, the JSON
// included. A server whose key is wrong is kept and listed as needing a sign-in. `integrations mcp list` shows both
// with their statuses and timeouts, and `integrations mcp rm` forgets one with its headers.
func TestTheOwnerAddsListsAndRemovesMCPServers(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keys,
		func(ctx context.Context, ref string) ([]string, error) {
			name, _ := vault.NameFromRef(ref)

			return svc.ConnectionsUsingSecret(ctx, name)
		})

	const key = "Bearer ctx7sk-777" //nolint:gosec // A made-up key of a test.

	server := mcp.NewServer(&mcp.Implementation{Name: "context7", Version: "1"}, nil)
	for _, name := range []string{"resolve-library-id", "query-docs"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true})
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != key {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)

	base, ok := remote.Client().Transport.(*http.Transport)
	require.True(t, ok)

	integrations := integration.New(svc, secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32"))))

	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })

	mux := http.NewServeMux()
	require.NoError(t, clientapi.New(svc, slog.New(slog.DiscardHandler), stop).WithIntegrations(integrations).
		Register(mux))

	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)

	w := &world{svc: svc, url: hs.URL, home: filepath.Join(t.TempDir(), "home")}
	w.login(t, bearertoken.Owner)

	out, err := w.cmdIn(t, "# Context7's key\nAuthorization: "+key+"\n",
		"integrations", "mcp", "add", "context7", "--url", remote.URL+"/mcp", "--headers-file", "-")
	require.NoError(t, err, out)
	assert.Equal(t, "mcp:context7 at "+remote.URL+"/mcp is connected (2026-07-28), 2 tools: query-docs, "+
		"resolve-library-id\noff for chats; turn it on with `hypomnema integrations chats mcp:context7 on`\n", out)

	var added map[string]any

	w.jsonCmd(t, &added, "", "integrations", "mcp", "add", "context7", "--url", remote.URL+"/mcp",
		"--call-timeout", "2m")
	assert.Equal(t, map[string]any{
		"state": "connected", "protocol": "2026-07-28", "tools": []any{"query-docs", "resolve-library-id"},
		"headers": []any{"Authorization"}, "connect_timeout_seconds": 10.0, "call_timeout_seconds": 120.0,
		"checked_at": added["mcp"].(map[string]any)["checked_at"], //nolint:forcetypeassert // test
	}, added["mcp"], "the headers kept; the JSON names them only")

	out, err = w.cmdIn(t, "Authorization: Bearer wrong\n",
		"integrations", "mcp", "add", "other", "--url", remote.URL+"/mcp", "--headers-file", "-",
		"--connect-timeout", "5s")
	require.NoError(t, err, out)
	assert.True(t, strings.HasPrefix(out, "mcp:other at "+remote.URL+"/mcp needs a sign-in: "), out)

	_, err = w.cmd(t, "integrations", "mcp", "add", "bad", "--url", remote.URL, "--call-timeout", "1.5s")
	require.ErrorContains(t, err, "--call-timeout is whole seconds")

	_, err = w.cmdIn(t, "Authorization Bearer x\n", "integrations", "mcp", "add", "bad", "--url", remote.URL,
		"--headers-file", "-")
	require.ErrorContains(t, err, `line 1 of the headers file is not "Name: value"`)

	_, err = w.cmd(t, "integrations", "mcp", "add", "plain", "--url", "http://mcp.example.com/mcp")
	require.ErrorContains(t, err, "https://")

	out, err = w.cmd(t, "integrations", "mcp", "list")
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2, out)
	assert.Equal(t, "context7\t"+remote.URL+"/mcp\tis connected (2026-07-28), 2 tools: query-docs, "+
		"resolve-library-id\tconnect 10s, call 120s\theaders Authorization", lines[0])
	assert.True(t, strings.HasPrefix(lines[1], "other\t"+remote.URL+"/mcp\tneeds a sign-in: "), lines[1])
	assert.True(t, strings.HasSuffix(lines[1], "\tconnect 5s, call 60s\theaders Authorization"), lines[1])

	raw, err := w.cmd(t, "integrations", "mcp", "list", "--json")
	require.NoError(t, err)
	assert.NotContains(t, raw+out, "ctx7sk-777")
	assert.NotContains(t, raw+out, "wrong")

	var listed struct {
		Data []json.RawMessage `json:"data"`
	}

	require.NoError(t, json.Unmarshal([]byte(raw), &listed))
	assert.Len(t, listed.Data, 2)

	out, err = w.cmd(t, "integrations", "mcp", "rm", "other")
	require.NoError(t, err, out)
	assert.Equal(t, "mcp:other and its headers are forgotten\n", out)

	kept, err := secrets.List(ctx)
	require.NoError(t, err)
	require.Len(t, kept, 1)
	assert.Equal(t, "conn-mcp-context7", kept[0].Name)

	out, err = w.cmd(t, "integrations", "mcp", "list")
	require.NoError(t, err)
	assert.NotContains(t, out, "other")
}
