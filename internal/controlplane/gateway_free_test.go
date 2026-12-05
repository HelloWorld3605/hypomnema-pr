package controlplane

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// zenModels is OpenCode's public list of models, GET /zen/v1/models, in the shape it answered on 2026-12-03: big-pickle
// with the limits it gave it then (issue #1764), a free model it gives no limit, and a paid one.
const zenModels = `{"object":"list","data":[
 {"id":"big-pickle","name":"Big Pickle","type":"chat","api":{"chat-completions":{}},
  "limit":{"context":200000,"output":32000},
  "cost":{"text":{"input":{"price":0,"cache":{"read":0}},"output":{"price":0}}}},
 {"id":"free-nolimit","type":"chat","api":{"chat-completions":{}},
  "cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
 {"id":"glm-5.3","name":"GLM-5.3","type":"chat","api":{"chat-completions":{}},
  "limit":{"context":204800,"output":131072},
  "cost":{"text":{"input":{"price":0.6},"output":{"price":2.2}}}}
]}`

// noAccounts is the subscriptions with no account logged in: no vendor's list is known.
type noAccounts struct{}

func (noAccounts) ServedLimits(context.Context, string, string) (int64, int64, bool) {
	return 0, 0, false
}

func (noAccounts) ServedDisplayName(context.Context, string, string) (string, bool) {
	return "", false
}

func (noAccounts) ServedList(context.Context, string) ([]string, time.Time, bool) {
	return nil, time.Time{}, false
}

// Scenario: issue #1764. With no account at all, the hourly update reads OpenCode's public list, and the Models page's
// attributes of the opencode-free provider's model big-pickle are the window and largest output that list gives it,
// through the same wiring the control plane makes (gatewayVendorModels); a free model the list gives no limit stays
// unknown.
func TestAnOpenCodeFreeModelsWindowComesFromTheListTheUpdateRead(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	opencode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/zen/v1/models" {
			http.NotFound(w, r)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(zenModels))
	}))
	t.Cleanup(opencode.Close)

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	vendor, servedLimits, servedNames := gatewayVendorModels(
		noAccounts{}, svc, slog.New(slog.DiscardHandler), opencode.URL,
	)
	gateway := modelgateway.New(db, platform.SystemClock{}, platform.NewID, gatewayProviders(svc),
		func(context.Context, string) (string, error) { return "", nil }).
		WithProviderList(gatewayProviderList(svc)).WithServedLimits(servedLimits).WithServedName(servedNames)

	vendor.Update(ctx)

	p, err := svc.Profiles().GetProvider(ctx, "opencode-free")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"big-pickle", "free-nolimit"}, p.Models, "the update gave the free models")

	resolve := func(upstream string) modelgateway.Resolved {
		t.Helper()

		got, err := gateway.Resolve(ctx, modelgateway.Model{
			Name:    "opencode-free/" + upstream,
			Targets: []modelgateway.Target{{Provider: "opencode-free", UpstreamModel: upstream}},
		})
		require.NoError(t, err)

		return got
	}

	pickle := resolve("big-pickle")
	require.NotNil(t, pickle.ContextWindow.Value, "the window OpenCode's list gives")
	require.NotNil(t, pickle.MaxOutput.Value, "the largest output OpenCode's list gives")
	assert.Equal(t, int64(200000), *pickle.ContextWindow.Value)
	assert.Equal(t, int64(32000), *pickle.MaxOutput.Value)
	assert.Equal(t, modelgateway.SourceOpenCodeGo, pickle.ContextWindow.Source)
	assert.Equal(t, modelgateway.SourceOpenCodeGo, pickle.MaxOutput.Source)
	assert.Equal(t, "Big Pickle", pickle.VendorName)

	none := resolve("free-nolimit")
	assert.Nil(t, none.ContextWindow.Value, "a list with no limit gives none, never 0")
	assert.Nil(t, none.MaxOutput.Value)
}
