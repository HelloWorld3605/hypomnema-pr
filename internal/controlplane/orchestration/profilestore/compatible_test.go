package profilestore_test

import (
	"fmt"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

func TestCompatibleURLNormalization(t *testing.T) {
	t.Parallel()

	oa := profilestore.ProviderOpenAICompatible
	anth := profilestore.ProviderAnthropicCompatible

	t.Run("NormalizeCompatibleBaseURL", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			kind string
			in   string
			want string
		}{
			{oa, "https://api.example.com/v1/", "https://api.example.com/v1"},
			{oa, "https://api.example.com/v1/chat/completions", "https://api.example.com/v1"},
			{oa, "https://api.example.com/v1/responses", "https://api.example.com/v1"},
			{oa, "https://api.example.com/v1/v1/", "https://api.example.com/v1"},
			{anth, "https://claude-proxy.example/v1/messages?beta=true", "https://claude-proxy.example/v1"},
			{anth, "https://claude-proxy.example/v1/", "https://claude-proxy.example/v1"},
		}

		for _, tc := range cases {
			assert.Equal(t, tc.want, profilestore.NormalizeCompatibleBaseURL(tc.kind, tc.in), tc.in)
		}
	})

	t.Run("CompatibleLaneURL", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			kind    string
			apiType string
			in      string
			want    string
		}{
			{oa, "chat", "https://api.openai.com", "https://api.openai.com/v1/chat/completions"},
			{oa, "chat", "https://api.openai.com/v1", "https://api.openai.com/v1/chat/completions"},
			{oa, "chat", "https://api.openai.com/v1/v1", "https://api.openai.com/v1/chat/completions"},
			{oa, "chat", "https://api.openai.com/v1/chat/completions", "https://api.openai.com/v1/chat/completions"},
			{oa, "responses", "https://api.openai.com/v1", "https://api.openai.com/v1/responses"},
			{oa, "responses", "https://api.openai.com", "https://api.openai.com/v1/responses"},
			{anth, "", "https://api.anthropic.com", "https://api.anthropic.com/v1/messages"},
			{anth, "", "https://api.anthropic.com/v1", "https://api.anthropic.com/v1/messages"},
			{anth, "", "https://proxy.example/custom/messages", "https://proxy.example/custom/messages"},
		}

		for _, tc := range cases {
			assert.Equal(t, tc.want, profilestore.CompatibleLaneURL(tc.kind, tc.apiType, tc.in), tc.in)
		}
	})

	t.Run("CompatibleModelsURL", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, "https://api.openai.com/v1/models",
			profilestore.CompatibleModelsURL(oa, "https://api.openai.com"))
		assert.Equal(t, "https://api.openai.com/v1/models",
			profilestore.CompatibleModelsURL(oa, "https://api.openai.com/v1/chat/completions"))
		assert.Equal(t, "https://proxy.example/v1/models",
			profilestore.CompatibleModelsURL(anth, "https://proxy.example/v1/messages"))
	})

	t.Run("IsOfficialAnthropicBaseURL", func(t *testing.T) {
		t.Parallel()

		assert.True(t, profilestore.IsOfficialAnthropicBaseURL("https://api.anthropic.com/v1"))
		assert.True(t, profilestore.IsOfficialAnthropicBaseURL("https://API.ANTHROPIC.COM/v1"))
		assert.False(t, profilestore.IsOfficialAnthropicBaseURL("https://proxy.example/v1"))
	})
}

func TestCustomHeaderValidationAndSanitization(t *testing.T) {
	t.Parallel()

	for _, blocked := range profilestore.BlockedCustomHeaders {
		err := profilestore.ValidateCustomHeaders(map[string]string{blocked: "val"})
		require.ErrorIs(t, err, storeerr.ErrInvalid, "blocked header %s", blocked)
	}

	require.ErrorIs(t,
		profilestore.ValidateCustomHeaders(map[string]string{"Authorization": "Bearer x"}),
		storeerr.ErrInvalid)
	require.ErrorIs(t,
		profilestore.ValidateCustomHeaders(map[string]string{"X-Test": "a\r\nb"}),
		storeerr.ErrInvalid)
	require.ErrorIs(t,
		profilestore.ValidateCustomHeaders(map[string]string{"X-Test": "a\x00b"}),
		storeerr.ErrInvalid)
	require.ErrorIs(t,
		profilestore.ValidateCustomHeaders(map[string]string{"X-Dup": "1", "x-dup": "2"}),
		storeerr.ErrInvalid)

	tooMany := make(map[string]string, profilestore.MaxCustomHeaders+1)
	for i := range profilestore.MaxCustomHeaders + 1 {
		tooMany[fmt.Sprintf("X-H-%d", i)] = "v"
	}
	require.ErrorIs(t, profilestore.ValidateCustomHeaders(tooMany), storeerr.ErrInvalid)

	validHeaders := map[string]string{"X-Org": "acme", "HTTP-Referer": "https://app.example"}
	require.NoError(t, profilestore.ValidateCustomHeaders(validHeaders))

	sanitized := profilestore.SanitizeCustomHeaders(map[string]string{
		"X-Org":         "acme",
		"Authorization": "Bearer evil",
		"X-Bad":         "bad\nvalue",
		"Cookie":        "s=1",
	})
	assert.Equal(t, map[string]string{"X-Org": "acme"}, sanitized)
}

func TestSSRFGuard(t *testing.T) {
	t.Parallel()

	metadataURLs := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://100.100.100.200/latest/",
		"http://[fd00:ec2::254]/v1",
		"http://metadata.google.internal/computeMetadata/v1",
		"http://169.254.10.20/v1",
	}
	for _, u := range metadataURLs {
		require.ErrorIs(t, profilestore.ValidateProviderURL(u, false), storeerr.ErrInvalid, "strict: %s", u)
		require.ErrorIs(t, profilestore.ValidateProviderURL(u, true), storeerr.ErrInvalid, "allowPrivate: %s", u)
	}

	privateURLs := []string{
		"http://127.0.0.1:8080/v1",
		"http://localhost:11434/v1",
		"http://10.0.0.5/v1",
		"http://172.16.1.2/v1",
		"http://192.168.1.10/v1",
	}
	for _, u := range privateURLs {
		require.ErrorIs(t, profilestore.ValidateProviderURL(u, false), storeerr.ErrInvalid, "strict: %s", u)
		require.NoError(t, profilestore.ValidateProviderURL(u, true), "allowPrivate permits: %s", u)
	}

	require.NoError(t, profilestore.ValidateProviderURL("https://api.openai.com/v1", false))
	require.ErrorIs(t, profilestore.CheckBlockedIP(netip.MustParseAddr("169.254.169.254"), true), storeerr.ErrInvalid)
	require.NoError(t, profilestore.CheckBlockedIP(netip.MustParseAddr("1.1.1.1"), false))
}

func TestApplyCompatibleProviders(t *testing.T) {
	t.Parallel()

	s := newSeedStore(t)
	ctx := t.Context()

	p, err := s.ApplyProvider(ctx, "my-claude-proxy", `name: my-claude-proxy
kind: anthropic_compatible
base_url: "https://proxy.example/v1/messages"
api_key_ref: "vault:claude-proxy"
custom_headers:
  X-Tenant: "team-a"
models: ["claude-sonnet-4-5"]
`)
	require.NoError(t, err)
	assert.Equal(t, profilestore.ProviderAnthropicCompatible, p.Kind)
	assert.Equal(t, "https://proxy.example/v1", p.BaseURL)
	assert.Equal(t, map[string]string{"X-Tenant": "team-a"}, p.CustomHeaders)

	p2, err := s.ApplyProvider(ctx, "my-openai", `name: my-openai
kind: openai_compatible
api_type: responses
base_url: "https://api.example.com/v1/"
api_key_ref: "vault:openai-key"
models: ["gpt-5"]
`)
	require.NoError(t, err)
	assert.Equal(t, profilestore.APITypeResponses, p2.APIType)
	assert.Equal(t, "https://api.example.com/v1", p2.BaseURL)

	// Rejects api_type on anthropic_compatible
	_, err = s.ApplyProvider(ctx, "bad-api-type", `name: bad-api-type
kind: anthropic_compatible
api_type: responses
models: ["m1"]
`)
	require.ErrorIs(t, err, storeerr.ErrInvalid)

	// Rejects blocked custom headers
	_, err = s.ApplyProvider(ctx, "bad-hdr", `name: bad-hdr
kind: openai_compatible
custom_headers:
  Authorization: "Bearer nope"
models: ["m1"]
`)
	require.ErrorIs(t, err, storeerr.ErrInvalid)

	// Rejects cloud metadata URL
	_, err = s.ApplyProvider(ctx, "bad-ssrf", `name: bad-ssrf
kind: openai_compatible
base_url: "http://169.254.169.254/v1"
models: ["m1"]
`)
	require.ErrorIs(t, err, storeerr.ErrInvalid)
}
