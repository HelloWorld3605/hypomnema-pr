package controlplane

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
)

// waitsSeen records the deadline for the accounts' lists each reading was given.
type waitsSeen struct{ limits, wire []time.Time }

func (w *waitsSeen) ServedLimits(ctx context.Context, _, _ string) (int64, int64, bool) {
	d, _ := subscription.ListDeadline(ctx)
	w.limits = append(w.limits, d)

	return 0, 0, false
}

func (w *waitsSeen) ServedWire(ctx context.Context, _, _ string) (string, bool) {
	d, _ := subscription.ListDeadline(ctx)
	w.wire = append(w.wire, d)

	return "", false
}

// Scenario (review of #832, round 7): a model's Codex target waits for a list being read, and its OpenCode Go target
// comes next. Reading the wire and limits OpenCode Go serves the model on waits no later than the request's one wait,
// set when it entered the gateway, rather than a wait of its own after the Codex target's.
func TestOpenCodeGosListIsReadWithinTheRequestsWait(t *testing.T) {
	t.Parallel()

	ends := time.Date(2026, 11, 19, 9, 0, 30, 0, time.UTC)
	ctx := modelgateway.WithAccountWait(t.Context(), ends)
	seen := &waitsSeen{}

	gatewayServedWire(seen)(ctx, profilestore.ProviderOpenCodeGo, "glm-5.2")
	gatewayServedLimits(seen, nil)(ctx, profilestore.ProviderOpenCodeGo, "glm-5.2")
	gatewayServedLimits(seen, nil)(ctx, profilestore.ProviderAntigravitySubscription, "gemini-4-carbon-high")

	assert.Equal(t, []time.Time{ends}, seen.wire)
	assert.Equal(t, []time.Time{ends, ends}, seen.limits)
}

// limitsByRuntime answers the window and output of each model a runtime's accounts are served with.
type limitsByRuntime map[string][2]int64

func (l limitsByRuntime) ServedLimits(_ context.Context, runtime, model string) (int64, int64, bool) {
	got, ok := l[runtime+"/"+model]

	return got[0], got[1], ok
}

// Scenario: issue #1752. The gateway asks what a Qoder account's list gives a Qoder model, under the qoder runtime,
// as it asks OpenCode Go's; a kind with no list of its own is not asked.
func TestAQoderModelTakesTheWindowItsAccountsListGives(t *testing.T) {
	t.Parallel()

	served := gatewayServedLimits(limitsByRuntime{"qoder/dfmodel": {128000, 32768}, "openrouter/dfmodel": {1, 1}}, nil)

	window, output, ok := served(t.Context(), profilestore.ProviderQoder, "dfmodel")
	assert.True(t, ok)
	assert.Equal(t, [2]int64{128000, 32768}, [2]int64{window, output})

	_, _, ok = served(t.Context(), profilestore.ProviderOpenRouter, "dfmodel")
	assert.False(t, ok)
}

// freeLimits answers the window and output OpenCode's public list gives each free model.
type freeLimits map[string][2]int64

func (l freeLimits) ServedLimits(_ context.Context, model string) (int64, int64, bool) {
	got, ok := l[model]

	return got[0], got[1], ok
}

// Scenario: issue #1764. The gateway asks OpenCode Free's reader, which needs no account, what OpenCode's public
// list gives a free model; the accounts' lists are not asked for it, and the reader is not asked for a Go model.
func TestAnOpenCodeFreeModelTakesTheWindowOpenCodesListGives(t *testing.T) {
	t.Parallel()

	served := gatewayServedLimits(limitsByRuntime{"opencode_go/big-pickle": {1, 1}},
		freeLimits{"big-pickle": {200000, 32000}})

	window, output, ok := served(t.Context(), profilestore.ProviderOpenCodeFree, "big-pickle")
	assert.True(t, ok)
	assert.Equal(t, [2]int64{200000, 32000}, [2]int64{window, output})

	window, output, ok = served(t.Context(), profilestore.ProviderOpenCodeGo, "big-pickle")
	assert.True(t, ok)
	assert.Equal(t, [2]int64{1, 1}, [2]int64{window, output}, "a Go model takes Go's list")

	_, _, ok = gatewayServedLimits(limitsByRuntime{}, nil)(t.Context(), profilestore.ProviderOpenCodeFree, "big-pickle")
	assert.False(t, ok, "no reader, nothing known")
}

type namesByRuntime map[string]string

func (n namesByRuntime) ServedDisplayName(_ context.Context, runtime, model string) (string, bool) {
	got, ok := n[runtime+"/"+model]

	return got, ok
}

type freeNames map[string]string

func (n freeNames) ServedDisplayName(_ context.Context, model string) (string, bool) {
	got, ok := n[model]

	return got, ok
}

// Scenario (issue #2021, PR #2028 review P1): gatewayServedName returns display names for Qoder, OpenCode Go, and
// OpenCode Free, falling back to the embedded models.dev catalog for OpenCode Go/Free when no live list is loaded.
func TestGatewayServedNameCoversOpenCodeGoAndQoder(t *testing.T) {
	t.Parallel()

	served := gatewayServedName(
		namesByRuntime{
			"qoder/cmodel":             "Cantus",
			"opencode_go/custom-model": "Custom Live Model",
		},
		freeNames{"big-pickle": "Big Pickle"},
	)

	name, ok := served(t.Context(), profilestore.ProviderQoder, "cmodel")
	assert.True(t, ok)
	assert.Equal(t, "Cantus", name)

	name, ok = served(t.Context(), profilestore.ProviderOpenCodeGo, "custom-model")
	assert.True(t, ok)
	assert.Equal(t, "Custom Live Model", name)

	// Catalog fallback when OpenCode Go's live list has not been read or lacks the entry.
	name, ok = served(t.Context(), profilestore.ProviderOpenCodeGo, "deepseek-v4.1-flash")
	assert.True(t, ok)
	assert.Equal(t, "DeepSeek V4.1 Flash 1017", name)

	name, ok = served(t.Context(), profilestore.ProviderOpenCodeFree, "big-pickle")
	assert.True(t, ok)
	assert.Equal(t, "Big Pickle", name)

	name, ok = served(t.Context(), profilestore.ProviderOpenCodeFree, "hy4-flash-free")
	assert.True(t, ok)
	assert.Equal(t, "Hy4 flash Free", name)
}
