package clientapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario (issue #1867): the Antigravity provider runs agy until the owner switches it; only the owner switches,
// only an Antigravity provider has the mode, and switching back to direct keeps the accounts as they are.
func TestTheOwnerSwitchesAnAntigravityProviderBetweenAgyAndDirect(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	owner, _ := w.token("web", bearertoken.Owner)
	pi, _ := w.token("pi", bearertoken.Coordinator)

	modeOf := func(state *openapi.GatewayEgress, provider string) *openapi.GatewayEgressProviderAntigravityMode {
		t.Helper()

		for _, p := range state.Providers {
			if p.Provider == provider {
				return p.AntigravityMode
			}
		}

		t.Fatalf("no provider %s", provider)

		return nil
	}

	listed, err := owner.GetGatewayEgressWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.StatusCode(), string(listed.Body))
	require.NotNil(t, modeOf(listed.JSON200, "antigravity-subscription"))
	assert.Equal(t, openapi.GatewayEgressProviderAntigravityModeAgy, *modeOf(listed.JSON200, "antigravity-subscription"),
		"agy by default")
	assert.Nil(t, modeOf(listed.JSON200, "claude-subscription"), "only Antigravity has the mode")

	denied, err := pi.SetGatewayAntigravityModeWithResponse(ctx, "antigravity-subscription",
		openapi.GatewayAntigravityModeChoice{Mode: openapi.GatewayAntigravityModeChoiceModeDirect})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, denied.StatusCode(), "only the owner")

	direct, err := owner.SetGatewayAntigravityModeWithResponse(ctx, "antigravity-subscription",
		openapi.GatewayAntigravityModeChoice{Mode: openapi.GatewayAntigravityModeChoiceModeDirect})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, direct.StatusCode(), string(direct.Body))
	assert.Equal(t, openapi.GatewayEgressProviderAntigravityModeDirect,
		*modeOf(direct.JSON200, "antigravity-subscription"))

	other, err := owner.SetGatewayAntigravityModeWithResponse(ctx, "claude-subscription",
		openapi.GatewayAntigravityModeChoice{Mode: openapi.GatewayAntigravityModeChoiceModeAgy})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, other.StatusCode(), "not an Antigravity provider")

	back, err := owner.SetGatewayAntigravityModeWithResponse(ctx, "antigravity-subscription",
		openapi.GatewayAntigravityModeChoice{Mode: openapi.GatewayAntigravityModeChoiceModeAgy})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, back.StatusCode(), string(back.Body))
	assert.Equal(t, openapi.GatewayEgressProviderAntigravityModeAgy, *modeOf(back.JSON200, "antigravity-subscription"))
}
