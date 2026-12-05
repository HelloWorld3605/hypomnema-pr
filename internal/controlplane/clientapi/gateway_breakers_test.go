package clientapi

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

type fakeGatewayBreakers struct {
	mu    sync.Mutex
	items []modelgateway.ModelBreakerStatus
}

func (f *fakeGatewayBreakers) ListModelBreakers() []modelgateway.ModelBreakerStatus {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]modelgateway.ModelBreakerStatus, len(f.items))
	copy(out, f.items)
	return out
}

func (f *fakeGatewayBreakers) ResetModelBreaker(provider, model string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	for i, item := range f.items {
		if strings.EqualFold(item.Provider, provider) && strings.EqualFold(item.Model, model) {
			f.items = append(f.items[:i], f.items[i+1:]...)
			return true
		}
	}
	return false
}

func (f *fakeGatewayBreakers) ResetAllModelBreakers() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := len(f.items)
	f.items = nil
	return n
}

func TestGatewayBreakersEndpoints(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	owner, _ := w.token("web", bearertoken.Owner)
	coord, _ := w.token("pi", bearertoken.Coordinator)

	// Unwired gateway returns 503 Unavailable.
	unwired, err := owner.ListGatewayBreakersWithResponse(ctx)
	require.NoError(t, err)
	assert.Equal(t, http.StatusServiceUnavailable, unwired.StatusCode())

	now := time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC)
	breakers := &fakeGatewayBreakers{
		items: []modelgateway.ModelBreakerStatus{
			{
				Provider:      "anthropic",
				Model:         "claude-opus-4",
				State:         "open",
				Failures:      5,
				Cycles:        2,
				RetryAfter:    45 * time.Second,
				CooldownUntil: now.Add(45 * time.Second),
				LastFailure:   now.Add(-15 * time.Second),
				LastError:     "HTTP 529 (overloaded)",
			},
			{
				Provider:    "openrouter",
				Model:       "openai/gpt-5",
				State:       "half_open",
				Failures:    5,
				Cycles:      1,
				LastFailure: now.Add(-35 * time.Second),
				LastError:   "connection reset",
			},
		},
	}
	w.srv.WithGatewayBreakers(breakers)

	// Coordinator is forbidden on both list and reset.
	coordList, err := coord.ListGatewayBreakersWithResponse(ctx)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, coordList.StatusCode())

	coordReset, err := coord.ResetGatewayBreakersWithResponse(ctx, openapi.ResetGatewayBreakersJSONRequestBody{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, coordReset.StatusCode())

	// Owner lists all active breakers.
	listed, err := owner.ListGatewayBreakersWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	require.Len(t, listed.JSON200.Data, 2)

	first := listed.JSON200.Data[0]
	assert.Equal(t, "anthropic", first.Provider)
	assert.Equal(t, "claude-opus-4", first.Model)
	assert.Equal(t, openapi.GatewayBreakerStateOpen, first.State)
	assert.Equal(t, 5, first.Failures)
	assert.Equal(t, 2, first.Cycles)
	assert.Equal(t, 45, first.RetryAfterSeconds)
	require.NotNil(t, first.CooldownUntil)
	assert.True(t, first.CooldownUntil.Equal(now.Add(45*time.Second)))
	require.NotNil(t, first.LastError)
	assert.Equal(t, "HTTP 529 (overloaded)", *first.LastError)

	// Partial reset request is rejected with 400.
	onlyProvider := "anthropic"
	badReset, err := owner.ResetGatewayBreakersWithResponse(ctx, openapi.ResetGatewayBreakersJSONRequestBody{
		Provider: &onlyProvider,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, badReset.StatusCode())

	// Reset one pair returns reset_count=1 and remaining breakers.
	prov, mod := "anthropic", "claude-opus-4"
	oneReset, err := owner.ResetGatewayBreakersWithResponse(ctx, openapi.ResetGatewayBreakersJSONRequestBody{
		Provider: &prov,
		Model:    &mod,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, oneReset.StatusCode(), string(oneReset.Body))
	assert.Equal(t, 1, oneReset.JSON200.ResetCount)
	require.Len(t, oneReset.JSON200.Data, 1)
	assert.Equal(t, "openrouter", oneReset.JSON200.Data[0].Provider)

	// Reset all clears remaining breakers.
	allReset, err := owner.ResetGatewayBreakersWithResponse(ctx, openapi.ResetGatewayBreakersJSONRequestBody{})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, allReset.StatusCode(), string(allReset.Body))
	assert.Equal(t, 1, allReset.JSON200.ResetCount)
	assert.Empty(t, allReset.JSON200.Data)
}
