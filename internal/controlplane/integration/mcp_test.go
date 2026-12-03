package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/safedial"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// mcpServer is a remote MCP server of the SDK's over HTTPS, which refuses a request without the key it wants when
// it wants one.
type mcpServer struct {
	*httptest.Server

	mu   sync.Mutex
	want string // the Authorization a request must carry; empty takes any
	auth []string
}

func newMCPServer(t *testing.T) *mcpServer {
	t.Helper()

	server := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, nil)
	for _, name := range []string{"resolve-library-id", "query-docs"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true})

	m := &mcpServer{}
	m.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		want := m.want
		m.auth = append(m.auth, r.Header.Get("Authorization"))
		m.mu.Unlock()

		if want != "" && r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(m.Close)

	return m
}

func (m *mcpServer) wants(auth string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.want = auth
}

func (m *mcpServer) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([]string(nil), m.auth...)
}

// client trusts the server's certificate and may reach its loopback address, which a real one may not.
func (m *mcpServer) client(t *testing.T) *mcpclient.Client {
	t.Helper()

	base, ok := m.Client().Transport.(*http.Transport)
	require.True(t, ok)

	return mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32")))
}

func mcpWorld(t *testing.T) (*world, *mcpServer) {
	t.Helper()

	w := newWorld(t)
	m := newMCPServer(t)
	w.svc = integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(m.client(t))

	return w, m
}

// Scenario (#1772, decisions 1, 6, 8, 11): the owner adds Context7 as mcp:context7 with its key in a header. The
// server is spoken to at once: connected in 2026-07-28, with its two tools. The key is sealed in the vault and is
// in no answer and nowhere in the database file; the answer names the header only, with the default timeouts. The
// server is changed with timeouts of its own and no headers given, which keeps the key, and forgetting it removes
// the key from the vault.
func TestTheOwnerAddsAnMCPServerWhoseHeadersStayInTheVault(t *testing.T) {
	t.Parallel()

	w, m := mcpWorld(t)
	ctx := t.Context()

	const key = "Bearer ctx7sk-0123456789"

	m.wants(key)

	added, err := w.svc.ConnectMCP(ctx, integration.MCPID, "context7", integration.MCPServer{
		URL: m.URL + "/mcp", Headers: map[string]string{"authorization": key},
	})
	require.NoError(t, err)

	assert.Equal(t, m.URL+"/mcp", added.Address)
	assert.False(t, added.SignInRequired)
	assert.False(t, added.Chats, "a server starts off for chats, as every Connection not the owner's own")
	require.NotNil(t, added.MCP)
	assert.Equal(t, mcpclient.StateConnected, added.MCP.State)
	assert.Equal(t, "2026-07-28", added.MCP.Protocol)
	assert.Equal(t, []string{"query-docs", "resolve-library-id"}, added.MCP.Tools, "as the server lists them")
	assert.Equal(t, []string{"Authorization"}, added.MCP.Headers)
	assert.Equal(t, 10*time.Second, added.MCP.ConnectTimeout)
	assert.Equal(t, time.Minute, added.MCP.CallTimeout)
	assert.Equal(t, w.clock.Now(), added.MCP.CheckedAt)
	assert.NotContains(t, m.sent(), "", "every request carried the key")

	secrets, err := w.vault.List(ctx)
	require.NoError(t, err)
	require.Len(t, secrets, 1)
	assert.Equal(t, "conn-mcp-context7", secrets[0].Name)

	for _, file := range []string{w.path, w.path + "-wal"} {
		raw, err := os.ReadFile(file) //nolint:gosec // the test's own database
		if err == nil {
			assert.NotContains(t, string(raw), "ctx7sk-0123456789", "sealed in %s", file)
		}
	}

	changed, err := w.svc.ConnectMCP(ctx, integration.MCPID, "context7", integration.MCPServer{
		URL: m.URL + "/mcp", ConnectTimeout: ptr(5 * time.Second), CallTimeout: ptr(2 * time.Minute),
	})
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateConnected, changed.MCP.State, "no headers given keeps the key")
	assert.Equal(t, 5*time.Second, changed.MCP.ConnectTimeout)
	assert.Equal(t, 2*time.Minute, changed.MCP.CallTimeout)

	again, err := w.svc.ConnectMCP(ctx, integration.MCPID, "context7", integration.MCPServer{
		URL: m.URL + "/mcp", CallTimeout: ptr(time.Duration(0)),
	})
	require.NoError(t, err)
	assert.Equal(t, 5*time.Second, again.MCP.ConnectTimeout, "a timeout not given is kept")
	assert.Equal(t, time.Minute, again.MCP.CallTimeout, "zero is the default")

	all, err := w.svc.List(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, integration.KindMCP, all[0].CredentialKind())
	require.Len(t, all[0].Connections, 1)
	assert.Equal(t, "context7", all[0].Connections[0].Label)

	revoked, err := w.svc.Disconnect(ctx, integration.MCPID, "context7")
	require.NoError(t, err)
	assert.True(t, revoked)

	secrets, err = w.vault.List(ctx)
	require.NoError(t, err)
	assert.Empty(t, secrets, "the key goes with the server")
}

// Scenario (#1772, decision 11): a server that refuses its key needs a sign-in, and the Connection says so; one
// that cannot be reached is an error with its reason. Given the right key, it is connected again. Checked again,
// a server that went away says so.
func TestAnMCPServersStatusSaysWhatItNeeds(t *testing.T) {
	t.Parallel()

	w, m := mcpWorld(t)
	ctx := t.Context()

	m.wants("Bearer right")

	refused, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: m.URL, Headers: map[string]string{"Authorization": "Bearer wrong"},
	})
	require.NoError(t, err, "a server that refuses is kept, with its status")
	assert.Equal(t, mcpclient.StateNeedsSignIn, refused.MCP.State)
	assert.True(t, refused.SignInRequired)
	assert.NotContains(t, refused.MCP.Reason, "wrong")

	fixed, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: m.URL, Headers: map[string]string{"Authorization": "Bearer right"},
	})
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateConnected, fixed.MCP.State)
	assert.False(t, fixed.SignInRequired)

	m.Close()

	gone, err := w.svc.Check(ctx, integration.MCPID, "docs")
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateError, gone.MCP.State)
	assert.NotEmpty(t, gone.MCP.Reason)
	assert.Empty(t, gone.MCP.Tools)
}

// Scenario (#1772, decision 11): after a restart nothing is known of a server: the list says it is fetching its
// tools and reads it in the background, without holding the list up, and says connected once it is read.
func TestAnMCPServerIsFetchingToolsUntilItWasReadAfterARestart(t *testing.T) {
	t.Parallel()

	w, m := mcpWorld(t)
	ctx := t.Context()

	_, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{URL: m.URL})
	require.NoError(t, err)

	restarted := integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(m.client(t))

	state := func() string {
		all, err := restarted.List(ctx)
		require.NoError(t, err)
		require.Len(t, all[0].Connections, 1)

		return all[0].Connections[0].MCP.State
	}

	assert.Equal(t, mcpclient.StateFetchingTools, state())
	assert.Eventually(t, func() bool { return state() == mcpclient.StateConnected }, 10*time.Second,
		10*time.Millisecond)
}

// Scenario (#1772, decisions 7 and 12): what is refused before anything is kept, each case on its own: an address that
// is not https, a header Go's HTTP transport would not send (a value on two lines, a control byte, DEL; the error does
// not repeat the value), a header the client sets itself, a connect timeout longer than the request that checks it may
// last, and a call timeout out of range. Nothing reaches the vault.
func TestAnMCPServerThatCannotBeSpokenToIsRefused(t *testing.T) {
	t.Parallel()

	w, m := mcpWorld(t)

	// After every case: nothing reached the vault. The cases run side by side, so it is read once they all ended.
	t.Cleanup(func() {
		secrets, err := w.vault.List(context.WithoutCancel(t.Context()))
		require.NoError(t, err)
		assert.Empty(t, secrets)
	})

	for name, server := range map[string]integration.MCPServer{
		"http":                 {URL: "http://mcp.example.com/mcp"},
		"no host":              {URL: "https:///mcp"},
		"header name":          {URL: m.URL, Headers: map[string]string{"X Key": "v"}},
		"header value":         {URL: m.URL, Headers: map[string]string{"X-Key": "line\r\nInjected: secret-value"}},
		"control byte":         {URL: m.URL, Headers: map[string]string{"X-Key": "secret-value\x01"}},
		"DEL":                  {URL: m.URL, Headers: map[string]string{"X-Key": "secret-value\x7f"}},
		"control in a name":    {URL: m.URL, Headers: map[string]string{"X-Key\x01": "v"}},
		"blank value":          {URL: m.URL, Headers: map[string]string{"X-Key": " \t"}},
		"client's header":      {URL: m.URL, Headers: map[string]string{"mcp-session-id": "s"}},
		"connect over the API": {URL: m.URL, ConnectTimeout: ptr(21 * time.Second)},
		"call too long":        {URL: m.URL, CallTimeout: ptr(6 * time.Minute)},
		"call too short":       {URL: m.URL, CallTimeout: ptr(time.Millisecond)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := w.svc.ConnectMCP(t.Context(), integration.MCPID, "docs", server)
			require.ErrorIs(t, err, integration.ErrInvalid)
			assert.NotContains(t, err.Error(), "secret-value")
		})
	}

	t.Run("a tab in a value is a header's", func(t *testing.T) {
		t.Parallel()

		_, err := w.svc.ConnectMCP(t.Context(), integration.MCPID, "tabbed", integration.MCPServer{
			URL: m.URL, Headers: map[string]string{"X-Key": "a\tb"},
		})
		require.NoError(t, err)

		_, err = w.svc.Disconnect(t.Context(), integration.MCPID, "tabbed")
		require.NoError(t, err)
	})

	t.Run("a label", func(t *testing.T) {
		t.Parallel()

		_, err := w.svc.ConnectMCP(t.Context(), integration.MCPID, "Docs!", integration.MCPServer{URL: m.URL})
		require.ErrorIs(t, err, integration.ErrInvalid)
	})
}

func ptr[T any](v T) *T { return &v }

// pausingStore runs a hook before a Connection is saved: the moment a change of a server is half done.
type pausingStore struct {
	integration.Store

	mu         sync.Mutex
	beforeSave func() error
}

func (p *pausingStore) SaveServiceConnection(ctx context.Context, c orchestration.Connection, chats *bool,
) (orchestration.Connection, error) {
	p.mu.Lock()
	hook := p.beforeSave
	p.beforeSave = nil
	p.mu.Unlock()

	if hook != nil {
		if err := hook(); err != nil {
			return orchestration.Connection{}, err
		}
	}

	return p.Store.SaveServiceConnection(ctx, c, chats)
}

// Scenario (review of PR #1784, round 1, and CodeRabbit's major comment): the owner moves mcp:docs to another
// address with another key while a check of it runs. Whatever moment the check reads, the old address is sent only
// the old key and the new address only the new one. A move whose save fails leaves the old pair in use.
func TestReviewStatusCheckKeepsHeadersWithTheirServer(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	old, moved := newMCPServer(t), newMCPServer(t)
	old.wants("Bearer old-key-0123456789")
	moved.wants("Bearer new-key-0123456789")

	store := &pausingStore{Store: w.orch}
	w.svc = integration.New(store, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(old.client(t))

	_, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: old.URL, Headers: map[string]string{"Authorization": "Bearer old-key-0123456789"},
	})
	require.NoError(t, err)

	check := func() error {
		_, err := w.svc.Check(ctx, integration.MCPID, "docs")

		return err
	}

	// A move whose save fails: the check in its window, and the one after it, use one pair.
	store.mu.Lock()
	store.beforeSave = func() error {
		require.NoError(t, check())

		return errors.New("the database went away")
	}
	store.mu.Unlock()

	_, err = w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: moved.URL, Headers: map[string]string{"Authorization": "Bearer new-key-0123456789"},
	})
	require.Error(t, err)
	require.NoError(t, check())

	// The move that is saved: a check in its window.
	store.mu.Lock()
	store.beforeSave = check
	store.mu.Unlock()

	_, err = w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: moved.URL, Headers: map[string]string{"Authorization": "Bearer new-key-0123456789"},
	})
	require.NoError(t, err)

	got, err := w.svc.Check(ctx, integration.MCPID, "docs")
	require.NoError(t, err)
	assert.Equal(t, mcpclient.StateConnected, got.MCP.State)
	assert.Equal(t, moved.URL, got.Address)

	assert.NotContains(t, old.sent(), "Bearer new-key-0123456789", "the old address was sent the new key")
	assert.NotContains(t, moved.sent(), "Bearer old-key-0123456789", "the new address was sent the old key")
	assert.Contains(t, moved.sent(), "Bearer new-key-0123456789")
}

// Scenario (CodeRabbit on PR #1784): a check that started with the old key is still waiting when the owner gives the
// right one, whose own check finds the server connected. The old check ends last, refused; it keeps nothing, so
// the server stays connected and needs no sign-in.
func TestALateCheckDoesNotOverwriteANewerStatus(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	server := mcp.NewServer(&mcp.Implementation{Name: "docs", Version: "1"}, nil)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true})

	var block atomic.Bool

	started, release := make(chan struct{}, 1), make(chan struct{})
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer right-key-0123" {
			handler.ServeHTTP(w, r)

			return
		}

		if block.Load() {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		}

		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(remote.Close)
	t.Cleanup(func() { close(release) })

	m := &mcpServer{Server: remote}
	w.svc = integration.New(w.orch, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(m.client(t))

	refused, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: remote.URL, Headers: map[string]string{"Authorization": "Bearer wrong-key-0123"},
	})
	require.NoError(t, err)
	require.Equal(t, mcpclient.StateNeedsSignIn, refused.MCP.State)

	block.Store(true)

	late := make(chan error, 1)

	go func() {
		_, err := w.svc.Check(ctx, integration.MCPID, "docs")
		late <- err
	}()

	<-started

	fixed, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: remote.URL, Headers: map[string]string{"Authorization": "Bearer right-key-0123"},
	})
	require.NoError(t, err)
	require.Equal(t, mcpclient.StateConnected, fixed.MCP.State)

	block.Store(false)
	release <- struct{}{}
	require.NoError(t, <-late)

	all, err := w.svc.List(ctx)
	require.NoError(t, err)
	require.Len(t, all[0].Connections, 1)
	assert.Equal(t, mcpclient.StateConnected, all[0].Connections[0].MCP.State, "the late check kept nothing")
	assert.False(t, all[0].Connections[0].SignInRequired)
}

// Scenario (CodeRabbit on PR #1784): the vault cannot delete a removed server's headers. The removal says so instead
// of done, and the next removal deletes them.
func TestARemovalWhoseHeadersStayCanBeDoneAgain(t *testing.T) {
	t.Parallel()

	w, m := mcpWorld(t)
	ctx := t.Context()

	_, err := w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: m.URL, Headers: map[string]string{"Authorization": "Bearer key-0123456789"},
	})
	require.NoError(t, err)

	// A vault over the same database whose check of what uses a secret fails while broken is set.
	var broken atomic.Bool

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: w.path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	failing := vault.New(db, w.clock, platform.NewID, keys, func(ctx context.Context, ref string) ([]string, error) {
		if broken.Load() {
			return nil, errors.New("the vault's database is busy")
		}

		name, _ := vault.NameFromRef(ref)

		return w.orch.ConnectionsUsingSecret(ctx, name)
	})
	svc := integration.New(w.orch, failing, w.clock, platform.NewID, integration.MCP()).WithMCP(m.client(t))

	broken.Store(true)

	_, err = svc.Disconnect(ctx, integration.MCPID, "docs")
	require.Error(t, err, "a removal whose headers stay does not say done")

	secrets, err := w.vault.List(ctx)
	require.NoError(t, err)
	require.Len(t, secrets, 1)

	broken.Store(false)

	revoked, err := svc.Disconnect(ctx, integration.MCPID, "docs")
	require.NoError(t, err)
	assert.True(t, revoked)

	secrets, err = w.vault.List(ctx)
	require.NoError(t, err)
	assert.Empty(t, secrets)

	_, err = svc.Disconnect(ctx, integration.MCPID, "docs")
	require.ErrorIs(t, err, integration.ErrNotFound, "nothing is left to remove")
}

// failingStore fails a change of a server half way: afterSave runs once the Connection was saved, and timeoutsErr
// is what saving its timeouts answers.
type failingStore struct {
	integration.Store

	mu          sync.Mutex
	afterSave   func()
	timeoutsErr error
}

func (f *failingStore) SaveServiceConnection(ctx context.Context, c orchestration.Connection, chats *bool,
) (orchestration.Connection, error) {
	saved, err := f.Store.SaveServiceConnection(ctx, c, chats)

	f.mu.Lock()
	hook := f.afterSave
	f.afterSave = nil
	f.mu.Unlock()

	if hook != nil {
		hook()
	}

	return saved, err
}

func (f *failingStore) SetConnectionTimeouts(ctx context.Context, integration, label string, connect,
	call *time.Duration,
) (orchestration.Connection, error) {
	f.mu.Lock()
	err := f.timeoutsErr
	f.timeoutsErr = nil
	f.mu.Unlock()

	if err != nil {
		return orchestration.Connection{}, err
	}

	return f.Store.SetConnectionTimeouts(ctx, integration, label, connect, call)
}

// Scenario (review of PR #1784, round 2): a move of mcp:docs to another address fails half way: its request is
// canceled once the Connection was saved, or the write after it fails. Either way the Connection and the vault both
// keep the old address, never one each.
func TestReviewProbeRestoresVaultAndConnectionTogether(t *testing.T) {
	t.Parallel()

	for name, fail := range map[string]func(*failingStore, context.CancelFunc){
		"canceled":           func(f *failingStore, cancel context.CancelFunc) { f.afterSave = cancel },
		"second write fails": func(f *failingStore, _ context.CancelFunc) { f.timeoutsErr = errors.New("disk full") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			old, moved := newMCPServer(t), newMCPServer(t)
			store := &failingStore{Store: w.orch}
			w.svc = integration.New(store, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(old.client(t))

			_, err := w.svc.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{
				URL: old.URL, Headers: map[string]string{"Authorization": "Bearer old-key-0123456789"},
			})
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			store.mu.Lock()
			fail(store, cancel)
			store.mu.Unlock()

			_, err = w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
				URL: moved.URL, Headers: map[string]string{"Authorization": "Bearer new-key-0123456789"},
				CallTimeout: ptr(2 * time.Minute),
			})
			require.Error(t, err)

			conn, err := w.orch.ConnectionOf(t.Context(), integration.MCPID, "docs")
			require.NoError(t, err)
			assert.Equal(t, old.URL, conn.Address, "the Connection keeps the old address")

			opened, err := w.vault.Open(t.Context(), "conn-mcp-docs")
			require.NoError(t, err)

			var sealed struct {
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			}
			require.NoError(t, json.Unmarshal([]byte(opened.Payload[vault.KeyValue]), &sealed))
			assert.Equal(t, old.URL, sealed.URL, "the vault keeps the old address")
			assert.Equal(t, "Bearer old-key-0123456789", sealed.Headers["Authorization"])
		})
	}
}

// saveFailingStore saves a server's Connection, then answers its save with readBack, once: the request canceled
// while the save, already committed, read the Connection back.
type saveFailingStore struct {
	integration.Store

	mu       sync.Mutex
	readBack error
}

func (f *saveFailingStore) SaveServiceConnection(ctx context.Context, c orchestration.Connection, chats *bool,
) (orchestration.Connection, error) {
	saved, err := f.Store.SaveServiceConnection(ctx, c, chats)

	f.mu.Lock()
	fail := f.readBack
	f.readBack = nil
	f.mu.Unlock()

	if err == nil && fail != nil {
		return orchestration.Connection{}, fail
	}

	return saved, err
}

// Scenario (issue #1796, case 3): a move of mcp:docs whose save was committed but whose read-back failed, as a cancel
// at that moment does, puts the Connection back: it keeps the old address, which the vault, never written, keeps.
func TestAMoveCanceledAtItsReadBackIsPutBack(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	old, moved := newMCPServer(t), newMCPServer(t)
	store := &saveFailingStore{Store: w.orch}
	w.svc = integration.New(store, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(old.client(t))

	_, err := w.svc.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{URL: old.URL})
	require.NoError(t, err)

	store.mu.Lock()
	store.readBack = context.Canceled
	store.mu.Unlock()

	_, err = w.svc.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{URL: moved.URL})
	require.ErrorIs(t, err, context.Canceled)

	conn, err := w.orch.ConnectionOf(t.Context(), integration.MCPID, "docs")
	require.NoError(t, err)
	assert.Equal(t, old.URL, conn.Address, "the Connection keeps the old address")
}

// Scenario (issue #1796, case 3): mcp:docs needs a sign-in. A change of it canceled before the vault is written
// puts the Connection back with its sign-in flag, which its status, still needs_sign_in, says too.
func TestAChangePutBackKeepsTheSignInFlag(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	m := newMCPServer(t)
	m.wants("Bearer right")

	store := &failingStore{Store: w.orch}
	w.svc = integration.New(store, w.vault, w.clock, platform.NewID, integration.MCP()).WithMCP(m.client(t))

	refused, err := w.svc.ConnectMCP(t.Context(), integration.MCPID, "docs", integration.MCPServer{
		URL: m.URL, Headers: map[string]string{"Authorization": "Bearer wrong"},
	})
	require.NoError(t, err)
	require.True(t, refused.SignInRequired)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	store.mu.Lock()
	store.afterSave = cancel
	store.mu.Unlock()

	_, err = w.svc.ConnectMCP(ctx, integration.MCPID, "docs", integration.MCPServer{
		URL: m.URL, Headers: map[string]string{"Authorization": "Bearer right"},
	})
	require.Error(t, err)

	conn, err := w.orch.ConnectionOf(t.Context(), integration.MCPID, "docs")
	require.NoError(t, err)
	assert.True(t, conn.SignInFailed, "the Connection still needs a sign-in, as its status says")
}
