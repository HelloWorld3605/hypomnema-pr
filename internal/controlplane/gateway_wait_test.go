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
	gatewayServedLimits(seen)(ctx, profilestore.ProviderOpenCodeGo, "glm-5.2")
	gatewayServedLimits(seen)(ctx, profilestore.ProviderAntigravitySubscription, "gemini-4-carbon-high")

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

	served := gatewayServedLimits(limitsByRuntime{"qoder/dfmodel": {128000, 32768}, "openrouter/dfmodel": {1, 1}})

	window, output, ok := served(t.Context(), profilestore.ProviderQoder, "dfmodel")
	assert.True(t, ok)
	assert.Equal(t, [2]int64{128000, 32768}, [2]int64{window, output})

	_, _, ok = served(t.Context(), profilestore.ProviderOpenRouter, "dfmodel")
	assert.False(t, ok)
}
