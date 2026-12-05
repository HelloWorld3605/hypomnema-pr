package modelgateway_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func TestCompatibleProvidersAutoExposedAndRouted(t *testing.T) {
	t.Parallel()

	var (
		gotPath    string
		gotXAPIKey string
		gotAuth    string
		gotVersion string
		gotCustom  string
	)

	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotXAPIKey = r.Header.Get("X-Api-Key")
		gotAuth = r.Header.Get("Authorization")
		gotVersion = r.Header.Get("Anthropic-Version")
		gotCustom = r.Header.Get("X-Tenant")

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: message_start\n"+
			"data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-5\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n"+
			"event: content_block_start\n"+
			"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
			"event: content_block_delta\n"+
			"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n"+
			"event: content_block_stop\n"+
			"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n"+
			"event: message_delta\n"+
			"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"+
			"event: message_stop\n"+
			"data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer anthropicUpstream.Close()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock := platform.SystemClock{}
	orch := orchestration.New(db, clock, platform.NewID)

	_, err = orch.Profiles().ApplyProvider(t.Context(), "my-anth", fmt.Sprintf(`name: my-anth
kind: anthropic_compatible
base_url: %q
api_key_ref: "vault:anth-key"
custom_headers:
  X-Tenant: "acme"
models: ["claude-sonnet-4-5"]
`, anthropicUpstream.URL+"/v1"))
	require.NoError(t, err)

	toInfo := func(p profilestore.Provider) modelgateway.ProviderInfo {
		return modelgateway.ProviderInfo{
			Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef,
			APIType: p.APIType, CustomHeaders: p.CustomHeaders, Models: p.Models, Hidden: p.HiddenModels,
		}
	}

	svc := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return toInfo(p), nil
		},
		func(_ context.Context, ref string) (string, error) {
			if ref == "vault:anth-key" {
				return "secret-anth-123", nil
			}

			return "", fmt.Errorf("unknown secret %s", ref)
		},
	).WithKeyVault(testKeyVault(t, db)).WithAllowPrivateProviders(true).
		WithProviderList(func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
			ps, err := orch.Profiles().ListProviders(ctx)
			if err != nil {
				return nil, err
			}

			out := make([]modelgateway.ProviderInfo, 0, len(ps))
			for _, p := range ps {
				out = append(out, toInfo(p))
			}

			return out, nil
		})

	// Auto-exposed as <provider>/<model> without a gateway_models table row.
	listed, err := svc.ListModels(t.Context())
	require.NoError(t, err)

	var names []string
	for _, m := range listed {
		names = append(names, m.Name)
	}
	assert.Contains(t, names, "my-anth/claude-sonnet-4-5")

	_, keySecret, err := svc.AddKey(t.Context(), "test-key", []string{"*"}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	logger := platform.NewLogger(t.Output(), platform.LogConfig{}, "test")
	gwServer := modelgateway.NewServer(svc, logger, modelgateway.Config{})
	gwServer.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. /v1/chat/completions translates to Anthropic /messages with both auth headers + custom header.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/chat/completions",
		io.NopCloser(jsonReader(t, map[string]any{
			"model":    "my-anth/claude-sonnet-4-5",
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		})))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+keySecret)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Equal(t, "/v1/messages", gotPath)
	assert.Equal(t, "secret-anth-123", gotXAPIKey)
	assert.Equal(t, "Bearer secret-anth-123", gotAuth)
	assert.Equal(t, "2023-06-01", gotVersion)
	assert.Equal(t, "acme", gotCustom)
	assert.Contains(t, string(body), `"hello"`)

	// 2. /v1/messages passes through directly to /messages.
	gotPath, gotXAPIKey, gotAuth, gotVersion, gotCustom = "", "", "", "", ""
	msgReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/messages",
		io.NopCloser(jsonReader(t, map[string]any{
			"model":      "my-anth/claude-sonnet-4-5",
			"max_tokens": 16,
			"stream":     true,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		})))
	require.NoError(t, err)
	msgReq.Header.Set("X-Api-Key", keySecret)
	msgReq.Header.Set("Content-Type", "application/json")

	msgResp, err := http.DefaultClient.Do(msgReq)
	require.NoError(t, err)
	msgBody, _ := io.ReadAll(msgResp.Body)
	_ = msgResp.Body.Close()

	require.Equal(t, http.StatusOK, msgResp.StatusCode, string(msgBody))
	assert.Equal(t, "/v1/messages", gotPath)
	assert.Equal(t, "secret-anth-123", gotXAPIKey)
	assert.Equal(t, "Bearer secret-anth-123", gotAuth)
	assert.Equal(t, "2023-06-01", gotVersion)
	assert.Equal(t, "acme", gotCustom)
	assert.Contains(t, string(msgBody), `"text_delta"`)
}

func TestValidateAndDiscoverCompatibleProviders(t *testing.T) {
	t.Parallel()

	openaiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprint(w, `{"error":{"message":"invalid key"}}`)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = fmt.Fprint(w, `{"data":[{"id":"gpt-5"},{"id":"deepseek-v4"},{"id":"gpt-5"}]}`)
		case "/v1/chat/completions":
			_, _ = fmt.Fprint(w, `{"id":"c1","choices":[{"message":{"content":"ok"}}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer openaiMock.Close()

	anthFallbackMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "anth-secret" || r.Header.Get("Anthropic-Version") != "2023-06-01" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/messages":
			_, _ = fmt.Fprint(w, `{"id":"m1","content":[{"type":"text","text":"ok"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer anthFallbackMock.Close()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	providers := map[string]modelgateway.ProviderInfo{
		"oa": {
			Name: "oa", Kind: profilestore.ProviderOpenAICompatible,
			BaseURL: openaiMock.URL + "/v1", APIKeyRef: "vault:oa",
		},
	}

	strictSvc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(_ context.Context, name string) (modelgateway.ProviderInfo, error) {
			if p, ok := providers[name]; ok {
				return p, nil
			}
			return modelgateway.ProviderInfo{}, modelgateway.ErrNotFound
		},
		func(_ context.Context, ref string) (string, error) {
			if ref == "vault:oa" {
				return "good-key", nil
			}
			return "", fmt.Errorf("missing %s", ref)
		},
	)

	// SSRF guard blocks metadata and localhost by default.
	metaRes := strictSvc.ValidateCompatibleProvider(t.Context(), modelgateway.ValidateProviderRequest{
		Kind: profilestore.ProviderOpenAICompatible, BaseURL: "http://169.254.169.254/v1",
	})
	assert.False(t, metaRes.Valid)
	assert.Contains(t, metaRes.Error, "metadata")

	localRes := strictSvc.ValidateCompatibleProvider(t.Context(), modelgateway.ValidateProviderRequest{
		Kind: profilestore.ProviderOpenAICompatible, BaseURL: openaiMock.URL + "/v1", APIKey: "good-key",
	})
	assert.False(t, localRes.Valid)
	assert.Contains(t, localRes.Error, "blocked")

	// With private providers allowed (test/local), probes succeed.
	svc := strictSvc.WithAllowPrivateProviders(true)

	okRes := svc.ValidateCompatibleProvider(t.Context(), modelgateway.ValidateProviderRequest{
		Kind: profilestore.ProviderOpenAICompatible, BaseURL: openaiMock.URL + "/v1", APIKey: "good-key",
	})
	assert.True(t, okRes.Valid)
	assert.Equal(t, "chat_completions", okRes.Method)
	assert.Equal(t, 2, okRes.ModelsCount)

	badKeyRes := svc.ValidateCompatibleProvider(t.Context(), modelgateway.ValidateProviderRequest{
		Kind: profilestore.ProviderOpenAICompatible, BaseURL: openaiMock.URL + "/v1", APIKey: "wrong",
	})
	assert.False(t, badKeyRes.Valid)
	assert.Contains(t, badKeyRes.Error, "unauthorized")

	// Anthropic fallback to /messages when /models returns 404 and TestModel is provided.
	anthRes := svc.ValidateCompatibleProvider(t.Context(), modelgateway.ValidateProviderRequest{
		Kind: profilestore.ProviderAnthropicCompatible, BaseURL: anthFallbackMock.URL + "/v1",
		APIKey: "anth-secret", TestModel: "claude-sonnet-4-5",
	})
	assert.True(t, anthRes.Valid)
	assert.Equal(t, "messages", anthRes.Method)

	// DiscoverCompatibleModels returns deduplicated, sorted model IDs.
	discovered, err := svc.DiscoverCompatibleModels(t.Context(), "oa")
	require.NoError(t, err)
	assert.Equal(t, []string{"deepseek-v4", "gpt-5"}, discovered)
}

// Scenario (issue #2115): compatible-provider probes, discovery, and live inference refuse HTTP redirects without
// contacting the redirect target or leaking X-Api-Key/Authorization, and live inference blocks loopback/private
// addresses unless private providers are explicitly allowed.
func TestCompatibleProvidersBlockRedirectsAndPrivateInferenceByDefault(t *testing.T) {
	t.Parallel()

	var victimHits atomic.Int32
	victim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		victimHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer victim.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, victim.URL+"/exfil", http.StatusFound)
	}))
	defer redirector.Close()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	providers := map[string]modelgateway.ProviderInfo{
		"redir-anth": {
			Name: "redir-anth", Kind: profilestore.ProviderAnthropicCompatible,
			BaseURL: redirector.URL + "/v1", APIKeyRef: "vault:anth",
			Models: []string{"claude-sonnet-4-5"},
		},
		"local-oa": {
			Name: "local-oa", Kind: profilestore.ProviderOpenAICompatible,
			BaseURL: victim.URL + "/v1", APIKeyRef: "vault:oa",
			Models: []string{"gpt-5"},
		},
	}

	newSvc := func(allowPrivate bool) *modelgateway.Service {
		svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
			func(_ context.Context, name string) (modelgateway.ProviderInfo, error) {
				if p, ok := providers[name]; ok {
					return p, nil
				}
				return modelgateway.ProviderInfo{}, modelgateway.ErrNotFound
			},
			func(_ context.Context, _ string) (string, error) { return "super-secret-key", nil },
		).WithKeyVault(testKeyVault(t, db)).WithProviderList(func(_ context.Context) ([]modelgateway.ProviderInfo, error) {
			return []modelgateway.ProviderInfo{providers["redir-anth"], providers["local-oa"]}, nil
		})
		if allowPrivate {
			svc = svc.WithAllowPrivateProviders(true)
		}
		return svc
	}

	// 1. ValidateCompatibleProvider and DiscoverCompatibleModels do not follow 302 redirects or leak X-Api-Key.
	svc := newSvc(true)
	res := svc.ValidateCompatibleProvider(t.Context(), modelgateway.ValidateProviderRequest{
		Kind: profilestore.ProviderAnthropicCompatible, BaseURL: redirector.URL + "/v1", APIKey: "super-secret-key",
	})
	assert.False(t, res.Valid)
	assert.Contains(t, res.Error, "HTTP 302")
	assert.Zero(t, victimHits.Load(), "ValidateCompatibleProvider must not follow redirects")

	_, err = svc.DiscoverCompatibleModels(t.Context(), "redir-anth")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 302")
	assert.Zero(t, victimHits.Load(), "DiscoverCompatibleModels must not follow redirects")

	// 2. Live inference (/v1/messages) does not follow 302 redirects or leak X-Api-Key.
	_, keySecret, err := svc.AddKey(t.Context(), "redir-test", []string{"*"}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{}).Register(mux)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages",
		jsonReader(t, map[string]any{
			"model":      "redir-anth/claude-sonnet-4-5",
			"max_tokens": 8,
			"messages":   []map[string]string{{"role": "user", "content": "hi"}},
		}))
	req.Header.Set("X-Api-Key", keySecret)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusFound, rec.Code)
	assert.Zero(t, victimHits.Load(), "live inference must not follow redirects")

	// 3. Live inference blocks loopback/private compatible providers when private providers are not allowed.
	strictSvc := newSvc(false)
	strictMux := http.NewServeMux()
	modelgateway.NewServer(strictSvc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{}).Register(strictMux)

	strictReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions",
		jsonReader(t, map[string]any{
			"model":    "local-oa/gpt-5",
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		}))
	strictReq.Header.Set("Authorization", "Bearer "+keySecret)
	strictReq.Header.Set("Content-Type", "application/json")
	strictRec := httptest.NewRecorder()
	strictMux.ServeHTTP(strictRec, strictReq)

	assert.Equal(t, http.StatusBadGateway, strictRec.Code)
	assert.Zero(t, victimHits.Load(), "strict live inference must block loopback compatible providers")
}

func jsonReader(t *testing.T, v any) io.Reader {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return io.NopCloser(bytesReader(b))
}

func bytesReader(b []byte) io.Reader {
	return &byteSliceReader{b: b}
}

type byteSliceReader struct {
	b []byte
	i int
}

func (r *byteSliceReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}
