package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

// Scenario: OpenRouter is a built-in provider (issue #1216), seeded by its migration as opencode-go is: the owner adds
// an OpenRouter API key as an account, a secret kept here as an OpenCode Go key is (9Router
// providers/registry/openrouter.js: one connection, its API key). Its chat models are not switched on: it lists none,
// and a list of models given to it is refused, so no profile, Bot or chain can name one (OmniRoute
// config/decisionsProviders.ts).
func TestOpenRouterIsAKeyedProviderWithoutChatModels(t *testing.T) {
	t.Parallel()

	s, _, _ := newTestService(t)

	p, err := s.Profiles().GetProvider(t.Context(), "openrouter")
	require.NoError(t, err, "the migration seeds the provider")
	assert.Equal(t, profilestore.ProviderOpenRouter, p.Kind)
	assert.Empty(t, p.Models)

	_, err = s.Profiles().ApplyProvider(t.Context(), "", "name: openrouter\nkind: openrouter\nmodels: [openai/gpt-6]\n")
	require.ErrorIs(t, err, ErrInvalid, "its chat models are not switched on")

	_, err = s.Profiles().AddProviderModels(t.Context(), "openrouter", []string{"openai/gpt-6"})
	require.ErrorIs(t, err, ErrInvalid)

	_, err = s.Profiles().ApplyProvider(t.Context(), "", "name: openrouter\nkind: openrouter\n")
	require.NoError(t, err, "the owner may apply it again as it is")

	a, err := s.AddTokenAccount(t.Context(), OpenRouterRuntime, "main", func(string) string { return "vault:x" })
	require.NoError(t, err)
	assert.Equal(t, OpenRouterRuntime, a.Runtime)
	assert.Equal(t, AccountActive, a.Status)
}
