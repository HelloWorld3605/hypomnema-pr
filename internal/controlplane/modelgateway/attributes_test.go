package modelgateway_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

func ptr[T any](v T) *T { return &v }

// Scenario: the owner serves the Codex subscription's model under a public
// name and sets nothing (issue #367). Its window is the one Codex itself
// gives the model, smaller than the API's that models.dev gives, past which
// the subscription refuses a request. Its largest output, inputs, reasoning
// and effort levels come from models.dev, with the effort levels
// the gateway gives Codex as levels of their own: max is sent as xhigh, so it
// is not one.
func TestAModelThatSetsNothingHasWhatModelsDevSays(t *testing.T) {
	t.Parallel()

	g := newGateway(t)

	m, err := g.ApplyModel(t.Context(), "name: sol\ntargets: [{provider: codex-subscription, model: gpt-6.1-sol}]\n")
	require.NoError(t, err)

	got, err := g.Resolve(t.Context(), m)
	require.NoError(t, err)

	seed, ok := prices.Find("codex_subscription", "gpt-6.1-sol")
	require.True(t, ok)

	assert.Equal(t, modelgateway.Value[int64]{Value: ptr(modelgateway.MaxContextWindow), Source: modelgateway.SourceCodex,
		ModelsDev: seed.Context}, got.ContextWindow)
	assert.Greater(t, *seed.Context, int64(500000), "models.dev gives the API's window")
	assert.Equal(t, modelgateway.SourceModelsDev, got.MaxOutput.Source)
	assert.Equal(t, seed.MaxOutput, got.MaxOutput.Value)
	assert.Equal(t, &[]string{"text", "image"}, got.Input.Value)
	assert.Equal(t, ptr(true), got.Reasoning.Value)
	require.NotNil(t, got.Efforts.Value)
	assert.Contains(t, seed.Efforts, "max")
	assert.NotContains(t, *got.Efforts.Value, "max", "the gateway sends Codex max as xhigh")
	assert.Contains(t, *got.Efforts.Value, "xhigh")
	require.NotNil(t, got.Price, "its price is the one its usage is counted at")
	assert.Equal(t, "gpt-6.1-sol", got.Price.Model)
}

// Scenario (issues #795, #809): every model Codex lists at rust-v0.169.1,
// served from the subscription, has the window Codex's list gives it, and a
// model it does not list the default 272,000; the gpt-6.2 ones have
// models.dev's price.
func TestTheCodexModelsHaveCodexsWindow(t *testing.T) {
	t.Parallel()

	g := newSubscriptionGateway(t)

	// From codex-rs/models-manager/models.json at rust-v0.169.1, each slug's context_window, capped at MaxContextWindow (issue #1930).
	windows := map[string]int64{
		"gpt-6.2-sol": 400000, "gpt-6.2-astra": 272000, "gpt-6-astra": 272000, "gpt-6.1-sol": 400000,
		"gpt-6.1-terra": 400000, "gpt-6-sol": 272000, "gpt-6-luna": 272000, "gpt-5.6-sol": 272000,
		"gpt-5.6-terra": 272000, "gpt-5.6-luna": 272000, "gpt-daybreak-blue-latest": 272000,
		"gpt-daybreak-red-latest": 372000, "gpt-5.5": 272000, "codex-auto-review": 272000,
		"a-model-codex-does-not-list": 272000,
	}

	for model, window := range windows {
		t.Run(model, func(t *testing.T) {
			t.Parallel()

			got, err := g.Resolve(t.Context(), modelgateway.Model{Name: "codex-subscription/" + model,
				Targets: []modelgateway.Target{{Provider: "codex-subscription", UpstreamModel: model}}})
			require.NoError(t, err)

			require.NotNil(t, got.ContextWindow.Value)
			assert.Equal(t, window, *got.ContextWindow.Value)
			assert.Equal(t, modelgateway.SourceCodex, got.ContextWindow.Source)
		})
	}

	for _, model := range []string{"gpt-6.2-sol", "gpt-6.2-astra"} {
		got, err := g.Resolve(t.Context(), modelgateway.Model{Name: "codex-subscription/" + model,
			Targets: []modelgateway.Target{{Provider: "codex-subscription", UpstreamModel: model}}})
		require.NoError(t, err)
		require.NotNil(t, got.Price, model)
		assert.Equal(t, model, got.Price.Model)
	}

	sol, ok := prices.Find("codex_subscription", "gpt-6.2-sol")
	require.True(t, ok)
	require.NotNil(t, sol.Input)
	assert.Equal(t, int64(2_000_000), *sol.Input, "two dollars a million input tokens, as models.dev says")

	astra, ok := prices.Find("codex_subscription", "gpt-6.2-astra")
	require.True(t, ok)
	require.NotNil(t, astra.Output)
	assert.Equal(t, int64(40_000_000), *astra.Output, "forty dollars a million output tokens")
}

// Scenario: the owner sets a smaller window and text only on the model, on
// the Models page: those win, models.dev's stay beside them, and what is not
// set still comes from models.dev. Taken out again, they come from models.dev.
// The rest of the YAML stays as it was.
func TestAValueSetOnTheModelWins(t *testing.T) {
	t.Parallel()

	g := newGateway(t)

	_, err := g.ApplyModel(t.Context(),
		"name: sol # the owner's\ntargets: [{provider: codex-subscription, model: gpt-6.1-sol}]\n")
	require.NoError(t, err)

	m, err := g.SetAttributes(t.Context(), "sol", modelgateway.Attributes{
		ContextWindow: ptr[int64](200_000), Input: []string{"text"}, Efforts: []string{"low", "high"},
	})
	require.NoError(t, err)
	assert.Equal(t, []modelgateway.Target{{Provider: "codex-subscription", UpstreamModel: "gpt-6.1-sol"}}, m.Targets)
	assert.Contains(t, m.Source, "# the owner's")
	assert.Contains(t, m.Source, "context_window: 200000")

	got, err := g.Resolve(t.Context(), m)
	require.NoError(t, err)

	seed, _ := prices.Find("codex_subscription", "gpt-6.1-sol")
	assert.Equal(t, modelgateway.Value[int64]{Value: ptr[int64](200_000), Source: modelgateway.SourceSet,
		ModelsDev: seed.Context}, got.ContextWindow)
	assert.Equal(t, modelgateway.Value[[]string]{Value: &[]string{"text"}, Source: modelgateway.SourceSet,
		ModelsDev: &[]string{"text", "image"}}, got.Input)
	assert.Equal(t, &[]string{"low", "high"}, got.Efforts.Value)
	assert.Equal(t, modelgateway.SourceModelsDev, got.MaxOutput.Source, "what is not set comes from models.dev")

	listed, err := g.ListModels(t.Context())
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, ptr[int64](200_000), listed[0].Attributes.ContextWindow, "the YAML is the one home")

	m, err = g.SetAttributes(t.Context(), "sol", modelgateway.Attributes{})
	require.NoError(t, err)
	assert.NotContains(t, m.Source, "context_window")

	got, err = g.Resolve(t.Context(), m)
	require.NoError(t, err)
	assert.Equal(t, modelgateway.SourceCodex, got.ContextWindow.Source, "taken out, it is Codex's again")

	_, err = g.SetAttributes(t.Context(), "missing", modelgateway.Attributes{})
	require.ErrorIs(t, err, modelgateway.ErrNotFound)
}

// Scenario: a model models.dev does not know, served by an OpenAI-compatible
// provider, has its attributes unknown and no price; one set in its YAML is
// known. A value it cannot have, or an effort level the first target's
// provider does not take, is refused.
func TestAModelModelsDevDoesNotKnowIsUnknown(t *testing.T) {
	t.Parallel()

	g := newGateway(t)

	m, err := g.ApplyModel(t.Context(), "name: small\ntargets: [{provider: router, model: small}]\n")
	require.NoError(t, err)

	got, err := g.Resolve(t.Context(), m)
	require.NoError(t, err)
	assert.Equal(t, modelgateway.Resolved{
		ContextWindow: modelgateway.Value[int64]{Source: modelgateway.SourceUnknown},
		MaxOutput:     modelgateway.Value[int64]{Source: modelgateway.SourceUnknown},
		Input:         modelgateway.Value[[]string]{Source: modelgateway.SourceUnknown},
		Reasoning:     modelgateway.Value[bool]{Source: modelgateway.SourceUnknown},
		Efforts:       modelgateway.Value[[]string]{Source: modelgateway.SourceUnknown},
	}, got)

	m, err = g.ApplyModel(t.Context(), "name: small\ntargets: [{provider: router, model: small}]\n"+
		"context_window: 32768\nreasoning: true\nefforts: [low, medium, high, max]\n")
	require.NoError(t, err)

	got, err = g.Resolve(t.Context(), m)
	require.NoError(t, err)
	assert.Equal(t, modelgateway.Value[int64]{Value: ptr[int64](32768), Source: modelgateway.SourceSet},
		got.ContextWindow)
	assert.Equal(t, modelgateway.Value[bool]{Value: ptr(true), Source: modelgateway.SourceSet}, got.Reasoning)

	for name, attrs := range map[string]string{
		"a window of none":              "context_window: 0\n",
		"an input the gateway lacks":    "input: [text, audio]\n",
		"an effort that is not one":     "efforts: [turbo]\n",
		"an effort Claude is not given": "efforts: [minimal]\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := g.ApplyModel(t.Context(),
				"name: m\ntargets: [{provider: claude-subscription, model: claude-sonnet-5-5}]\n"+attrs)
			require.ErrorIs(t, err, modelgateway.ErrInvalid)
		})
	}
}

// Scenario: the owner serves Antigravity's claude-sonnet-4-6 as
// claude-sonnet (issue #399). Its window and largest output are the ones the
// subscription serves, from CLIProxyAPI's registry, smaller than the API's
// that models.dev gives, which stays beside them; one set on the model wins.
func TestAnAntigravityModelHasTheSubscriptionsWindow(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// The account is served claude-sonnet-4-6, as the owner's is on zm.
	g := modelgateway.New(db, fixedClock{}, platform.NewID,
		func(context.Context, string) (modelgateway.ProviderInfo, error) {
			return modelgateway.ProviderInfo{
				Name: "antigravity-subscription", Kind: "antigravity_subscription", Models: []string{"claude-sonnet-4-6"},
			}, nil
		}, func(context.Context, string) (string, error) { return "", nil })

	m, err := g.ApplyModel(t.Context(),
		"name: claude-sonnet\ntargets: [{provider: antigravity-subscription, model: claude-sonnet-4-6}]\n")
	require.NoError(t, err)

	got, err := g.Resolve(t.Context(), m)
	require.NoError(t, err)

	seed, ok := prices.Find("antigravity_subscription", "claude-sonnet-4-6")
	require.True(t, ok)
	require.NotNil(t, seed.Context)
	assert.Greater(t, *seed.Context, int64(200000), "models.dev gives the API's window")

	assert.Equal(t, modelgateway.Value[int64]{Value: ptr[int64](200000), Source: modelgateway.SourceAntigravity,
		ModelsDev: seed.Context}, got.ContextWindow)
	assert.Equal(t, modelgateway.Value[int64]{Value: ptr[int64](64000), Source: modelgateway.SourceAntigravity,
		ModelsDev: seed.MaxOutput}, got.MaxOutput)

	m, err = g.SetAttributes(t.Context(), "claude-sonnet", modelgateway.Attributes{ContextWindow: ptr[int64](100000)})
	require.NoError(t, err)

	got, err = g.Resolve(t.Context(), m)
	require.NoError(t, err)
	assert.Equal(t, modelgateway.SourceSet, got.ContextWindow.Source)
	assert.Equal(t, modelgateway.SourceAntigravity, got.MaxOutput.Source)
}

// With no live list, subscription models use their route's published limits.
// Antigravity's effort names share limits and take the base model's price (#1502); -sonar has no price yet (#1402).
func TestSubscriptionLimitsWithoutUsableAccounts(t *testing.T) {
	t.Parallel()

	const (
		antigravity       = "antigravity-subscription"
		antigravitySource = modelgateway.SourceAntigravity
		unknown           = modelgateway.SourceUnknown
	)
	g := newSubscriptionGateway(t)

	for _, family := range []struct {
		provider, base string
		variants       []string
		window, output int64
		source         modelgateway.Source
	}{
		{antigravity, "claude-opus-5-5", []string{"-low", "-medium"}, 400000, 128000, antigravitySource},
		{antigravity, "claude-sonnet-5-5", []string{"-low", "-medium"}, 400000, 128000, antigravitySource},
		{antigravity, "gemini-3.8-flash", []string{"-low", "-medium", "-tiered"},
			400000, 65536, antigravitySource},
		{antigravity, "gemini-4-argon", []string{"-low", "-medium", "-high"}, 400000, 65536, antigravitySource},
		{antigravity, "gemini-4-carbon", []string{"-low", "-medium", "-high"}, 400000, 65536, antigravitySource},
		{antigravity, "gemini-4-hydrogen",
			[]string{"-low", "-medium", "-high", "-xhigh", "-sonar", "-tiered-high", "-tiered-xhigh"},
			400000, 65536, antigravitySource},
		{antigravity, "gemini-4-neon", []string{"-low", "-medium", "-high", "-xhigh"}, 400000, 65536, antigravitySource},
		{antigravity, "gemini-4-neon-unlisted-low", []string{""}, 0, 0, unknown},
	} {
		for _, variant := range family.variants {
			upstream := family.base + variant
			t.Run(upstream, func(t *testing.T) {
				t.Parallel()

				got, err := g.Resolve(t.Context(), modelgateway.Model{
					Name:    family.provider + "/" + upstream,
					Targets: []modelgateway.Target{{Provider: family.provider, UpstreamModel: upstream}},
				})
				require.NoError(t, err)

				assert.Equal(t, family.source, got.ContextWindow.Source)
				assert.Equal(t, family.source, got.MaxOutput.Source)
				if family.source == unknown {
					assert.Nil(t, got.ContextWindow.Value)
					assert.Nil(t, got.MaxOutput.Value)
				} else {
					assert.Equal(t, ptr(family.window), got.ContextWindow.Value)
					assert.Equal(t, ptr(family.output), got.MaxOutput.Value)
				}

				switch upstream {
				case "gemini-4-hydrogen-sonar", "gemini-4-neon-unlisted-low":
					assert.Nil(t, got.Price)
				default:
					if family.provider == antigravity {
						require.NotNil(t, got.Price)
						assert.Equal(t, family.base, got.Price.Model)
					}
				}
			})
		}
	}
}

// Scenario: the Models dialog lists every model with its attributes (issue #1582). ResolveAll gives each model what
// Resolve gives it, in their order, a model of a provider that is gone and one with no target included, and reads
// each provider once for the whole list.
func TestResolveAllGivesWhatResolveGivesReadingEachProviderOnce(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	_, err = orch.Profiles().ApplyProvider(ctx, "", "name: router\nkind: openai_compatible\n"+
		"base_url: https://router.example/v1\napi_key_ref: vault:router\nmodels: [small]\n")
	require.NoError(t, err)

	reads := map[string]int{}
	g := modelgateway.New(db, fixedClock{}, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			reads[name]++

			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{Name: p.Name, Kind: p.Kind}, nil
		}, func(context.Context, string) (string, error) { return "", nil })

	target := func(provider, model string) []modelgateway.Target {
		return []modelgateway.Target{{Provider: provider, UpstreamModel: model}}
	}
	models := []modelgateway.Model{
		{Name: "sol", Targets: target("codex-subscription", "gpt-6.1-sol")},
		{Name: "small", Targets: target("router", "small")},
		{Name: "astra", Targets: target("codex-subscription", "gpt-6.2-astra"),
			Attributes: modelgateway.Attributes{ContextWindow: ptr(int64(1000))}},
		{Name: "gone", Targets: target("gone", "x")},
		{Name: "again", Targets: target("gone", "y")},
		{Name: "nowhere"},
	}

	want := make([]modelgateway.Resolved, 0, len(models))
	for _, m := range models {
		r, err := g.Resolve(ctx, m)
		require.NoError(t, err)
		want = append(want, r)
	}
	clear(reads)

	got, err := g.ResolveAll(ctx, models)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, map[string]int{"codex-subscription": 1, "router": 1, "gone": 1}, reads)
}

// Scenario (issue #1930; owner 2026-12-04): any resolved context window above
// 400,000 tokens is capped at 400,000 for both Bots and Workers, while models
// with smaller windows (128k, 200k, 272k, 372k) keep their real smaller window.
func TestContextWindowCappedAt400kWithoutInflatingSmallerWindows(t *testing.T) {
	t.Parallel()

	g := newSubscriptionGateway(t)

	cases := []struct {
		name  string
		model modelgateway.Model
		want  int64
	}{
		{
			name: "claude 1M models.dev capped at 400k",
			model: modelgateway.Model{
				Name:    "claude-subscription/claude-opus-5-5",
				Targets: []modelgateway.Target{{Provider: "claude-subscription", UpstreamModel: "claude-opus-5-5"}},
			},
			want: 400_000,
		},
		{
			name: "codex 500k capped at 400k",
			model: modelgateway.Model{
				Name:    "codex-subscription/gpt-6.1-sol",
				Targets: []modelgateway.Target{{Provider: "codex-subscription", UpstreamModel: "gpt-6.1-sol"}},
			},
			want: 400_000,
		},
		{
			name: "codex 272k kept as 272k",
			model: modelgateway.Model{
				Name:    "codex-subscription/gpt-6.2-astra",
				Targets: []modelgateway.Target{{Provider: "codex-subscription", UpstreamModel: "gpt-6.2-astra"}},
			},
			want: 272_000,
		},
		{
			name: "antigravity 200k kept as 200k",
			model: modelgateway.Model{
				Name:    "antigravity-subscription/claude-sonnet-4-6",
				Targets: []modelgateway.Target{{Provider: "antigravity-subscription", UpstreamModel: "claude-sonnet-4-6"}},
			},
			want: 200_000,
		},
		{
			name: "YAML override 1M capped at 400k",
			model: modelgateway.Model{
				Name:       "custom-1m",
				Attributes: modelgateway.Attributes{ContextWindow: ptr[int64](1_000_000)},
			},
			want: 400_000,
		},
		{
			name: "YAML override 128k kept as 128k",
			model: modelgateway.Model{
				Name:       "custom-128k",
				Attributes: modelgateway.Attributes{ContextWindow: ptr[int64](128_000)},
			},
			want: 128_000,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := g.Resolve(t.Context(), tc.model)
			require.NoError(t, err)
			require.NotNil(t, got.ContextWindow.Value)
			assert.Equal(t, tc.want, *got.ContextWindow.Value)
		})
	}
}
