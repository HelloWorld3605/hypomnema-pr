package clientapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

type namedServedModels struct {
	servedModels
	names map[string]string
	free  map[string]bool
}

func (n namedServedModels) ServedName(_ context.Context, kind, upstream string) (string, bool) {
	name, ok := n.names[kind+"/"+upstream]
	return name, ok
}

func (n namedServedModels) ServedFree(_ context.Context, kind, upstream string) bool {
	return n.free[kind+"/"+upstream]
}

// Scenario (issue #2021): the Agents page reads the server's stored role routing chains alongside each entry's live
// provider state and vendor display name. Replacing the mapping via PUT /role-routing immediately updates
// GET /role-routing/chains (never serving the built-in YAML once changed), and each entry reports whether its
// provider has a usable account right now (ready, no_account, cooling, disabled, needs_sign_in).
func TestRoleRoutingChainsReflectStoredMappingAndAccountStates(t *testing.T) {
	t.Parallel()

	clock := &movedClock{}
	now := clock.Now().UTC().Truncate(time.Second)
	w := newWorldAt(t, clock)
	w.srv.now = func() time.Time { return now }
	ctx := t.Context()

	_, err := w.svc.Profiles().AddProviderModels(ctx, "codex-subscription", []string{"gpt-6.2-sol"})
	require.NoError(t, err)
	_, err = w.svc.Profiles().AddProviderModels(ctx, "opencode-go", []string{"deepseek-v4.1-flash", "glm-5.3-flash"})
	require.NoError(t, err)
	_, err = w.svc.Profiles().ApplyProvider(ctx, "qoder",
		"name: qoder\nkind: qoder\nmodels: [cmodel]\n")
	require.NoError(t, err)
	_, err = w.svc.Profiles().ApplyProvider(ctx, "opencode-free",
		"name: opencode-free\nkind: opencode_free\nmodels: [big-pickle]\n")
	require.NoError(t, err)

	// Accounts:
	// - claude: one active usable account -> ready
	// - codex: two active accounts, both cooling -> cooling with earliest cooling_until
	// - opencode_go: one disabled account -> disabled
	// - qoder: one active account needing sign-in -> needs_sign_in
	// - antigravity: no accounts -> no_account (tested below)
	// - opencode_free: keyless -> ready
	claudeAcc, err := w.svc.AddAccount(ctx, "claude", "claude-main")
	require.NoError(t, err)
	codexEarly, err := w.svc.AddAccount(ctx, "codex", "codex-1")
	require.NoError(t, err)
	codexLate, err := w.svc.AddAccount(ctx, "codex", "codex-2")
	require.NoError(t, err)
	goAcc, err := w.svc.AddAccount(ctx, orchestration.OpenCodeGoRuntime, "go-1")
	require.NoError(t, err)
	require.NoError(t, w.svc.DisableAccount(ctx, goAcc.ID))
	qoderAcc, err := w.svc.AddAccount(ctx, orchestration.QoderRuntime, "qoder-1")
	require.NoError(t, err)

	earlyUntil := now.Add(30 * time.Minute)
	lateUntil := now.Add(90 * time.Minute)
	require.NoError(t, w.svc.CoolAccount(ctx, "codex", codexEarly.ID, earlyUntil,
		string(modelgateway.CoolingUsageLimit), "5-hour window used"))
	require.NoError(t, w.svc.CoolAccount(ctx, "codex", codexLate.ID, lateUntil,
		string(modelgateway.CoolingRateLimit), "short throttle"))

	signed := &signedIn{
		svc: w.svc,
		states: map[string]subscription.State{
			claudeAcc.ID:  subscription.StateActive,
			codexEarly.ID: subscription.StateActive,
			codexLate.ID:  subscription.StateActive,
			goAcc.ID:      subscription.StateActive,
			qoderAcc.ID:   subscription.StateLoginRequired,
		},
		expires: now.Add(time.Hour),
	}
	w.srv.WithAccounts(signed).WithGatewayModels(namedServedModels{
		names: map[string]string{profilestore.ProviderQoder + "/cmodel": "Cantus"},
	})

	owner, _ := w.token("owner", bearertoken.Owner)
	coordinator, _ := w.token("coordinator", bearertoken.Coordinator)

	customYAML := `implementer:
  broad: &custom_broad
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: agy, provider: antigravity-subscription, model: gemini-3-pro}
  narrow:
    - {runtime: omp, provider: qoder, model: cmodel}
    - {runtime: omp, provider: opencode-free, model: big-pickle}
  quick: &custom_quick
    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
architect: {broad: *custom_broad, narrow: *custom_broad, quick: *custom_quick}
explorer: {broad: *custom_quick, narrow: *custom_quick, quick: *custom_quick}
reviewer:
  broad: &rev
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow: *rev
  quick: *rev
`
	_, err = w.svc.Profiles().AddProviderModels(ctx, "antigravity-subscription", []string{"gemini-3-pro"})
	require.NoError(t, err)

	put, err := owner.PutRoleRoutingWithResponse(ctx, openapi.Source{Source: customYAML})
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, put.StatusCode(), string(put.Body))

	// Every token (coordinator included) can read the parsed chains, matching GET /role-routing.
	resp, err := coordinator.GetRoleRoutingChainsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))
	require.NotNil(t, resp.JSON200)

	roles := resp.JSON200.Roles
	require.Len(t, roles, 4)
	assert.Equal(t, []string{"implementer", "architect", "explorer", "reviewer"},
		[]string{roles[0].Role, roles[1].Role, roles[2].Role, roles[3].Role})

	impl := roles[0].Chains
	require.Len(t, impl, 3)
	assert.Equal(t, openapi.TaskKind("broad"), impl[0].Kind)
	require.Len(t, impl[0].Entries, 3)
	// Each entry carries its own effort (issue #2155): the implementer's default, medium, on Claude and Codex; none on
	// an agy model whose name states no level, since agy takes no effort flag.
	assert.Equal(t, []string{"medium", "medium", ""}, entryEfforts(impl[0].Entries))

	// Entry 1: claude-subscription -> ready
	assert.Equal(t, "claude", impl[0].Entries[0].Runtime)
	assert.Equal(t, "claude-subscription", impl[0].Entries[0].Provider)
	assert.Equal(t, "claude-opus-5-5", impl[0].Entries[0].Model)
	assert.Equal(t, openapi.RoleRoutingEntryReady, impl[0].Entries[0].State)

	// Entry 2: codex-subscription -> cooling with earliest reset time and reason
	assert.Equal(t, openapi.RoleRoutingEntryCooling, impl[0].Entries[1].State)
	require.NotNil(t, impl[0].Entries[1].CoolingUntil)
	assert.True(t, impl[0].Entries[1].CoolingUntil.Equal(earlyUntil))
	assert.Equal(t, openapi.CoolingUsageLimit, val(impl[0].Entries[1].CoolingCode))
	assert.Equal(t, "5-hour window used", val(impl[0].Entries[1].CoolingReason))

	// Entry 3: antigravity-subscription -> no_account
	assert.Equal(t, openapi.RoleRoutingEntryNoAccount, impl[0].Entries[2].State)

	// Narrow: qoder/cmodel carries vendor display_name "Cantus" and needs_sign_in; opencode-free is ready without accounts.
	assert.Equal(t, openapi.TaskKind("narrow"), impl[1].Kind)
	assert.Equal(t, []string{"medium", "medium"}, entryEfforts(impl[1].Entries))
	require.Len(t, impl[1].Entries, 2)
	assert.Equal(t, "Cantus", val(impl[1].Entries[0].DisplayName))
	assert.Equal(t, openapi.RoleRoutingEntryNeedsSignIn, impl[1].Entries[0].State)
	assert.Equal(t, openapi.RoleRoutingEntryReady, impl[1].Entries[1].State)

	// Quick: opencode-go -> disabled; claude-sonnet -> ready.
	// opencode-go/deepseek-v4.1-flash carries its full catalog display name even when Go accounts are disabled.
	assert.Equal(t, openapi.TaskKind("quick"), impl[2].Kind)
	assert.Equal(t, []string{"low", "low"}, entryEfforts(impl[2].Entries))
	require.Len(t, impl[2].Entries, 2)
	assert.Equal(t, "DeepSeek V4.1 Flash 1017", val(impl[2].Entries[0].DisplayName))
	assert.Equal(t, openapi.RoleRoutingEntryDisabled, impl[2].Entries[0].State)
	assert.Equal(t, openapi.RoleRoutingEntryReady, impl[2].Entries[1].State)

	// Anchor aliases (*custom_broad, *custom_quick, *rev) resolved identically for architect, explorer, reviewer, each
	// entry with its role's default effort: the architect's and reviewer's xhigh, the explorer's low.
	assert.Equal(t, entryModels(impl[0].Entries), entryModels(roles[1].Chains[0].Entries))
	assert.Equal(t, []string{"xhigh", "xhigh", ""}, entryEfforts(roles[1].Chains[0].Entries))
	assert.Equal(t, impl[2].Entries, roles[2].Chains[0].Entries)
	require.Len(t, roles[3].Chains[0].Entries, 2)
	assert.Equal(t, "gpt-6.2-sol", roles[3].Chains[0].Entries[0].Model)
	assert.Equal(t, "claude-opus-5-5", roles[3].Chains[0].Entries[1].Model)
	assert.Equal(t, []string{"xhigh", "xhigh"}, entryEfforts(roles[3].Chains[0].Entries))
	assert.Equal(t, []string{"low", "low"}, entryEfforts(roles[3].Chains[2].Entries), "every role's quick is low")
}

func entryEfforts(entries []openapi.RoleRoutingEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = val(e.Effort)
	}
	return out
}

func entryModels(entries []openapi.RoleRoutingEntry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Runtime + "/" + e.Provider + "/" + e.Model
	}
	return out
}

// Scenario (issue #2021, PR #2028 review round 3 P1): on a fresh DB before any routing-apply save,
// GET /role-routing/chains returns the same effective default chains that GET /role-routing and the router use;
// after PUT /role-routing saves a custom mapping, GET /role-routing/chains returns the saved mapping, not the default.
func TestRoleRoutingChainsMatchesEffectiveDefaultBeforeSaveAndStoredAfterSave(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("owner", bearertoken.Owner)

	// Fresh DB: GET /role-routing and GET /role-routing/chains must agree on the default chain.
	yamlResp, err := owner.GetRoleRoutingWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, yamlResp.StatusCode(), string(yamlResp.Body))
	require.NotNil(t, yamlResp.JSON200)

	var expected map[string]map[string][]profilestore.RoleEntry
	require.NoError(t, yaml.Unmarshal([]byte(yamlResp.JSON200.Source), &expected))

	resp, err := owner.GetRoleRoutingChainsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))
	require.NotNil(t, resp.JSON200)
	require.Len(t, resp.JSON200.Roles, len(profilestore.Roles),
		"fresh DB must return the effective default chains matching GET /role-routing")

	for _, r := range resp.JSON200.Roles {
		for _, c := range r.Chains {
			wantEntries := expected[r.Role][string(c.Kind)]
			require.Len(t, c.Entries, len(wantEntries), "%s/%s", r.Role, c.Kind)
			for i, want := range wantEntries {
				assert.Equal(t, want.Runtime, c.Entries[i].Runtime, "%s/%s#%d", r.Role, c.Kind, i+1)
				assert.Equal(t, want.Provider, c.Entries[i].Provider, "%s/%s#%d", r.Role, c.Kind, i+1)
				assert.Equal(t, want.Model, c.Entries[i].Model, "%s/%s#%d", r.Role, c.Kind, i+1)
			}
		}
	}

	// Default chain includes opencode-go/deepseek-v4.1-flash on implementer/quick with its full catalog name.
	implQuick := resp.JSON200.Roles[0].Chains[2].Entries
	require.GreaterOrEqual(t, len(implQuick), 2)
	assert.Equal(t, "deepseek-v4.1-flash", implQuick[1].Model)
	assert.Equal(t, "DeepSeek V4.1 Flash 1017", val(implQuick[1].DisplayName))

	// Reverse: after saving a custom mapping, GET /role-routing/chains returns the saved mapping, not the default.
	savedYAML := `implementer:
  broad: &saved
    - {runtime: codex, provider: codex-subscription, model: gpt-6.1-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
  narrow: *saved
  quick: *saved
architect: {broad: *saved, narrow: *saved, quick: *saved}
explorer: {broad: *saved, narrow: *saved, quick: *saved}
reviewer: {broad: *saved, narrow: *saved, quick: *saved}
`
	put, err := owner.PutRoleRoutingWithResponse(ctx, openapi.Source{Source: savedYAML})
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, put.StatusCode(), string(put.Body))

	afterResp, err := owner.GetRoleRoutingChainsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, afterResp.StatusCode(), string(afterResp.Body))
	require.NotNil(t, afterResp.JSON200)
	require.Len(t, afterResp.JSON200.Roles, len(profilestore.Roles))
	implBroad := afterResp.JSON200.Roles[0].Chains[0].Entries
	require.Len(t, implBroad, 2)
	assert.Equal(t, "gpt-6.1-sol", implBroad[0].Model, "saved chain replaces default")
	assert.Equal(t, "claude-sonnet-5-5", implBroad[1].Model)
}

// Scenario (issue #2107): when every OpenCode Go key rests on usage_limit, the gateway still serves free Go models
// (TestAGoKeyRestingOnItsAllowanceServesAFreeModel), so GET /role-routing/chains classifies a free Go model as ready
// while keeping paid Go models cooling. A non-allowance rest (such as auth) or a disabled key still holds both.
func TestRoleRoutingChainsKeepsFreeOpenCodeGoModelReadyOnUsageLimit(t *testing.T) {
	t.Parallel()

	clock := &movedClock{}
	now := clock.Now().UTC().Truncate(time.Second)
	w := newWorldAt(t, clock)
	w.srv.now = func() time.Time { return now }
	ctx := t.Context()

	_, err := w.svc.Profiles().AddProviderModels(ctx, "opencode-go", []string{"beam-free", "glm-5.3"})
	require.NoError(t, err)

	goAcc, err := w.svc.AddAccount(ctx, orchestration.OpenCodeGoRuntime, "go-1")
	require.NoError(t, err)

	usageUntil := now.Add(41 * time.Hour)
	require.NoError(t, w.svc.CoolAccount(ctx, orchestration.OpenCodeGoRuntime, goAcc.ID, usageUntil,
		string(modelgateway.CoolingUsageLimit), "OpenCode Go usage limit reached (weekly)."))

	signed := &signedIn{
		svc:     w.svc,
		states:  map[string]subscription.State{goAcc.ID: subscription.StateActive},
		expires: now.Add(time.Hour),
	}
	w.srv.WithAccounts(signed).WithGatewayModels(namedServedModels{
		free: map[string]bool{
			profilestore.ProviderOpenCodeGo + "/beam-free": true,
		},
	})

	owner, _ := w.token("owner", bearertoken.Owner)

	routingYAML := `implementer:
  broad: &go_chain
    - {runtime: omp, provider: opencode-go, model: beam-free}
    - {runtime: omp, provider: opencode-go, model: glm-5.3}
  narrow: *go_chain
  quick: *go_chain
architect: {broad: *go_chain, narrow: *go_chain, quick: *go_chain}
explorer: {broad: *go_chain, narrow: *go_chain, quick: *go_chain}
reviewer:
  broad: &rev
    - {runtime: codex, provider: codex-subscription, model: gpt-6.1-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-sonnet-5-5}
  narrow: *rev
  quick: *rev
`
	put, err := owner.PutRoleRoutingWithResponse(ctx, openapi.Source{Source: routingYAML})
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, put.StatusCode(), string(put.Body))

	// 1. Key resting on usage_limit: free model is ready; paid model is cooling.
	resp, err := owner.GetRoleRoutingChainsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))
	require.NotNil(t, resp.JSON200)

	entries := resp.JSON200.Roles[0].Chains[0].Entries
	require.Len(t, entries, 2)

	assert.Equal(t, "beam-free", entries[0].Model)
	assert.Equal(t, openapi.RoleRoutingEntryReady, entries[0].State, "free Go model stays ready on usage_limit")
	assert.Nil(t, entries[0].CoolingUntil)
	assert.Nil(t, entries[0].CoolingCode)
	assert.Nil(t, entries[0].CoolingReason)

	assert.Equal(t, "glm-5.3", entries[1].Model)
	assert.Equal(t, openapi.RoleRoutingEntryCooling, entries[1].State, "paid Go model cools on usage_limit")
	require.NotNil(t, entries[1].CoolingUntil)
	assert.True(t, entries[1].CoolingUntil.Equal(usageUntil))
	assert.Equal(t, openapi.CoolingUsageLimit, val(entries[1].CoolingCode))
	assert.Equal(t, "OpenCode Go usage limit reached (weekly).", val(entries[1].CoolingReason))

	// 2. Key resting on auth: both free and paid models are cooling.
	authUntil := now.Add(48 * time.Hour)
	require.NoError(t, w.svc.CoolAccount(ctx, orchestration.OpenCodeGoRuntime, goAcc.ID, authUntil,
		string(modelgateway.CoolingAuth), "invalid key"))

	resp, err = owner.GetRoleRoutingChainsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))
	entries = resp.JSON200.Roles[0].Chains[0].Entries
	require.Len(t, entries, 2)

	for i, model := range []string{"beam-free", "glm-5.3"} {
		assert.Equal(t, model, entries[i].Model)
		assert.Equal(t, openapi.RoleRoutingEntryCooling, entries[i].State, "auth rest holds %s", model)
		require.NotNil(t, entries[i].CoolingUntil)
		assert.True(t, entries[i].CoolingUntil.Equal(authUntil))
		assert.Equal(t, openapi.CoolingAuth, val(entries[i].CoolingCode))
		assert.Equal(t, "invalid key", val(entries[i].CoolingReason))
	}

	// 3. Disabled key: both free and paid models are disabled.
	require.NoError(t, w.svc.CoolAccount(ctx, orchestration.OpenCodeGoRuntime, goAcc.ID, usageUntil,
		string(modelgateway.CoolingUsageLimit), "OpenCode Go usage limit reached (weekly)."))
	require.NoError(t, w.svc.DisableAccount(ctx, goAcc.ID))

	resp, err = owner.GetRoleRoutingChainsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))
	entries = resp.JSON200.Roles[0].Chains[0].Entries
	require.Len(t, entries, 2)
	assert.Equal(t, openapi.RoleRoutingEntryDisabled, entries[0].State)
	assert.Equal(t, openapi.RoleRoutingEntryDisabled, entries[1].State)
}
