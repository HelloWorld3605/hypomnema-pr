package clientapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

type fakeCompatibleProviders struct {
	validateRes modelgateway.ValidateProviderResult
	lastReq     modelgateway.ValidateProviderRequest
	models      []string
	discoverErr error
}

func (f *fakeCompatibleProviders) ValidateCompatibleProvider(
	_ context.Context, req modelgateway.ValidateProviderRequest,
) modelgateway.ValidateProviderResult {
	f.lastReq = req
	return f.validateRes
}

func (f *fakeCompatibleProviders) DiscoverCompatibleModels(_ context.Context, _ string) ([]string, error) {
	if f.discoverErr != nil {
		return nil, f.discoverErr
	}
	return f.models, nil
}

func TestCompatibleProviderEndpoints(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	fake := &fakeCompatibleProviders{
		validateRes: modelgateway.ValidateProviderResult{Valid: true, Method: "chat_completions", ModelsCount: 3},
		models:      []string{"deepseek-v4", "gpt-5"},
	}
	w.srv.WithCompatibleProviders(fake)

	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("coord", bearertoken.Coordinator)
	ctx := t.Context()

	// Coordinator cannot call ValidateProvider or DiscoverProviderModels.
	valDenied, err := coord.ValidateProviderWithResponse(ctx, openapi.ValidateProviderRequest{
		Kind:    openapi.ValidateProviderRequestKindOpenaiCompatible,
		BaseUrl: "https://api.openai.com/v1",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, valDenied.StatusCode())

	discDenied, err := coord.DiscoverProviderModelsWithResponse(ctx, "my-oa")
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, discDenied.StatusCode())

	// Owner can validate a compatible provider.
	apiType := openapi.ValidateProviderRequestApiTypeResponses
	valResp, err := owner.ValidateProviderWithResponse(ctx, openapi.ValidateProviderRequest{
		Kind:    openapi.ValidateProviderRequestKindOpenaiCompatible,
		BaseUrl: "https://api.openai.com/v1",
		ApiType: &apiType,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, valResp.StatusCode(), string(valResp.Body))
	require.NotNil(t, valResp.JSON200)
	assert.True(t, valResp.JSON200.Valid)
	assert.Equal(t, "chat_completions", *valResp.JSON200.Method)
	assert.Equal(t, 3, *valResp.JSON200.ModelsCount)
	assert.Equal(t, "responses", fake.lastReq.APIType)

	// ApplyProvider blocks private/metadata URLs by default.
	ssrfResp, err := owner.ApplyProviderWithResponse(ctx, "bad-ssrf", openapi.Source{
		Source: "name: bad-ssrf\nkind: openai_compatible\nbase_url: http://169.254.169.254/v1\nmodels: [m1]\n",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, ssrfResp.StatusCode())

	localResp, err := owner.ApplyProviderWithResponse(ctx, "bad-local", openapi.Source{
		Source: "name: bad-local\nkind: openai_compatible\nbase_url: http://127.0.0.1:8080/v1\nmodels: [m1]\n",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, localResp.StatusCode())

	// Owner can save an anthropic_compatible provider with custom_headers.
	saved, err := owner.ApplyProviderWithResponse(ctx, "my-anth", openapi.Source{
		Source: "name: my-anth\nkind: anthropic_compatible\nbase_url: https://proxy.example/v1\n" +
			"api_key_ref: vault:anth\ncustom_headers:\n  X-Team: core\nmodels: [claude-sonnet-4-5]\n",
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, saved.StatusCode(), string(saved.Body))
	require.NotNil(t, saved.JSON200)
	assert.Equal(t, openapi.ProviderKindAnthropicCompatible, saved.JSON200.Kind)
	require.NotNil(t, saved.JSON200.CustomHeaders)
	assert.Equal(t, map[string]string{"X-Team": "core"}, *saved.JSON200.CustomHeaders)

	// Owner can discover models.
	discResp, err := owner.DiscoverProviderModelsWithResponse(ctx, "my-anth")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, discResp.StatusCode(), string(discResp.Body))
	require.NotNil(t, discResp.JSON200)
	assert.Equal(t, []string{"deepseek-v4", "gpt-5"}, discResp.JSON200.Models)
}
