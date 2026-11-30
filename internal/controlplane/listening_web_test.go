package controlplane

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const readerCopy = "Reader returned the article about changing the toll payment system. The transport authority " +
	"described the staged rollout to drivers."

// The web source keeps a redirecting result as a card without fetching the reserved target or asking Jina. Its
// fetch is still attributed to the dispatch. The same agent can read the listed site with its own web_fetch.
func TestListeningWebChecksRedirectsThroughMeteredFetch(t *testing.T) {
	// This test is serial while it substitutes the transport cloned by websearch.New.
	web, requests := listeningPageFixture(t)
	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, stillClock{}, platform.NewID)
	log := slog.New(slog.DiscardHandler)
	gateway := modelgateway.New(db, stillClock{}, platform.NewID, gatewayProviders(svc),
		func(context.Context, string) (string, error) { return "", nil })
	_, err = gateway.AddDispatchKey(ctx, "dsp_web", "gpt-sol")
	require.NoError(t, err)
	key, err := gateway.DispatchKey(ctx, "dsp_web")
	require.NoError(t, err)
	agents := agentWeb{worker: modelgateway.WorkerWeb{MeteredWeb: modelgateway.MeteredWeb{
		Web: web, Gateway: gateway, Logger: log,
	}}}
	fetch := func(ctx context.Context, address string) (websearch.Page, error) {
		return agents.Fetch(ctx, agentapi.Who{DispatchID: "dsp_web"}, address)
	}
	read := listening.Sources(listening.Endpoints{}, nil)[0].Read

	for _, tc := range []struct {
		name, address, skipped, content string
		hops                            []string
	}{
		{"first redirect to social", "news.example/social", "x.com", "", []string{"news.example/social"}},
		{"later redirect to social", "news.example/later", "x.com", "",
			[]string{"news.example/later", "news.example/social"}},
		{"first redirect to reference site", "news.example/voz", "voz.vn", "", []string{"news.example/voz"}},
		{"later redirect to reference site", "news.example/later-voz", "voz.vn", "",
			[]string{"news.example/later-voz", "news.example/voz"}},
		{"ordinary redirect", "news.example/ordinary", "", "Direct article.",
			[]string{"news.example/ordinary", "news.example/article"}},
		{"ordinary forbidden response", "news.example/forbidden", "", readerCopy,
			[]string{"news.example/forbidden", "reader.example/https://news.example/forbidden"}},
		{"similar names", "notx.com/also-ordinary", "", "Direct article.",
			[]string{"notx.com/also-ordinary", "x.com.example.org/article"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := read(t.Context(), listening.Request{Fetch: fetch},
				listening.Item{URL: "https://" + tc.address})
			assert.Equal(t, tc.content, doc.Text)
			assert.Equal(t, tc.hops, requests())
			if tc.skipped != "" {
				require.ErrorContains(t, err, tc.skipped)
				assert.ErrorContains(t, err, "excerpt and link are kept")
			} else {
				assert.NoError(t, err)
			}
		})
	}

	rows, err := gateway.ListUsage(ctx, 10)
	require.NoError(t, err)
	require.Len(t, rows, 7)
	for _, row := range rows {
		assert.Equal(t, key.ID, row.KeyID)
		assert.Equal(t, modelgateway.ModelWebFetch, row.Model)
	}
	assert.Contains(t, rows[6].Error, "excerpt and link are kept", "the checked redirect still records usage")

	session, err := svc.AddAgentSession(ctx, "dsp_web", nil)
	require.NoError(t, err)
	api := agentapi.New(svc, nil, log).WithWeb(agents).
		WithRuntimes(func(context.Context, string) (string, error) { return "omp", nil })
	mux := http.NewServeMux()
	api.Register(mux)

	for _, tc := range []struct {
		path, content string
		hops          []string
	}{
		{"/article", "Direct article.", []string{"x.com/article"}},
		{"/forbidden", readerCopy, []string{"x.com/forbidden", "reader.example/https://x.com/forbidden"}},
	} {
		body, err := json.Marshal(agenttool.BrowserCall{Tool: "web_fetch",
			Arguments: json.RawMessage(`{"url":"https://x.com` + tc.path + `"}`)})
		require.NoError(t, err)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, agenttool.PathToolsCall, strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+session)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		require.Equal(t, http.StatusOK, out.Code, out.Body.String())
		assert.Contains(t, out.Body.String(), tc.content)
		assert.Equal(t, tc.hops, requests())
	}
}

func listeningPageFixture(t *testing.T) (*websearch.Service, func() []string) {
	t.Helper()

	var mu sync.Mutex
	var asked []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Host+r.URL.Path)
		mu.Unlock()

		switch r.URL.Path {
		case "/social":
			http.Redirect(w, r, "https://SUB.X.COM.:8443/forbidden", http.StatusFound)
		case "/voz":
			http.Redirect(w, r, "https://voz.vn/forbidden", http.StatusFound)
		case "/later":
			http.Redirect(w, r, "/social", http.StatusFound)
		case "/later-voz":
			http.Redirect(w, r, "/voz", http.StatusFound)
		case "/ordinary":
			http.Redirect(w, r, "/article", http.StatusFound)
		case "/also-ordinary":
			http.Redirect(w, r, "https://x.com.example.org/article", http.StatusFound)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.Header().Set("Content-Type", "text/markdown")
			if r.Host == "reader.example" {
				_, _ = io.WriteString(w, "Markdown Content:\n"+readerCopy)
			} else {
				_, _ = io.WriteString(w, "Direct article.")
			}
		}
	}))
	t.Cleanup(srv.Close)

	// Every HTTPS hostname terminates at the fixture, including the Jina endpoint.
	local, ok := srv.Client().Transport.(*http.Transport)
	require.True(t, ok)
	transport := local.Clone()
	dialer := &tls.Dialer{Config: transport.TLSClientConfig}
	transport.DialTLSContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}
	original := http.DefaultTransport
	http.DefaultTransport = transport
	defer func() { http.DefaultTransport = original }()

	return websearch.New(websearch.Config{JinaURL: "https://reader.example"}), func() []string {
		mu.Lock()
		defer mu.Unlock()

		hops := asked
		asked = nil

		return hops
	}
}
