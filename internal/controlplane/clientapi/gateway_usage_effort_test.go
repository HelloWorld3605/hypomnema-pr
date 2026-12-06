package clientapi

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2174): through the Usage HTTP API, native Antigravity worker turns (including Neon variants and
// seeded variants) expose their shared base model and effort in 24h, 90d and 12m, while requests expose model_base
// and effort and still filter by the full model id.
func TestGatewayUsageAPIExposesBaseAndEffortForVariants(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	g := gatewayOver(t, w.svc)
	w.srv.WithGatewayUsage(g)

	owner, _ := w.token("web", bearertoken.Owner)

	turns := []struct {
		model, wantBase, wantEffort string
	}{
		{"gemini-4-neon-low", "gemini-4-neon", "low"},
		{"gemini-4-neon-medium", "gemini-4-neon", "medium"},
		{"gemini-4-neon-high", "gemini-4-neon", "high"},
		{"gemini-3.1-pro-high", "gemini-3.1-pro", "high"},
		{"gpt-oss-120b-medium", "gpt-oss-120b", "medium"},
	}

	for i, tc := range turns {
		err := g.RecordWorkerTurn(ctx, "dsp_api_variants", modelgateway.WorkerTurn{
			Turn: i + 1, Duration: time.Second, Provider: "antigravity-subscription",
			UpstreamModel: tc.model, AccountID: "acc_1",
			Usage: nodeproto.Usage{Input: 100, Output: 50},
		})
		require.NoError(t, err)
	}

	type usageGroupJSON struct {
		ID     string `json:"id"`
		Base   string `json:"base"`
		Effort string `json:"effort"`
		Counts struct {
			Requests int64 `json:"requests"`
		} `json:"counts"`
	}
	type usageRespJSON struct {
		ByModel []usageGroupJSON `json:"by_model"`
	}

	for _, period := range []openapi.GetGatewayUsageParamsPeriod{"24h", "90d", "12m"} {
		resp, err := owner.GetGatewayUsageWithResponse(ctx, &openapi.GetGatewayUsageParams{Period: period})
		require.NoError(t, err, period)
		require.Equal(t, http.StatusOK, resp.StatusCode(), string(resp.Body))

		var got usageRespJSON
		require.NoError(t, json.Unmarshal(resp.Body, &got))

		byID := map[string]usageGroupJSON{}
		for _, m := range got.ByModel {
			byID[m.ID] = m
		}

		for _, tc := range turns {
			fullID := "antigravity-subscription/" + tc.model
			m, ok := byID[fullID]
			require.True(t, ok, "%s in %s", fullID, period)
			assert.Equal(t, tc.wantBase, m.Base, "%s in %s", fullID, period)
			assert.Equal(t, tc.wantEffort, m.Effort, "%s in %s", fullID, period)
			assert.Equal(t, int64(1), m.Counts.Requests, "%s in %s", fullID, period)
		}
	}

	type reqItemJSON struct {
		Model     string `json:"model"`
		ModelBase string `json:"model_base"`
		Effort    string `json:"effort"`
	}
	type reqListJSON struct {
		Data []reqItemJSON `json:"data"`
	}

	fullHigh := "antigravity-subscription/gemini-4-neon-high"
	reqResp, err := owner.ListGatewayRequestsWithResponse(ctx, &openapi.ListGatewayRequestsParams{
		Period: openapi.ListGatewayRequestsParamsPeriodN24h,
		Model:  &fullHigh,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, reqResp.StatusCode(), string(reqResp.Body))

	var reqList reqListJSON
	require.NoError(t, json.Unmarshal(reqResp.Body, &reqList))
	require.Len(t, reqList.Data, 1)
	assert.Equal(t, fullHigh, reqList.Data[0].Model)
	assert.Equal(t, "gemini-4-neon", reqList.Data[0].ModelBase)
	assert.Equal(t, "high", reqList.Data[0].Effort)
}
