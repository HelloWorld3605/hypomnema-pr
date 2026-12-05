package clientapi

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Scenario: the owner creates a gateway key with expiration, RPM/TPM limits, and token quota;
// updates and clears policies via PATCH; rotates the secret in place with Cache-Control: no-store;
// and resets the quota watermark without deleting the key.
func TestGatewayKeyPolicyRotateAndResetQuotaAPI(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	g := gatewayOver(t, w.svc)
	w.srv.WithGatewayKeys(g)
	owner, _ := w.token("web", bearertoken.Owner)

	exp := time.Date(2027, 1, 15, 12, 0, 0, 0, time.UTC)
	rpm := 60
	tpm := 100000
	quota := 2000000

	created, err := owner.CreateGatewayKeyWithResponse(ctx, openapi.NewGatewayKey{
		Name:       "policy-api",
		ExpiresAt:  &exp,
		RpmLimit:   &rpm,
		TpmLimit:   &tpm,
		TokenQuota: &quota,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, created.StatusCode())
	require.NotNil(t, created.JSON201)
	keyID := created.JSON201.Key.Id
	firstSecret := created.JSON201.Secret

	require.NotNil(t, created.JSON201.Key.ExpiresAt)
	assert.Equal(t, exp, created.JSON201.Key.ExpiresAt.UTC())
	assert.Equal(t, 60, *created.JSON201.Key.RpmLimit)
	assert.Equal(t, 100000, *created.JSON201.Key.TpmLimit)
	assert.Equal(t, 2000000, *created.JSON201.Key.TokenQuota)
	assert.Nil(t, created.JSON201.Key.QuotaResetAt)

	// Rotate in place: Cache-Control: no-store, same ID, new secret.
	rotated, err := owner.RotateGatewayKeyWithResponse(ctx, keyID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rotated.StatusCode())
	require.NotNil(t, rotated.JSON200)
	assert.Equal(t, "no-store", rotated.HTTPResponse.Header.Get("Cache-Control"))
	assert.Equal(t, keyID, rotated.JSON200.Key.Id)
	assert.NotEqual(t, firstSecret, rotated.JSON200.Secret)

	// Reset quota watermark.
	reset, err := owner.ResetGatewayKeyQuotaWithResponse(ctx, keyID)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, reset.StatusCode())
	require.NotNil(t, reset.JSON200)
	assert.NotNil(t, reset.JSON200.QuotaResetAt)

	// Clear policy fields via PATCH (0 / "").
	clearStr := ""
	zero := 0
	updated, err := owner.UpdateGatewayKeyWithResponse(ctx, keyID, openapi.GatewayKeyUpdate{
		ExpiresAt:  &clearStr,
		RpmLimit:   &zero,
		TpmLimit:   &zero,
		TokenQuota: &zero,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, updated.StatusCode())
	require.NotNil(t, updated.JSON200)
	assert.Nil(t, updated.JSON200.ExpiresAt)
	assert.Nil(t, updated.JSON200.RpmLimit)
	assert.Nil(t, updated.JSON200.TpmLimit)
	assert.Nil(t, updated.JSON200.TokenQuota)
}
