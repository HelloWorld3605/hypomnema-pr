package profilestore_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// effortStore is a seeded store whose providers offer the models the routings below name.
func effortStore(t *testing.T) *profilestore.Store {
	t.Helper()
	s := newSeedStore(t)
	for provider, models := range map[string][]string{
		"codex-subscription":       {"gpt-6.2-sol"},
		"opencode-go":              {"deepseek-v4.1-flash", "hy4-flash-free"},
		"antigravity-subscription": {"gemini-4-neon-medium", "gemini-3-flash"},
	} {
		_, err := s.AddProviderModels(t.Context(), provider, models)
		require.NoError(t, err)
	}
	return s
}

// routingWith is a whole routing whose implementer broad chain is the entry given, and every other chain one the
// store serves.
func routingWith(entry string) string {
	return "implementer:\n  broad:\n    - " + entry + "\n" +
		"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n" +
		"  narrow: &rest\n    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
		"  quick: *rest\n" +
		"architect: {broad: *rest, narrow: *rest, quick: *rest}\n" +
		"explorer: {broad: *rest, narrow: *rest, quick: *rest}\n" +
		"reviewer:\n  broad: &review\n" +
		"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
		"    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}\n" +
		"  narrow: *review\n  quick: *review\n"
}

func chainEfforts(t *testing.T, s *profilestore.Store, role, kind string) []string {
	t.Helper()
	roles, err := s.RoleRoutingChains(t.Context())
	require.NoError(t, err)
	for _, r := range roles {
		for _, chain := range r.Chains {
			if r.Role == role && chain.Kind == kind {
				out := make([]string, len(chain.Entries))
				for i, e := range chain.Entries {
					out[i] = e.Effort
				}
				return out
			}
		}
	}
	t.Fatalf("no chain %s/%s", role, kind)
	return nil
}

// Scenario (issue #2155): an entry without an effort takes its role's default, the oh-my-opencode values the owner
// approved on 2026-12-05.
func TestAnEntryWithoutEffortTakesItsRolesDefault(t *testing.T) {
	t.Parallel()
	want := map[string][3]string{ // broad, narrow, quick
		"architect":   {"xhigh", "xhigh", "low"},
		"reviewer":    {"xhigh", "xhigh", "low"},
		"implementer": {"medium", "medium", "low"},
		"explorer":    {"low", "low", "low"},
	}
	for role, efforts := range want {
		for i, kind := range profilestore.TaskKinds {
			assert.Equal(t, efforts[i], profilestore.RoleEffort(role, kind), "%s/%s", role, kind)
		}
	}

	// The built-in routing names no effort: each entry shows its role's default, normalized to what the model takes
	// (DeepSeek V4.1 Flash has low, high and max; Hy4 Flash none at or below low).
	s := effortStore(t)
	assert.Equal(t, []string{"medium", "medium"}, chainEfforts(t, s, "implementer", "broad"))
	assert.Equal(t, []string{"xhigh", "xhigh"}, chainEfforts(t, s, "architect", "narrow"))
	assert.Equal(t, []string{"low", "low"}, chainEfforts(t, s, "architect", "quick"))
	assert.Equal(t, []string{"low", "low", "low"}, chainEfforts(t, s, "explorer", "broad"))
	assert.Equal(t, []string{"xhigh", "xhigh", "high", "high"}, chainEfforts(t, s, "reviewer", "broad"))
	assert.Equal(t, []string{"low", "low", "low", ""}, chainEfforts(t, s, "reviewer", "quick"))
}

// Scenario (issue #2155): `effort:` on an entry is read from the routing file and shown beside its model; the other
// entries of the chain keep their role's default.
func TestAnEntrysOwnEffortIsParsed(t *testing.T) {
	t.Parallel()
	s := effortStore(t)
	require.NoError(t, s.ApplyRoleRouting(t.Context(),
		routingWith("{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol, effort: xhigh}")))
	assert.Equal(t, []string{"xhigh", "medium"}, chainEfforts(t, s, "implementer", "broad"))

	chain, err := s.RoleRoutingChains(t.Context())
	require.NoError(t, err)
	assert.Equal(t, profilestore.RoleEntry{Runtime: "codex", Provider: "codex-subscription", Model: "gpt-6.2-sol"},
		chain[0].Chains[0].Entries[0].RoleEntry, "what the entry is stays apart from its effort")
}

// Scenario (issue #2155): applying a routing refuses an effort the entry's runtime or model does not take, and one
// that disagrees with the level an Antigravity variant's name states, naming what it takes.
func TestAnEffortTheEntryDoesNotTakeIsRefusedAtApply(t *testing.T) {
	t.Parallel()
	s := effortStore(t)
	for _, tc := range []struct{ name, entry, says string }{
		{"Codex has none above xhigh", "{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol, effort: max}",
			"does not take effort max; it takes low, medium, high, xhigh"},
		{"the model lacks the level", "{runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash, effort: medium}",
			"does not take effort medium; it takes low, high, max"},
		{"an unknown level", "{runtime: claude, provider: claude-subscription, model: claude-opus-5-5, effort: huge}",
			`unknown effort "huge"`},
		{"agy takes no effort flag",
			"{runtime: agy, provider: antigravity-subscription, model: gemini-3-flash, effort: high}",
			"runtime agy takes no effort for model gemini-3-flash"},
		{"an Antigravity variant states its level",
			"{runtime: agy, provider: antigravity-subscription, model: gemini-4-neon-medium, effort: high}",
			"model gemini-4-neon-medium states its own effort medium; effort high disagrees with it"},
	} {
		err := s.ApplyRoleRouting(t.Context(), routingWith(tc.entry))
		require.ErrorIs(t, err, storeerr.ErrInvalid, tc.name)
		require.ErrorIs(t, err, profilestore.ErrRoleEntry, tc.name)
		assert.Contains(t, err.Error(), "implementer/broad entry 1", tc.name)
		assert.Contains(t, err.Error(), tc.says, tc.name)
	}
	kept, err := s.RoleRouting(t.Context())
	require.NoError(t, err)
	assert.Equal(t, profilestore.DefaultRoleRouting, kept, "a refused routing is not stored")
}

// Scenario (issue #2155): an Antigravity variant's entry runs at the level its name states, whether it names it or
// not; an agy model whose name states none runs with no effort.
func TestAnAntigravityVariantsEffortIsItsOwnLevel(t *testing.T) {
	t.Parallel()
	s := effortStore(t)
	require.NoError(t, s.ApplyRoleRouting(t.Context(),
		routingWith("{runtime: agy, provider: antigravity-subscription, model: gemini-4-neon-medium, effort: medium}")))
	assert.Equal(t, []string{"medium", "medium"}, chainEfforts(t, s, "implementer", "broad"))

	require.NoError(t, s.ApplyRoleRouting(t.Context(),
		routingWith("{runtime: agy, provider: antigravity-subscription, model: gemini-4-neon-medium}")))
	assert.Equal(t, []string{"medium", "medium"}, chainEfforts(t, s, "implementer", "broad"))
	assert.Equal(t, "medium", profilestore.AntigravityVariant(profilestore.ProviderAntigravitySubscription,
		"gemini-4-neon-medium"))
	assert.Empty(t, profilestore.AntigravityVariant(profilestore.ProviderOpenCodeGo, "gemini-4-neon-medium"))

	require.NoError(t, s.ApplyRoleRouting(t.Context(),
		routingWith("{runtime: agy, provider: antigravity-subscription, model: gemini-3-flash}")))
	assert.Equal(t, []string{"", "medium"}, chainEfforts(t, s, "implementer", "broad"))
}

// ClampEffort walks down from the level asked for to the nearest one the entry takes, as oh-my-opencode's
// clampReasoningLevel does.
func TestClampEffortTakesTheNearestLevelAtOrBelow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		effort string
		levels []string
		want   string
	}{
		{"xhigh", []string{"low", "high", "max"}, "high"},
		{"max", []string{"low", "medium", "high", "xhigh"}, "xhigh"},
		{"medium", []string{"low", "medium"}, "medium"},
		{"low", []string{"high"}, ""},
		{"", []string{"low"}, ""},
		{"high", nil, ""},
	} {
		assert.Equal(t, tc.want, profilestore.ClampEffort(tc.effort, tc.levels), "%s in %v", tc.effort, tc.levels)
	}
}
