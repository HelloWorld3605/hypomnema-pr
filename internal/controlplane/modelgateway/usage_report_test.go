package modelgateway_test

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// Scenario: the owner opens the Usage page after a day of Claude Code on the
// Claude subscription: one answer, and one Anthropic refused. Each request
// records the account that served it, the refused one Anthropic's message;
// the page's day counts both, a bar an hour, and by model, key and account;
// the requests list shows the refused one alone when asked for failures.
func TestTheUsagePageCountsWhatTheGatewayServed(t *testing.T) {
	t.Parallel()

	calls := 0
	backend, _, _ := anthropicBackend(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`)

			return
		}

		stream(claudeHello...)(w, r)
	})
	g := newClaudeGateway(t, backend, &accounts{})

	status, _, body := g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(g.key)...)
	require.Equal(t, http.StatusOK, status, body)

	status, _, _ = g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(g.key)...)
	require.Equal(t, http.StatusBadRequest, status)

	report, err := g.svc.Usage(t.Context(), "24h", 0)
	require.NoError(t, err)
	assert.Equal(t, int64(2), report.Totals.Requests)
	assert.Equal(t, int64(1), report.Totals.Failed)
	assert.Equal(t, int64(16), report.Totals.Prompt)
	assert.Equal(t, int64(4), report.Totals.Cached)
	assert.Len(t, report.Buckets, 24, "a bar an hour")
	assert.Equal(t, int64(2), report.Buckets[23].Requests, "both are in the last hour")

	require.Len(t, report.ByModel, 1)
	assert.Equal(t, "sol", report.ByModel[0].Name)
	require.Len(t, report.ByKey, 1)
	assert.Equal(t, "pi", report.ByKey[0].Name)
	require.Len(t, report.ByAccount, 1)
	assert.Equal(t, "acc_1", report.ByAccount[0].ID)
	assert.Equal(t, int64(2), report.ByAccount[0].Requests)

	all, more, err := g.svc.UsageRequests(t.Context(), "24h", modelgateway.UsageRequestsFilter{}, 50, 0)
	require.NoError(t, err)
	assert.False(t, more)
	require.Len(t, all, 2)
	assert.Equal(t, "acc_1", all[0].AccountID)

	// The answer is priced as the provider's model, Claude Sonnet 5.5: 12 in,
	// 4 of 16 read from the cache, 7 out, at its API price. It is found by its
	// status: both requests may carry the same millisecond, and then the list's
	// order between them is the ids', which are random.
	i := slices.IndexFunc(all, func(r modelgateway.Usage) bool { return r.Status == http.StatusOK })
	require.GreaterOrEqual(t, i, 0, "the answered request is listed")
	answered := all[i]
	require.NotNil(t, answered.CostMicros)
	assert.Equal(t, "claude-sonnet-5-5", answered.PricedModel)
	assert.Equal(t, int64(94), *answered.CostMicros, "12×2 + 4×0.1 + 7×10 micro-dollars")
	assert.Equal(t, int64(94), report.Totals.CostMicros)
	assert.Zero(t, report.Totals.Unpriced)

	failed, _, err := g.svc.UsageRequests(t.Context(), "24h", modelgateway.UsageRequestsFilter{FailedOnly: true}, 50, 0)
	require.NoError(t, err)
	require.Len(t, failed, 1)
	assert.Equal(t, "prompt is too long", failed[0].Error)
	assert.Equal(t, http.StatusBadRequest, failed[0].Status)

	page, more, err := g.svc.UsageRequests(t.Context(), "24h", modelgateway.UsageRequestsFilter{}, 1, 0)
	require.NoError(t, err)
	assert.Len(t, page, 1)
	assert.True(t, more, "an older request follows")

	_, err = g.svc.Usage(t.Context(), "1y", 0)
	require.Error(t, err)
}

func TestCacheShareUsesOnlyMeasuredRequests(t *testing.T) {
	t.Parallel()

	var calls atomic.Int64
	backend, _ := claudeBackend(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			stream(
				event(`{"type":"message_start","message":{"id":"msg_2",`+
					`"usage":{"input_tokens":120,"cache_read_input_tokens":40}}}`),
				claudeHello[2],
				claudeHello[6],
			)(w, r)

			return
		}

		stream(claudeHello...)(w, r)
	})
	g := newClaudeGateway(t, backend, &accounts{})

	status, _, body := g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(g.key)...)
	require.Equal(t, http.StatusOK, status, body)

	status, _, body = g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(g.key)...)
	require.Equal(t, http.StatusOK, status, body)

	for _, period := range []string{"24h", "90d", "12m"} {
		report, err := g.svc.Usage(t.Context(), period, 0)
		require.NoError(t, err, period)
		require.Len(t, report.ByModel, 1)
		require.Len(t, report.ByKey, 1)
		require.Len(t, report.ByAccount, 1)

		for _, counts := range []modelgateway.UsageCounts{
			report.Totals, report.Buckets[len(report.Buckets)-1].UsageCounts,
			report.ByModel[0].UsageCounts, report.ByKey[0].UsageCounts, report.ByAccount[0].UsageCounts,
		} {
			assert.Equal(t, int64(2), counts.Requests, period)
			assert.Equal(t, int64(176), counts.Prompt, period)
			assert.Equal(t, int64(1), counts.EstimatedRequests, period)
			assert.Equal(t, int64(160), counts.EstimatedPrompt, period)
			assert.Equal(t, int64(16), counts.MeasuredPrompt, period)
			assert.Equal(t, int64(4), counts.Cached, period)
			assert.Greater(t, counts.Completion, int64(7), period)
			assert.Greater(t, counts.CostMicros, int64(94), period)
		}
	}
}

// Scenario: a request served by an API provider records no account.
func TestAnAPIProviderRequestRecordsNoAccount(t *testing.T) {
	t.Parallel()

	p, _ := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, p)

	status, _, body := g.call(t, g.key, `{"model":"gpt","messages":[]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, g.lastUsage(t).AccountID)
}

// Scenario (issue #626): over a day the VMAP Bot's chat started pi twice, each time with a new key, a worker ran a
// Task, and a script used the owner's key "pi". The usage by key counts the Bot's two keys as the Bot, the worker's
// as the workers, and the owner's key under its name.
func TestTheUsageByKeyIsByBotWorkersAndTheOwnersKeys(t *testing.T) {
	t.Parallel()

	backend, _, _ := anthropicBackend(t, stream(claudeHello...))
	g := newClaudeGateway(t, backend, &accounts{})
	ctx := t.Context()

	ask := func(key string) {
		t.Helper()

		status, _, body := g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(key)...)
		require.Equal(t, http.StatusOK, status, body)
	}

	g.chat(t, "cht_vmap", "bot_vmap")

	// Each start of the chat's pi has its own key, and the earlier one stops working.
	for range 2 {
		_, key, err := g.svc.AddChatKey(ctx, "cht_vmap", "bot_vmap", "")
		require.NoError(t, err)
		ask(key)
	}

	worker, err := g.svc.AddDispatchKey(ctx, "dsp_1", "sol")
	require.NoError(t, err)
	ask(worker)
	ask(g.key)

	report, err := g.svc.Usage(ctx, "24h", 0)
	require.NoError(t, err)

	byKey := map[string]int64{}
	for _, k := range report.ByKey {
		if k.Name == "pi" {
			assert.True(t, strings.HasPrefix(k.ID, "gwk"), "the owner's key is its own row: %s", k.ID)
		}

		byKey[k.Name+"|"+map[bool]string{true: k.ID, false: "key"}[k.Name == ""]] = k.Requests
	}

	assert.Equal(t, map[string]int64{"|bot_vmap": 2, "|workers": 1, "pi|key": 1}, byKey)
}

// Scenario: the owner filters the Request Logs table by status (ok, failed, retried),
// provider, model, key_id, account_id, and substring search.
func TestUsageRequestsFilterByFacetsAndSearch(t *testing.T) {
	t.Parallel()

	calls := 0
	backend, _, _ := anthropicBackend(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(
				w, `{"type":"error","error":{"type":"invalid_request_error","message":"context window exceeded"}}`,
			)

			return
		}

		stream(claudeHello...)(w, r)
	})
	g := newClaudeGateway(t, backend, &accounts{})
	ctx := t.Context()

	workerKey, err := g.svc.AddDispatchKey(ctx, "dsp_filter", "sol")
	require.NoError(t, err)

	// 1) OK request on owner's key
	status, _, body := g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(g.key)...)
	require.Equal(t, http.StatusOK, status, body)
	// 2) Failed request on worker key
	status, _, _ = g.send(t, "/v1/messages", claudeCodeAsk, claudeCodeHeaders(workerKey)...)
	require.Equal(t, http.StatusBadRequest, status)

	all, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{}, 50, 0)
	require.NoError(t, err)
	require.Len(t, all, 2)

	okRows, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{Status: "ok"}, 50, 0)
	require.NoError(t, err)
	require.Len(t, okRows, 1)
	assert.Equal(t, modelgateway.OutcomeOK, okRows[0].Outcome)

	failedRows, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{Status: "failed"}, 50, 0)
	require.NoError(t, err)
	require.Len(t, failedRows, 1)
	assert.Equal(t, modelgateway.OutcomeUpstreamError, failedRows[0].Outcome)

	retriedRows, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{Status: "retried"}, 50, 0)
	require.NoError(t, err)
	assert.Empty(t, retriedRows)

	byProvider, _, err := g.svc.UsageRequests(
		ctx, "24h", modelgateway.UsageRequestsFilter{Provider: okRows[0].Provider}, 50, 0,
	)
	require.NoError(t, err)
	assert.Len(t, byProvider, 2)

	byOtherProvider, _, err := g.svc.UsageRequests(
		ctx, "24h", modelgateway.UsageRequestsFilter{Provider: "nonexistent"}, 50, 0,
	)
	require.NoError(t, err)
	assert.Empty(t, byOtherProvider)

	byModel, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{Model: "sol"}, 50, 0)
	require.NoError(t, err)
	assert.Len(t, byModel, 2)

	byKey, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{KeyID: okRows[0].KeyID}, 50, 0)
	require.NoError(t, err)
	require.Len(t, byKey, 1)
	assert.Equal(t, okRows[0].ID, byKey[0].ID)

	byAccount, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{AccountID: "acc_1"}, 50, 0)
	require.NoError(t, err)
	assert.Len(t, byAccount, 2)

	bySearch, _, err := g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{Search: "WINDOW EXCEEDED"}, 50, 0)
	require.NoError(t, err)
	require.Len(t, bySearch, 1)
	assert.Equal(t, failedRows[0].ID, bySearch[0].ID)

	_, _, err = g.svc.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{Status: "bogus"}, 50, 0)
	require.ErrorIs(t, err, modelgateway.ErrInvalid)
}
