package clientapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
}

func (n namedServedModels) ServedName(_ context.Context, kind, upstream string) (string, bool) {
	name, ok := n.names[kind+"/"+upstream]
	return name, ok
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
	assert.Equal(t, "high", impl[0].Effort)
	require.Len(t, impl[0].Entries, 3)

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
	assert.Equal(t, "medium", impl[1].Effort)
	require.Len(t, impl[1].Entries, 2)
	assert.Equal(t, "Cantus", val(impl[1].Entries[0].DisplayName))
	assert.Equal(t, openapi.RoleRoutingEntryNeedsSignIn, impl[1].Entries[0].State)
	assert.Equal(t, openapi.RoleRoutingEntryReady, impl[1].Entries[1].State)

	// Quick: opencode-go -> disabled; claude-sonnet -> ready.
	// opencode-go/deepseek-v4.1-flash carries its full catalog display name even when Go accounts are disabled.
	assert.Equal(t, openapi.TaskKind("quick"), impl[2].Kind)
	assert.Equal(t, "low", impl[2].Effort)
	require.Len(t, impl[2].Entries, 2)
	assert.Equal(t, "DeepSeek V4.1 Flash 1017", val(impl[2].Entries[0].DisplayName))
	assert.Equal(t, openapi.RoleRoutingEntryDisabled, impl[2].Entries[0].State)
	assert.Equal(t, openapi.RoleRoutingEntryReady, impl[2].Entries[1].State)

	// Anchor aliases (*custom_broad, *custom_quick, *rev) resolved identically for architect, explorer, reviewer.
	assert.Equal(t, impl[0].Entries, roles[1].Chains[0].Entries)
	assert.Equal(t, impl[2].Entries, roles[2].Chains[0].Entries)
	require.Len(t, roles[3].Chains[0].Entries, 2)
	assert.Equal(t, "gpt-6.2-sol", roles[3].Chains[0].Entries[0].Model)
	assert.Equal(t, "claude-opus-5-5", roles[3].Chains[0].Entries[1].Model)
}

// Scenario (issue #2021, PR #2028 review P1): before any role routing has been applied to the database,
// GET /role-routing/chains returns an empty roles list rather than falling back to the embedded DefaultRoleRouting.
func TestRoleRoutingChainsReturnsEmptyWithoutStoredMapping(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("owner", bearertoken.Owner)

	resp, err := owner.GetRoleRoutingChainsWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))
	require.NotNil(t, resp.JSON200)
	assert.Empty(t, resp.JSON200.Roles, "must not read embedded DefaultRoleRouting when DB has no stored mapping")
}
