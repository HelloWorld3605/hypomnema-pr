package modelgateway

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #2115): keys with no configured RPM or TPM limit never allocate entries in
// keyRateLimiter.windows, preventing memory leaks across ephemeral per-Dispatch keys.
func TestKeyRateLimiterUnlimitedKeysDoNotAllocate(t *testing.T) {
	t.Parallel()

	l := newKeyRateLimiterWithCap(16)
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	for i := range 100 {
		require.NoError(t, l.allow(fmt.Sprintf("ephemeral-%d", i), now, nil, nil))
	}

	assert.Equal(t, 0, l.len(), "unlimited keys must not allocate windows")

	zero := int64(0)
	require.NoError(t, l.allow("zero-limits", now, &zero, &zero))
	assert.Equal(t, 0, l.len(), "non-positive limits must not allocate windows")
}

// Scenario (issue #2115): expired windows (>1m idle) are opportunistically swept on write, and when active keys
// exceed maxKeys, oldest entries are evicted so keyRateLimiter.windows stays strictly bounded.
func TestKeyRateLimiterSweepsExpiredAndBoundsCap(t *testing.T) {
	t.Parallel()

	l := newKeyRateLimiterWithCap(4)
	base := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	rpm := int64(10)

	// Fill to cap (4 active keys).
	for i := range 4 {
		require.NoError(t, l.allow(fmt.Sprintf("k%d", i), base.Add(time.Duration(i)*time.Second), &rpm, nil))
	}
	assert.Equal(t, 4, l.len())

	// Adding a 5th active key within the same minute evicts the oldest key (k0) and stays at cap.
	require.NoError(t, l.allow("k4", base.Add(10*time.Second), &rpm, nil))
	assert.Equal(t, 4, l.len())
	_, hasK0 := l.windows["k0"]
	assert.False(t, hasK0, "oldest key k0 should be evicted when over cap")
	_, hasK4 := l.windows["k4"]
	assert.True(t, hasK4)

	// After >1m idle, writing a new key sweeps all expired windows.
	later := base.Add(2 * time.Minute)
	l.recordTokens("fresh-tpm", later, 100)
	assert.Equal(t, 1, l.len(), "expired windows should be swept on write")
	_, hasFresh := l.windows["fresh-tpm"]
	assert.True(t, hasFresh)
}

// Scenario (issue #2115): Service.recordUsage does not allocate entries in keyRateLimiter.windows when the key
// has no TPM limit (trackTPM == false), while keys with trackTPM == true do record tokens.
func TestRecordUsageSkipsRateLimiterForUnlimitedKeys(t *testing.T) {
	t.Parallel()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := New(db, platform.SystemClock{}, platform.NewID,
		func(_ context.Context, _ string) (ProviderInfo, error) { return ProviderInfo{}, ErrNotFound },
		nil)

	unlimitedKey, _, err := svc.AddKey(t.Context(), "unlimited", []string{"*"}, nil)
	require.NoError(t, err)
	limitedKey, _, err := svc.AddKey(t.Context(), "limited", []string{"*"}, nil)
	require.NoError(t, err)

	require.NoError(t, svc.recordUsage(t.Context(), Usage{
		KeyID: unlimitedKey.ID, Model: "small", Provider: "p1", Attempts: 1, Outcome: OutcomeOK,
		Tokens: Tokens{Prompt: 100, Completion: 50}, trackTPM: false,
	}))
	assert.Equal(t, 0, svc.limiter.len(), "unlimited key usage must not allocate in keyRateLimiter")

	require.NoError(t, svc.recordUsage(t.Context(), Usage{
		KeyID: limitedKey.ID, Model: "small", Provider: "p1", Attempts: 1, Outcome: OutcomeOK,
		Tokens: Tokens{Prompt: 100, Completion: 50}, trackTPM: true,
	}))
	assert.Equal(t, 1, svc.limiter.len(), "TPM-limited key usage must record in keyRateLimiter")
}
