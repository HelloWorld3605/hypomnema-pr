package clientapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// listingGatewayOver is gatewayOver given the world's providers to list, with the names the owner hid, as the control
// plane wires it (gatewayProviderList).
func listingGatewayOver(t *testing.T, svc *orchestration.Service) *modelgateway.Service {
	t.Helper()

	db, err := sqlite.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	return modelgateway.New(db, platform.SystemClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := svc.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{Name: p.Name, Kind: p.Kind, Models: p.Models, Hidden: p.HiddenModels}, nil
		}, func(context.Context, string) (string, error) { return "", nil }).
		WithProviderList(func(ctx context.Context) ([]modelgateway.ProviderInfo, error) {
			ps, err := svc.Profiles().ListProviders(ctx)
			if err != nil {
				return nil, err
			}

			out := make([]modelgateway.ProviderInfo, 0, len(ps))
			for _, p := range ps {
				out = append(out, modelgateway.ProviderInfo{
					Name: p.Name, Kind: p.Kind, Models: p.Models, Hidden: p.HiddenModels,
				})
			}

			return out, nil
		})
}

// Scenario (issue #1401): the owner hides Claude Haiku on the Models page. The provider lists it among its hidden
// names and still among its models; the pickers' list and the gateway's list mark it, the others not. A Bot and a
// profile may still be given it. A coordinator can neither hide nor show a model. Shown again, it is no longer
// marked; an unknown provider is 404.
func TestTheOwnerHidesAModelFromThePickers(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	w.srv.WithGatewayModels(listingGatewayOver(t, w.svc))

	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("pi", bearertoken.Coordinator)

	const provider, haiku = "claude-subscription", "claude-haiku-5-5"

	refused, err := coord.HideProviderModelWithResponse(ctx, provider, haiku)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	hid, err := owner.HideProviderModelWithResponse(ctx, provider, haiku)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, hid.StatusCode(), string(hid.Body))
	assert.Equal(t, []string{haiku}, hid.JSON200.HiddenModels)
	assert.Contains(t, hid.JSON200.Models, haiku)

	providers, err := owner.ListProvidersWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, providers.StatusCode(), string(providers.Body))

	for _, p := range providers.JSON200.Data {
		if p.Name == provider {
			assert.Equal(t, []string{haiku}, p.HiddenModels)
		} else {
			assert.NotNil(t, p.HiddenModels, "an empty list, never null")
			assert.Empty(t, p.HiddenModels, p.Name)
		}
	}

	models, err := owner.ListModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, models.StatusCode(), string(models.Body))

	marked := 0

	for _, m := range models.JSON200.Data {
		if m.Hidden {
			marked++

			assert.Equal(t, openapi.Model{Provider: provider, Name: haiku, Kind: "claude_subscription", Hidden: true}, m)
		}
	}

	assert.Equal(t, 1, marked, "the hidden model is listed, marked")

	gateway, err := owner.ListGatewayModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, gateway.StatusCode(), string(gateway.Body))

	for _, m := range gateway.JSON200.Data {
		assert.Equal(t, m.Name == provider+"/"+haiku, m.Hidden, m.Name)
	}

	bot, err := owner.CreateBotWithResponse(ctx, openapi.NewBot{
		Name: "notes", Settings: &openapi.BotSettings{Provider: ptr(provider), Model: ptr(haiku)},
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, bot.StatusCode(), string(bot.Body))

	profile, err := owner.ApplyProfileWithResponse(ctx, "quick", openapi.Source{
		Source: "name: quick\ndescription: d\nruntime: claude\nmodel: {provider: " + provider + ", name: " + haiku + "}\n",
	})
	require.NoError(t, err)
	require.Less(t, profile.StatusCode(), 300, string(profile.Body))

	shown, err := owner.ShowProviderModelWithResponse(ctx, provider, haiku)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, shown.StatusCode(), string(shown.Body))
	assert.Empty(t, shown.JSON200.HiddenModels)

	refused2, err := coord.ShowProviderModelWithResponse(ctx, provider, haiku)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused2.StatusCode())

	missing, err := owner.HideProviderModelWithResponse(ctx, "nobody", haiku)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, missing.StatusCode())
}

// Scenario: issue #1750. A Qoder model is listed by the full name Qoder's list gives it, in the models the pickers
// read and in the gateway's, as 9router-go's dashboard names it; a model whose vendor gives none has no full name.
func TestAQoderModelIsListedByItsFullName(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	w.srv.WithGatewayModels(listingGatewayOver(t, w.svc).WithServedName(
		func(_ context.Context, kind, upstream string) (string, bool) {
			names := map[string]string{"cmodel": "Cantus", "qmodel_38max": "Qwen3.8-Max"}
			name, ok := names[upstream]

			return name, ok && kind == "qoder"
		}))

	owner, _ := w.token("web", bearertoken.Owner)

	models, err := owner.ListModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, models.StatusCode(), string(models.Body))

	named := map[string]string{}
	for _, m := range models.JSON200.Data {
		if m.DisplayName != nil {
			named[m.Provider+"/"+m.Name] = *m.DisplayName
		}
	}

	assert.Equal(t, map[string]string{"qoder/cmodel": "Cantus", "qoder/qmodel_38max": "Qwen3.8-Max"}, named)

	gateway, err := owner.ListGatewayModelsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, gateway.StatusCode(), string(gateway.Body))

	served := map[string]string{}
	for _, m := range gateway.JSON200.Data {
		if m.DisplayName != nil {
			served[m.Name] = *m.DisplayName
		}
	}

	assert.Equal(t, map[string]string{"qoder/cmodel": "Cantus", "qoder/qmodel_38max": "Qwen3.8-Max"}, served)
}
