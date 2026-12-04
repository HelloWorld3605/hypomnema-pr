package subscription_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// nodeUsage stands in for a node's `agy -p /usage` (issue #1867).
type nodeUsage struct {
	envelope string
	direct   bool
	err      error
	asked    []string
}

func (u *nodeUsage) ReadUsage(_ context.Context, accountID string) ([]byte, bool, error) {
	u.asked = append(u.asked, accountID)

	if u.direct {
		return nil, false, nil
	}

	return []byte(u.envelope), true, u.err
}

// agy's print envelope of /usage in Orca's fixture shape (antigravity-usage-response.ts): snake_case buckets in
// named groups.
const agyUsage = `{"status":"SUCCESS","conversation_id":"","num_turns":0,"command":{"name":"usage","data":{` +
	`"description":"Quota","groups":[` +
	`{"name":"Gemini Models","buckets":[` +
	`{"id":"gemini-5h","name":"5 hours","window":"5h","remaining_fraction":0,"reset_time":"2026-11-10T11:00:00Z"},` +
	`{"id":"gemini-weekly","name":"Weekly","window":"weekly","remaining_fraction":0.75,` +
	`"reset_time":"2026-11-14T00:00:00Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[` +
	`{"id":"3p-5h","name":"5 hours","window":"5h","remaining_fraction":0.5,"reset_time":"2026-11-10T12:00:00Z"},` +
	`{"id":"3p-weekly","name":"Weekly","window":"weekly","remaining_fraction":1,"reset_time":"2026-11-14T00:00:00Z"}` +
	`]}]}}}`

// Scenario (issue #1867): on agy, an Antigravity account's limits are agy's own /usage, read on a node, with the
// same windows by group as the direct summary; the control plane makes no Cloud Code call for them.
func TestAnAntigravityAccountOnAgyReadsItsLimitsOnANode(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, ideSecret)

	a, err := w.login()
	require.NoError(t, err)

	usage := &nodeUsage{envelope: agyUsage}
	w.vendor.SetAgyUsage(usage)
	w.google.set(func(g *google) {
		g.onRead = func(http.ResponseWriter, *http.Request) bool {
			t.Error("the quota was read from Cloud Code")

			return false
		}
	})

	limits, err := w.subs.Limits(t.Context(), a.ID, true)
	require.NoError(t, err)

	assert.Equal(t, []string{a.ID}, usage.asked)
	assert.Equal(t, []subscription.Window{
		{Name: "5 hours (Gemini)", UsedPercent: 100, ResetsAt: time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC)},
		{Name: "week (Gemini)", UsedPercent: 25, ResetsAt: time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)},
		{Name: "5 hours (Claude & GPT)", UsedPercent: 50, ResetsAt: time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)},
		{Name: "week (Claude & GPT)", ResetsAt: time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)},
	}, limits.Windows)
	assert.Equal(t, time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC),
		w.subs.UsedUpUntil(t.Context(), a.ID, "gemini-3-flash"), "the used-up five hours still rest the group")
}

// Scenario: a node's agy refuses the account's token for /usage: the reading fails as the direct call's 401.
func TestAnAgyUsageAuthFailureIsARefusedToken(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, ideSecret)

	a, err := w.login()
	require.NoError(t, err)

	w.vendor.SetAgyUsage(&nodeUsage{
		err: &subscription.AgyUsageError{Kind: nodeproto.AgyErrAuth, Message: "invalid_grant"},
	})

	_, err = w.subs.Limits(t.Context(), a.ID, true)
	require.ErrorIs(t, err, subscription.ErrLimitsRefused)
}

// Scenario: switched to direct, the limits are read from Cloud Code again.
func TestAnAntigravityAccountServedDirectReadsItsLimitsAsBefore(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, ideSecret)

	a, err := w.login()
	require.NoError(t, err)

	w.vendor.SetAgyUsage(&nodeUsage{direct: true})

	limits, err := w.subs.Limits(t.Context(), a.ID, true)
	require.NoError(t, err)
	assert.Len(t, limits.Windows, 4)
}

// Scenario: the gateway asks an account's pair for agy. A token far from its end is given as it is; one that ends
// within the lead is refreshed first, so agy never refreshes it itself.
func TestAgyCredentialsRefreshATokenThatEndsSoon(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, ideSecret)

	a, err := w.login()
	require.NoError(t, err)

	first, err := w.subs.AgyCredentials(t.Context(), a.ID)
	require.NoError(t, err)
	assert.NotEmpty(t, first.AccessToken)
	assert.NotEmpty(t, first.RefreshToken)
	assert.Equal(t, t0.Add(3599*time.Second), first.Expiry)

	w.clock.advance(45 * time.Minute)

	second, err := w.subs.AgyCredentials(t.Context(), a.ID)
	require.NoError(t, err)
	assert.NotEqual(t, first.AccessToken, second.AccessToken, "refreshed")
	assert.Equal(t, t0.Add(45*time.Minute+3599*time.Second), second.Expiry)
	assert.True(t, strings.HasPrefix(second.RefreshToken, first.RefreshToken[:1]))
}

// Scenario (issue #1949): agy /usage returns Unix epoch 0 ("1970-01-01T00:00:00Z", protobuf's zero Timestamp) for
// unused windows without a reset schedule. Those windows keep zero ResetsAt so the API omits resets_at instead of
// rendering "resets Jan 1, 07:00 AM".
func TestAgyUsageTreatsEpochZeroResetAsAbsent(t *testing.T) {
	t.Parallel()

	w := newAntigravityWorld(t, ideSecret)

	a, err := w.login()
	require.NoError(t, err)

	w.vendor.SetAgyUsage(&nodeUsage{envelope: `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
		`{"name":"Claude and GPT models","buckets":[` +
		`{"id":"3p-5h","name":"5 hours","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},` +
		`{"id":"3p-weekly","name":"Weekly","window":"weekly","remaining_fraction":1,"reset_time":"1969-12-31T23:59:59Z"}]},` +
		`{"name":"Gemini Models","buckets":[` +
		`{"id":"gemini-5h","name":"5 hours","window":"5h","remaining_fraction":0.5,"reset_time":"2026-11-10T11:00:00Z"}` +
		`]}]}}}`})

	limits, err := w.subs.Limits(t.Context(), a.ID, true)
	require.NoError(t, err)
	assert.Equal(t, []subscription.Window{
		{Name: "5 hours (Claude & GPT)", UsedPercent: 0},
		{Name: "week (Claude & GPT)", UsedPercent: 0},
		{Name: "5 hours (Gemini)", UsedPercent: 50, ResetsAt: time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC)},
	}, limits.Windows)
}
