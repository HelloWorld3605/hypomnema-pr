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

	const key = "Bearer ctx7sk-777"

	server := mcp.NewServer(&mcp.Implementation{Name: "context7", Version: "1"}, nil)
	for _, name := range []string{"resolve-library-id", "query-docs"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true})
	w, remote, secrets := mcpCLIWorld(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != key {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		handler.ServeHTTP(w, r)
	}))

	out, err := w.cmdIn(t, "# Context7's key\nAuthorization: "+key+"\n",
		"integrations", "mcp", "add", "context7", "--url", remote.URL+"/mcp", "--headers-file", "-")
	require.NoError(t, err, out)
	assert.Equal(t, "mcp:context7 at "+remote.URL+"/mcp is connected (2026-07-28), 2 tools: query-docs, "+
		"resolve-library-id\noff for chats; turn it on with `hypomnema integrations chats mcp:context7 on`\n"+
		"a worker is given mcp:context7 only when its Run names it; give it to every worker with `hypomnema "+
		"integrations mcp set context7 --workers on`\n", out)

	var added map[string]any

	w.jsonCmd(t, &added, "", "integrations", "mcp", "add", "context7", "--url", remote.URL+"/mcp",
		"--call-timeout", "2m")
	assert.Equal(t, map[string]any{
		"state": "connected", "protocol": "2026-07-28", "tools": []any{"query-docs", "resolve-library-id"},
		"headers": []any{"Authorization"}, "auth": "headers", "connect_timeout_seconds": 10.0, "call_timeout_seconds": 120.0,
		"checked_at": added["mcp"].(map[string]any)["checked_at"], //nolint:forcetypeassert // test
		"workers":    false,
	}, added["mcp"], "the headers kept; the JSON names them only")

	// The owner gives it to every worker (#1772, PR 9), its address and headers kept.
	_, err = w.cmd(t, "integrations", "mcp", "set", "context7")
	require.ErrorContains(t, err, "pass --workers on|off, --chats on|off or both")

	out, err = w.cmd(t, "integrations", "mcp", "set", "context7", "--workers", "on")
	require.NoError(t, err, out)
	assert.Equal(t, "every worker is given mcp:context7, its tools as you set them (`integrations actions "+
		"mcp:context7`)\n", out)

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
		"resolve-library-id\tconnect 10s, call 120s\theaders Authorization\tworkers", lines[0])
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

// Scenario (#1772, decision 4): the owner sets a server's auth to oauth: its Authorization header is dropped, which
// OAuth sends, and it needs a sign-in, which `integrations mcp signin` starts; that takes the control plane's public
// URL, and a client's secret only with its id. An auth that is none of the three is refused.
func TestTheOwnerSetsAnMCPServerToOAuth(t *testing.T) {
	t.Parallel()

	w, remote, _ := mcpCLIWorld(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))

	out, err := w.cmdIn(t, "Authorization: Bearer old-key-0123456789\nX-Team: maps\n",
		"integrations", "mcp", "add", "docs", "--url", remote.URL+"/mcp", "--headers-file", "-")
	require.NoError(t, err, out)

	var added map[string]any

	w.jsonCmd(t, &added, "", "integrations", "mcp", "add", "docs", "--url", remote.URL+"/mcp", "--auth", "oauth")

	status := added["mcp"].(map[string]any) //nolint:forcetypeassert // test
	assert.Equal(t, "oauth", status["auth"])
	assert.Equal(t, []any{"X-Team"}, status["headers"], "Authorization is OAuth's")
	assert.Equal(t, "needs_sign_in", status["state"])
	assert.Contains(t, status["reason"], "hypomnema integrations mcp signin docs")

	out, err = w.cmd(t, "integrations", "mcp", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\theaders X-Team\toauth")

	_, err = w.cmd(t, "integrations", "mcp", "add", "docs", "--url", remote.URL+"/mcp", "--auth", "token")
	require.ErrorContains(t, err, "--auth is none, headers or oauth")

	_, err = w.cmdIn(t, "secret\n", "integrations", "mcp", "signin", "docs", "--client-secret-file", "-")
	require.ErrorContains(t, err, "--client-secret-file is the secret of the client --client-id names")

	_, err = w.cmd(t, "integrations", "mcp", "signin", "docs")
	require.ErrorContains(t, err, "HYPOMNEMA_PUBLIC_URL")
}

// mcpCLIWorld is the CLI logged in as the owner to a control plane whose Integrations speak to one remote MCP server,
// an HTTPS test server answering with handler, which the client trusts and may reach on its loopback address.
func mcpCLIWorld(t *testing.T, handler http.Handler,
	with ...func(*integration.Service, *orchestration.Service) *integration.Service,
) (*world, *httptest.Server, *vault.Service) {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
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

	remote := httptest.NewTLSServer(handler)
	t.Cleanup(remote.Close)

	base, ok := remote.Client().Transport.(*http.Transport)
	require.True(t, ok)

	integrations := integration.New(svc, secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32"))))
	for _, w := range with {
		integrations = w(integrations, svc)
	}

	// Registered after the server's: the sessions its tools were listed in close first.
	t.Cleanup(integrations.CloseMCP)

	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })

	mux := http.NewServeMux()
	require.NoError(t, clientapi.New(svc, slog.New(slog.DiscardHandler), stop).WithIntegrations(integrations).
		Register(mux))

	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)

	w := &world{svc: svc, url: hs.URL, home: filepath.Join(t.TempDir(), "home")}
	w.login(t, bearertoken.Owner)

	return w, remote, secrets
}

// Scenario (review of PR #1784, round 1): a server whose JSON-RPC error repeats the request's Authorization
// header back, with HTTP 400. Neither the status the CLI prints nor its JSON, nor `integrations mcp list`, holds the
// value the owner gave, whole or as its token.
func TestReviewReturnedStatusDoesNotPrintHeader(t *testing.T) {
	t.Parallel()

	//nolint:gosec // G101: a made-up key of a test, which the server repeats back.
	const token = "ctx7sk-echoed-secret-0123456789"

	w, remote, _ := mcpCLIWorld(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "error": map[string]any{
			"code": -32600, "message": "bad credential " + r.Header.Get("Authorization") + " for " +
				r.Header.Get("X-Api-Key"),
		}})
	}))

	out, err := w.cmdIn(t, "Authorization: Bearer "+token+"\nX-Api-Key: other-key-abcdefgh\n",
		"integrations", "mcp", "add", "echo", "--url", remote.URL, "--headers-file", "-")
	require.NoError(t, err, out)
	assert.Contains(t, out, "could not be spoken to", "the server's error is still said")

	raw, err := w.cmd(t, "integrations", "mcp", "list", "--json")
	require.NoError(t, err)

	listed, err := w.cmd(t, "integrations", "mcp", "list")
	require.NoError(t, err)

	for _, printed := range []string{out, raw, listed} {
		assert.NotContains(t, printed, token)
		assert.NotContains(t, printed, "other-key-abcdefgh")
	}
}

// Scenario (review of PR #1784, round 1): `mcp add` checks the server within its request, which the API ends after
// 30 s, so a connect may be given at most 20 s. A longer one is refused before anything is kept, instead of a server
// saved behind an answer the CLI never gets; 20 s is taken.
func TestReviewAddWaitsForConfiguredConnectTimeout(t *testing.T) {
	t.Parallel()

	w, remote, secrets := mcpCLIWorld(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))

	_, err := w.cmd(t, "integrations", "mcp", "add", "slow", "--url", remote.URL, "--connect-timeout", "45s")
	require.ErrorContains(t, err, "connect_timeout_seconds: number must be at most 20")

	kept, err := secrets.List(t.Context())
	require.NoError(t, err)
	assert.Empty(t, kept)

	out, err := w.cmd(t, "integrations", "mcp", "add", "slow", "--url", remote.URL, "--connect-timeout", "20s")
	require.NoError(t, err, out)
	assert.Contains(t, out, "needs a sign-in")
}

// Scenario (#1772, decision 9): the owner adds a server whose tool he does not want agents to have, with --exclude.
// Each tool agents are given is an action of mcp:docs, listed by `integrations actions`, which asks until he sets
// another answer; he sets one to allow. The tool he excluded is no action, nor is a tool the server does not have;
// --include gives only its tools, and the list shows both lists.
func TestTheOwnerSetsWhatEachToolOfAnMCPServerMay(t *testing.T) {
	t.Parallel()

	server := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, nil)
	for _, name := range []string{"resolve-library-id", "query-docs", "drop-index"} {
		server.AddTool(&mcp.Tool{Name: name, Description: "The " + name + " tool.\nMore.",
			InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}

	w, remote, _ := mcpCLIWorld(t, mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true}))

	_, err := w.cmd(t, "integrations", "mcp", "add", "docs", "--url", remote.URL, "--exclude", "drop-index")
	require.NoError(t, err)

	out, err := w.cmd(t, "integrations", "actions", "mcp:docs")
	require.NoError(t, err)
	assert.Equal(t, "query-docs         ask    unknown  Tools: query-docs\n"+
		"resolve-library-id ask    unknown  Tools: resolve-library-id\n", out, "a new tool asks")

	out, err = w.cmd(t, "integrations", "actions", "set", "mcp:docs", "query-docs", "allow")
	require.NoError(t, err, out)
	assert.Contains(t, out, "query-docs")

	set, err := w.svc.ActionPolicies(t.Context(), integration.MCPID, "docs")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"query-docs": "allow"}, set)

	for _, tool := range []string{"drop-index", "no-such-tool", "query-docs#input"} {
		_, err = w.cmd(t, "integrations", "actions", "set", "mcp:docs", tool, "allow")
		require.Error(t, err, tool)
	}

	_, err = w.cmd(t, "integrations", "mcp", "add", "docs", "--url", remote.URL, "--include",
		"query-docs, drop-index")
	require.NoError(t, err)

	out, err = w.cmd(t, "integrations", "actions", "mcp:docs")
	require.NoError(t, err)
	assert.Equal(t, "query-docs         allow  unknown  Tools: query-docs  (default ask)\n", out,
		"only what the include list names, less what the exclude list names")

	out, err = w.cmd(t, "integrations", "mcp", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\tonly query-docs,drop-index\tnot drop-index")
}

// Scenario (#1772, decision 20): the owner turns a server's events on from the terminal. The answer, the JSON and
// the list say they are on and not subscribed yet; turned off, they are off; a word other than on or off is refused.
func TestTheOwnerTurnsAnMCPServersEventsOnAndOff(t *testing.T) {
	t.Parallel()

	server := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "read", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})

	w, remote, _ := mcpCLIWorld(t, mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true}), func(s *integration.Service, orch *orchestration.Service,
	) *integration.Service {
		return s.WithMCPEvents(orch, slog.New(slog.DiscardHandler))
	})

	var added map[string]any

	w.jsonCmd(t, &added, "", "integrations", "mcp", "add", "docs", "--url", remote.URL+"/mcp", "--events", "on")
	assert.Equal(t, map[string]any{"on": true, "state": "pending", "events": []any{}, "bots": []any{},
		"delivered": 0.0, "skipped": 0.0}, added["mcp"].(map[string]any)["events"]) //nolint:forcetypeassert // test

	out, err := w.cmd(t, "integrations", "mcp", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "\tevents pending\n")

	w.jsonCmd(t, &added, "", "integrations", "mcp", "add", "docs", "--url", remote.URL+"/mcp", "--events", "off")
	assert.Equal(t, map[string]any{"on": false, "state": "off", "events": []any{}, "bots": []any{},
		"delivered": 0.0, "skipped": 0.0}, added["mcp"].(map[string]any)["events"]) //nolint:forcetypeassert // test

	out, err = w.cmd(t, "integrations", "mcp", "list")
	require.NoError(t, err)
	assert.NotContains(t, out, "events")

	_, err = w.cmd(t, "integrations", "mcp", "add", "docs", "--url", remote.URL+"/mcp", "--events", "maybe")
	require.ErrorContains(t, err, "--events is on or off")
}
