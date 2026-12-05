package orchestration

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
)

func roleWorld(t *testing.T) *world {
	t.Helper()
	w := newSeedWorld(t)
	ctx := t.Context()
	require.NoError(t, w.s.DrainNode(ctx, w.node.ID))
	w.node = w.addNode("node_roles", 12, "claude", "codex", "omp")
	w.gatewayAccount("claude")
	w.gatewayAccount("codex")
	w.gatewayAccount(OpenCodeGoRuntime)
	_, err := w.s.Profiles().AddProviderModels(ctx, "codex-subscription", []string{"gpt-6.2-sol"})
	require.NoError(t, err)
	_, err = w.s.Profiles().AddProviderModels(ctx, "opencode-go", []string{"deepseek-v4.1-flash", "glm-5.3-flash",
		"hy4-flash-free", "hungerg-free"})
	require.NoError(t, err)
	for _, role := range profilestore.Roles {
		_, _, err := w.s.Profiles().ApplyProfile(ctx, role, "name: "+role+"\ndescription: role\n")
		require.NoError(t, err)
	}
	return w
}

func TestRoleMatrixRoutesKindsAndValidatesAtomically(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, source))
	require.ErrorIs(t, w.s.Profiles().ApplyRoleRouting(ctx, strings.ReplaceAll(source, "gpt-6.2-sol", "unknown-model")),
		ErrInvalid)
	kept, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	assert.Equal(t, source, kept)
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{Ref: "invalid", Kind: "large", Spec: "test"}})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{Ref: "review", Profile: "reviewer", Spec: "test"}})
	require.ErrorIs(t, err, ErrInvalid)

	tasks := w.tasks(
		NewTask{Ref: "broad", Spec: "broad"},
		NewTask{Ref: "narrow", Kind: "narrow", Spec: "narrow"},
		NewTask{Ref: "quick", Kind: "quick", Spec: "quick"},
		NewTask{Ref: "design", Kind: "quick", Profile: "architect", Spec: "design"},
		NewTask{Ref: "explore", Kind: "narrow", Profile: "explorer", Spec: "explore"},
	)
	// Each role's default effort (issue #2155): the implementer medium on broad and narrow, every quick low, the
	// explorer low.
	want := [][2]string{
		{"claude-subscription/claude-opus-5-5", "medium"},
		{"codex-subscription/gpt-6.2-sol", "medium"},
		{"claude-subscription/claude-sonnet-5-5", "low"},
		{"claude-subscription/claude-opus-5-5", "low"},
		{"claude-subscription/claude-sonnet-5-5", "low"},
	}
	assert.Equal(t, "broad", tasks[0].Kind)
	require.Len(t, w.schedule().Created, len(tasks))
	for index, task := range tasks {
		dispatch, err := w.s.LatestDispatch(ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, want[index][0], dispatch.Model)
		assert.Equal(t, want[index][1], dispatch.Effort)
		require.NotNil(t, dispatch.ChainEntry)
		assert.Equal(t, 1, *dispatch.ChainEntry)
		require.NoError(t, w.finish(w.begin(dispatch.ID), success(task.Spec)))
	}

	reviews := w.tasks(
		NewTask{Ref: "review-plan", Profile: "reviewer", ReviewOf: tasks[3].ID, Spec: "plan review"},
		NewTask{Ref: "review-code", Profile: "reviewer", Kind: "narrow", ReviewOf: tasks[1].ID, Spec: "review"},
	)
	require.Len(t, w.schedule().Created, len(reviews))
	for index, task := range reviews {
		dispatch, err := w.s.LatestDispatch(ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, want[1-index][0], dispatch.Model)
		assert.Equal(t, "xhigh", dispatch.Effort, "the reviewer's default")
	}
}

// Scenario (issue #1336, review of PR #1344): a reviewer Task of a review_of runs down the role's chain even when the
// reviewer profile names its own runtime and effort, so it takes the role's effort, as it did before profiles had
// fallbacks, and is offered as the role.
func TestAReviewOfTakesTheRolesEffortOverItsProfiles(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	_, _, err := w.s.Profiles().ApplyProfile(ctx, "reviewer", "name: reviewer\ndescription: d\nruntime: claude\n"+
		"model: {provider: claude-subscription, name: claude-sonnet-5-5, effort: low}\n")
	require.NoError(t, err)
	author := w.tasks(NewTask{Ref: "author", Kind: "narrow", Spec: "code"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("code")))

	w.tasks(NewTask{Ref: "review", Profile: "reviewer", Kind: "narrow", ReviewOf: author.ID, Spec: "review"})
	created = w.schedule().Created
	require.Len(t, created, 1)
	review := w.dispatchOf(created[0])
	assert.Equal(t, "claude-subscription/claude-opus-5-5", review.Model)
	assert.Equal(t, "xhigh", review.Effort, "the role's effort, not the profile's")
	row, err := w.s.read().GetDispatch(ctx, review.ID)
	require.NoError(t, err)
	offer, err := offerOf(ctx, w.s.read(), row)
	require.NoError(t, err)
	assert.True(t, offer.RoleRouted)
}

func TestRoleHandoffPinsEntryAndSharesMemory(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	_, err := w.s.Memories().SetAgentMemory(ctx, "implementer", "Shared role fact.")
	require.NoError(t, err)
	task := w.tasks(NewTask{Ref: "role", Spec: "make the change"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	firstCall := w.begin(first.ID)
	firstConv := w.conversation(first.ConversationID)
	key := "gwk_role_first"
	w.gatewayKey(key, first.ID)
	w.gatewayRequest("usage_role_first", key, true)
	end := t0.Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, end)
	require.NoError(t, w.finish(firstCall, Outcome{Class: FailureRateLimited, ResetsAt: &end}))
	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	second := w.dispatchOf(created[0])
	require.NotNil(t, second.ChainEntry)
	assert.Equal(t, 2, *second.ChainEntry)
	assert.Equal(t, "codex-subscription/gpt-6.2-sol", second.Model)
	assert.Equal(t, first.ProfileVersionID, second.ProfileVersionID)
	assert.True(t, second.Handoff)
	assert.Equal(t, firstConv.Worktree, w.conversation(second.ConversationID).Worktree)
	row, err := w.s.read().GetDispatch(ctx, second.ID)
	require.NoError(t, err)
	offer, err := offerOf(ctx, w.s.read(), row)
	require.NoError(t, err)
	assert.Equal(t, "[2026-11-07] Shared role fact.", offer.Memory, "the entry as written on t0")
	assert.True(t, offer.RoleRouted, "a role's backup is still the role")
	require.NoError(t, w.finish(w.begin(second.ID), success("done")))
	metrics, err := w.s.RoleMetrics(ctx, time.Time{})
	require.NoError(t, err)
	require.Len(t, metrics, 2)
	assert.Equal(t, int64(1), metrics[0].Failed)
	assert.Equal(t, int64(2000), metrics[0].CostMicros)
	assert.Equal(t, int64(1), metrics[1].Succeeded)
	assert.Equal(t, "implementer", metrics[1].Role)
	assert.Equal(t, "broad", metrics[1].Kind)

	w.advance(time.Hour)
	w.alive(w.node)
	_, err = w.s.FollowUpTask(ctx, task.ID, AddressOwner, "verify again")
	require.NoError(t, err)
	created = w.schedule().Created
	require.Len(t, created, 1)
	continued := w.dispatchOf(created[0])
	assert.Equal(t, second.ChainEntry, continued.ChainEntry)
	assert.Equal(t, second.ConversationID, continued.ConversationID)
	assert.Equal(t, second.Model, continued.Model)
	assert.False(t, continued.Handoff)
}

func TestRoleRoutingWaitsForPinsAndReportsMissingModels(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.gatewayCooling("/v1/messages", "claude-subscription/claude-opus-5-5", t0.Add(time.Hour))
	tasks := w.tasks(
		NewTask{Ref: "strict", Runtime: "claude", Spec: "wait"},
		NewTask{Ref: "default", Spec: "fall back"},
	)
	created := w.schedule().Created
	require.Len(t, created, 1)
	dispatch := w.dispatchOf(created[0])
	assert.Equal(t, tasks[1].ID, dispatch.TaskID)
	wantReason := "no account free for claude-subscription/claude-opus-5-5 until " + t0.Add(time.Hour).Format(time.RFC3339)
	assert.Equal(t, wantReason, w.task(tasks[0].ID).WaitingReason)
	assert.Equal(t, "codex", dispatch.Runtime)
	assert.False(t, dispatch.Handoff)

	require.NoError(t, w.s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.SetRoleRouting(ctx, strings.ReplaceAll(profilestore.DefaultRoleRouting, "gpt-6.2-sol", "missing-model"))
	}))
	missing := w.tasks(NewTask{Ref: "missing", Kind: "narrow", Spec: "do not substitute"})[0]
	assert.Empty(t, w.schedule().Created)
	assert.Contains(t, w.task(missing.ID).WaitingReason, "missing-model")
}

// Scenario (issue #1437): Tencent's Hy models are a known vendor, so Hy4 flash Free can end the reviewer's chain,
// and a chain with a model of unknown vendor is still refused.
func TestReviewerChainAcceptsHy4AndStillRefusesAnUnknownVendor(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	assert.Contains(t, source, "model: hy4-flash-free")
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, source))
	unknown := strings.ReplaceAll(source, "hy4-flash-free", "hungerg-free")
	require.ErrorIs(t, w.s.Profiles().ApplyRoleRouting(ctx, unknown), ErrInvalid)
}

func TestModelVendorKnowsTencentsHyModels(t *testing.T) {
	t.Parallel()
	for _, model := range []string{
		"hy3", "hy4", "hy4-preview", "hy4-flash-free", "opencode-go/hy4-flash-free", "tencent/hy4-flash",
	} {
		assert.Equal(t, "tencent", profilestore.ModelVendor("omp", model), model)
	}
	for _, model := range []string{"hypernova-1", "hungerg-free", "hy", "hy40", ""} {
		assert.Empty(t, profilestore.ModelVendor("omp", model), model)
	}
}

// Scenario (issue #997): a reviewer on a Gemini model was refused because no Google model had a vendor. Each family
// the gateway serves today (hypomnema models list, 2026-12-04) gets its maker; a name that tells nothing stays "".
func TestModelVendorKnowsTheFamiliesTheGatewayServes(t *testing.T) {
	t.Parallel()
	for model, vendor := range map[string]string{
		"antigravity-subscription/gemini-4-neon-high":   "google",
		"gemini-3.8-flash-tiered":                       "google",
		"antigravity-subscription/claude-opus-5-5-high": "anthropic",
		"gpt-oss-120b":     "openai",
		"qwen3-coder":      "alibaba",
		"Qwen/Qwen3-235B":  "alibaba",
		"qwen4-max":        "alibaba",
		"kimi-k3":          "moonshot",
		"minimax-m3":       "minimax",
		"mimo-v3":          "xiaomi",
		"nemotron-4-ultra": "nvidia",
		"grok-5":           "xai",
		"longcat-flash":    "meituan",
	} {
		assert.Equal(t, vendor, profilestore.ModelVendor("omp", model), model)
	}
	for _, model := range []string{"iceman", "seaglass", "qmodel_latest", "muse-spark"} {
		assert.Empty(t, profilestore.ModelVendor("omp", model), model)
	}
}

func TestReviewFallsToHy4WhenTheOtherVendorsCannotRun(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	author := w.tasks(NewTask{Ref: "author", Kind: "narrow", Spec: "code"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("code")))
	w.tasks(NewTask{Ref: "review", Profile: "reviewer", Kind: "narrow", ReviewOf: author.ID, Spec: "review"})
	created = w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, "claude", first.Runtime, "the author ran on Codex, so its vendor is skipped")
	w.gatewayCooling("/v1/messages", first.Model, t0.Add(time.Hour))
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureRateLimited}))
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.Equal(t, "opencode-go/deepseek-v4.1-flash", second.Model)
	require.NoError(t, w.finish(w.begin(second.ID), Outcome{Class: FailureRateLimited}))
	created = w.schedule().Created
	require.Len(t, created, 1)
	last := w.dispatchOf(created[0])
	assert.Equal(t, "opencode-go/hy4-flash-free", last.Model)
	require.NotNil(t, last.ChainEntry)
	assert.Equal(t, 3, *last.ChainEntry, "counted in the chain without the author's vendor")
}

// Scenario (issue #1844): a Task with a model and no runtime takes the runtime its role routing pairs with that
// provider and model, falling back to the chain's first runtime CheckModelTx accepts only when no entry has it.
func TestTaskModelWithoutRuntimeTakesPairedRoutingRuntime(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	_, err := w.s.Profiles().AddProviderModels(ctx, "claude-subscription", []string{"claude-haiku-5-5"})
	require.NoError(t, err)
	_, err = w.s.Profiles().AddProviderModels(ctx, "opencode-go", []string{"deepseek-v4.2-unrouted"})
	require.NoError(t, err)

	cases := []struct {
		name        string
		task        NewTask
		wantRuntime string
		wantModel   string
	}{
		{
			name: "implementer broad pairs opencode-go/deepseek-v4.1-flash with omp",
			task: NewTask{
				Ref: "broad-omp", Profile: "implementer", Kind: "broad",
				Model: "opencode-go/deepseek-v4.1-flash", Spec: "work",
			},
			wantRuntime: "omp",
			wantModel:   "opencode-go/deepseek-v4.1-flash",
		},
		{
			name: "implementer broad pairs codex-subscription/gpt-6.2-sol with codex",
			task: NewTask{
				Ref: "broad-codex", Profile: "implementer", Kind: "broad",
				Model: "codex-subscription/gpt-6.2-sol", Spec: "work",
			},
			wantRuntime: "codex",
			wantModel:   "codex-subscription/gpt-6.2-sol",
		},
		{
			name: "implementer narrow pairs claude-subscription/claude-opus-5-5 with claude",
			task: NewTask{
				Ref: "narrow-claude", Profile: "implementer", Kind: "narrow",
				Model: "claude-subscription/claude-opus-5-5", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "claude-subscription/claude-opus-5-5",
		},
		{
			name: "architect broad pairs opencode-go/deepseek-v4.1-flash from other role with omp",
			task: NewTask{
				Ref: "architect-omp", Profile: "architect", Kind: "broad",
				Model: "opencode-go/deepseek-v4.1-flash", Spec: "design",
			},
			wantRuntime: "omp",
			wantModel:   "opencode-go/deepseek-v4.1-flash",
		},
		{
			name: "unrouted model skips incompatible first runtime and picks next accepted runtime",
			task: NewTask{
				Ref: "fallback-claude", Profile: "implementer", Kind: "narrow",
				Model: "claude-subscription/claude-haiku-5-5", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "claude-subscription/claude-haiku-5-5",
		},
		{
			name: "unrouted gateway model falls back to chain first accepted runtime",
			task: NewTask{
				Ref: "fallback-first", Profile: "implementer", Kind: "broad",
				Model: "opencode-go/deepseek-v4.2-unrouted", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "opencode-go/deepseek-v4.2-unrouted",
		},
		{
			name: "explicit runtime overrides routing pairing",
			task: NewTask{
				Ref: "explicit-claude", Profile: "implementer", Kind: "broad",
				Runtime: "claude", Model: "opencode-go/deepseek-v4.1-flash", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "opencode-go/deepseek-v4.1-flash",
		},
	}

	inputs := make([]NewTask, len(cases))
	for i, tc := range cases {
		inputs[i] = tc.task
	}
	tasks := w.tasks(inputs...)
	require.Len(t, w.schedule().Created, len(tasks))
	for i, tc := range cases {
		dispatch, err := w.s.LatestDispatch(ctx, tasks[i].ID)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.wantRuntime, dispatch.Runtime, tc.name)
		assert.Equal(t, tc.wantModel, dispatch.Model, tc.name)
		assert.Equal(t, tc.wantRuntime, w.conversation(dispatch.ConversationID).Runtime, tc.name)
	}

	// Bare model without provider is still rejected.
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{
		Ref: "bare", Profile: "implementer", Kind: "broad", Model: "deepseek-v4.1-flash", Spec: "work",
	}})
	require.ErrorIs(t, err, ErrInvalid)

	// Reviewer with a model from the author's vendor is still rejected.
	authorDispatch, err := w.s.LatestDispatch(ctx, tasks[1].ID)
	require.NoError(t, err)
	require.NoError(t, w.finish(w.begin(authorDispatch.ID), success("done")))
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{
		Ref: "same-vendor", Profile: "reviewer", Kind: "broad", ReviewOf: tasks[1].ID,
		Model: "codex-subscription/gpt-6.2-sol", Spec: "review",
	}})
	require.ErrorIs(t, err, ErrInvalid)
}

// Scenario (issue #2155): each entry of a role's chain carries its own effort, and a Dispatch of each runtime runs
// with its entry's: the one the entry names, else its role's default, normalized to what the runtime and model take.
// An Antigravity variant runs at the level its name states, which agy, with no effort flag, cannot be told; a Task
// that names its own effort still overrides the entry's.
func TestADispatchOfEachRuntimeRunsWithItsEntrysEffort(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.addNode("node_agy", 4, "agy")
	_, err := w.s.Profiles().AddProviderModels(ctx, "antigravity-subscription", []string{"gemini-4-neon-medium"})
	require.NoError(t, err)
	_, err = w.s.SaveAccountLogin(ctx, AccountLogin{Runtime: "antigravity", ExternalID: "ag", Email: "ag@example.com"},
		func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, `implementer:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5, effort: high}]
  narrow: [{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}]
  quick: [{runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash, effort: max}]
architect:
  broad: &deepseek [{runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}]
  narrow: *deepseek
  quick: *deepseek
explorer:
  broad: &variant [{runtime: agy, provider: antigravity-subscription, model: gemini-4-neon-medium}]
  narrow: *variant
  quick: *variant
reviewer:
  broad: &review
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol, effort: xhigh}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow: *review
  quick: *review
`))

	tasks := w.tasks(
		NewTask{Ref: "claude", Spec: "claude"},
		NewTask{Ref: "codex", Kind: "narrow", Spec: "codex"},
		NewTask{Ref: "omp", Kind: "quick", Spec: "omp"},
		NewTask{Ref: "omp-default", Profile: "architect", Spec: "omp default"},
		NewTask{Ref: "agy", Profile: "explorer", Spec: "agy"},
		NewTask{Ref: "own", Kind: "narrow", Effort: "low", Spec: "own effort"},
		NewTask{Ref: "agy-own", Profile: "explorer", Effort: "high", Spec: "agy own effort"},
	)
	want := []struct{ runtime, model, effort, why string }{
		{"claude", "claude-subscription/claude-opus-5-5", "high", "the entry's own effort"},
		{"codex", "codex-subscription/gpt-6.2-sol", "medium", "the implementer's default"},
		{"omp", "opencode-go/deepseek-v4.1-flash", "max", "the entry's own effort"},
		{"omp", "opencode-go/deepseek-v4.1-flash", "high", "the architect's xhigh, which the model lacks"},
		{"agy", "gemini-4-neon-medium", "medium", "the level the variant's name states"},
		{"codex", "codex-subscription/gpt-6.2-sol", "low", "the Task's own effort"},
		{"agy", "gemini-4-neon-medium", "medium", "a variant's level, whatever the Task asks"},
	}
	require.Len(t, w.schedule().Created, len(tasks))
	for index, task := range tasks {
		dispatch, err := w.s.LatestDispatch(ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, want[index].runtime, w.conversation(dispatch.ConversationID).Runtime, task.Spec)
		assert.Equal(t, want[index].model, dispatch.Model, task.Spec)
		assert.Equal(t, want[index].effort, dispatch.Effort, "%s: %s", task.Spec, want[index].why)
	}
}

// Scenario (issue #2155, review of PR #2169): an OpenCode entry takes no effort, as opencode is given none
// (node/acp prepareOpencode). Its Dispatch runs with no effort whatever its role's default is, and an entry that names
// one is refused when the routing is applied.
func TestAnOpenCodeEntryRunsWithNoEffortAndRefusesOne(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.addNode("node_opencode", 4, "opencode")
	routing := `implementer:
  broad: [{runtime: opencode, provider: opencode-go, model: deepseek-v4.1-flash}]
  narrow: &codex [{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}]
  quick: *codex
architect: {broad: *codex, narrow: *codex, quick: *codex}
explorer: {broad: *codex, narrow: *codex, quick: *codex}
reviewer:
  broad: &review
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow: *review
  quick: *review
`
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, routing))

	tasks := w.tasks(NewTask{Ref: "opencode", Spec: "opencode"})
	require.Len(t, w.schedule().Created, len(tasks))
	dispatch, err := w.s.LatestDispatch(ctx, tasks[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "opencode", w.conversation(dispatch.ConversationID).Runtime)
	assert.Equal(t, "opencode-go/deepseek-v4.1-flash", dispatch.Model)
	assert.Empty(t, dispatch.Effort, "the implementer's medium, which opencode is not given")

	err = w.s.Profiles().ApplyRoleRouting(ctx, strings.Replace(routing,
		"model: deepseek-v4.1-flash}", "model: deepseek-v4.1-flash, effort: high}", 1))
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "runtime opencode takes no effort")
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	assert.NotContains(t, source, "effort: high", "the refused routing is not stored")
}
