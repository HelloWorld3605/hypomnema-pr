package modelgateway_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// hiddenGateway is a gateway serving the built-in OpenCode Go provider, as newGoGateway's, that is also given its list
// of providers with the names the owner hid, as the control plane wires it (gatewayProviderList).
type hiddenGateway struct {
	chatGateway

	profiles *profilestore.Store
}

func newHiddenGateway(t *testing.T, backend *goBackend) hiddenGateway {
	t.Helper()

	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	_, err = orch.Profiles().ApplyProvider(t.Context(), "",
		"name: opencode-go\nkind: opencode_go\nmodels: [glm-5.3, minimax-m3, gpt-6-luna]\n")
	require.NoError(t, err)

	info := func(p profilestore.Provider) modelgateway.ProviderInfo {
		return modelgateway.ProviderInfo{
			Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			Hidden: p.HiddenModels,
		}
	}

	svc := modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return info(p), nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).
		WithServedWire(func(_ context.Context, kind, upstream string) (string, bool) {
			wire, ok := goWires[upstream]

			return wire, ok && kind == profilestore.ProviderOpenCodeGo
		}).
		WithProviderList(func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
			providers, err := orch.Profiles().ListProviders(ctx)
			if err != nil {
				return nil, err
			}

			out := make([]modelgateway.ProviderInfo, 0, len(providers))
			for _, p := range providers {
				out = append(out, info(p))
			}

			return out, nil
		})

	_, key, err := svc.AddKey(t.Context(), "laptop", []string{modelgateway.AllModels}, nil)
	require.NoError(t, err)

	mux := http.NewServeMux()
	modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{Subscriptions: &accounts{}, OpenCodeGoBaseURL: backend.URL}).Register(mux)

	return hiddenGateway{chatGateway: chatGateway{db: db, svc: svc, mux: mux, key: key}, profiles: orch.Profiles()}
}

// listed is what GET /v1/models answers a key, by name.
func (g hiddenGateway) listed(t *testing.T, key string) []string {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+key)

	rec := httptest.NewRecorder()
	g.mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}

	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))

	names := make([]string, 0, len(list.Data))
	for _, m := range list.Data {
		names = append(names, m.ID)
	}

	return names
}

// Scenario (issue #1401): the owner hides OpenCode Go's GLM from the Models page. GET /v1/models no longer lists it,
// to a key that may call every model or to one made for it alone, and the gateway's own list marks it. Hiding changes
// no routing: the laptop's key, a key made for GLM, a worker's key of a profile that names it and a Bot's chat key
// are each still served. After Go's model list is read again it stays hidden, and shown again it is listed again.
func TestAHiddenModelIsNotListedAndIsStillServed(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	backend := newGoBackend(t, stream(
		"data: "+`{"choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`+"\n\n",
		"data: [DONE]\n\n"))
	g := newHiddenGateway(t, backend)
	const glm = "opencode-go/glm-5.3"

	require.Contains(t, g.listed(t, g.key), glm)

	_, err := g.profiles.HideModel(ctx, "opencode-go", "glm-5.3")
	require.NoError(t, err)

	assert.NotContains(t, g.listed(t, g.key), glm)
	assert.Contains(t, g.listed(t, g.key), "opencode-go/minimax-m3", "only the hidden one is left out")

	all, err := g.svc.ListModels(ctx)
	require.NoError(t, err)

	for _, m := range all {
		assert.Equal(t, m.Name == glm, m.Hidden, m.Name)
	}

	_, only, err := g.svc.AddKey(ctx, "glm-only", []string{glm}, nil)
	require.NoError(t, err)
	assert.Empty(t, g.listed(t, only), "a key made for the hidden model does not list it either")

	worker, err := g.svc.AddDispatchKey(ctx, "dsp_1", glm)
	require.NoError(t, err)

	g.chat(t, "cht_bot", "")
	_, bot, err := g.svc.AddChatKey(ctx, "cht_bot", "", glm)
	require.NoError(t, err)

	for name, key := range map[string]string{
		"the laptop's key": g.key, "a key for the model": only, "a profile's worker": worker, "a Bot's chat": bot,
	} {
		status, _, body := g.call(t, key, fmt.Sprintf(askGo, "glm-5.3"))
		assert.Equal(t, http.StatusOK, status, "%s: %s", name, body)
	}

	// Go's list read again, without GLM and then with it: it comes back hidden.
	_, _, err = g.profiles.SetProviderModels(ctx, "opencode-go", []string{"minimax-m3", "gpt-6-luna"})
	require.NoError(t, err)
	_, err = g.profiles.AddProviderModels(ctx, "opencode-go", []string{"glm-5.3"})
	require.NoError(t, err)
	assert.NotContains(t, g.listed(t, g.key), glm)

	_, err = g.profiles.ShowModel(ctx, "opencode-go", "glm-5.3")
	require.NoError(t, err)
	assert.Contains(t, g.listed(t, g.key), glm)
}

// Scenario (issue #1401): a name made in the gateway's table is never hidden, even when it is a hidden model's own
// "<provider>/<model>": it is the owner's on purpose, and the table has no hide of its own.
func TestATableModelIsNeverHidden(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	g := newHiddenGateway(t, newGoBackend(t, plain(http.StatusOK, answer)))

	_, err := g.svc.ApplyModel(ctx, "name: glm\ntargets: [{provider: opencode-go, model: glm-5.3}]\n")
	require.NoError(t, err)
	_, err = g.svc.ApplyModel(ctx,
		"name: opencode-go/minimax-m3\ntargets: [{provider: opencode-go, model: minimax-m3}]\n")
	require.NoError(t, err)

	for _, m := range []string{"glm-5.3", "minimax-m3"} {
		_, err = g.profiles.HideModel(ctx, "opencode-go", m)
		require.NoError(t, err)
	}

	listed := g.listed(t, g.key)
	assert.Contains(t, listed, "glm")
	assert.Contains(t, listed, "opencode-go/minimax-m3")
	assert.NotContains(t, listed, "opencode-go/glm-5.3")
}
