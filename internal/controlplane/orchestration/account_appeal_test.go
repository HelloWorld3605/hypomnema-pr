package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1841): the link Google gives to appeal a suspended account is kept on the account and listed
// with it, never in a log. An active verification mark owns that one link, so an appeal does not overwrite it; a
// call that works clears the appeal, and a new sign-in does too.
func TestAnAppealLinkIsKeptWithItsAccount(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _, _ := newTestService(t)

	a, err := s.SaveAccountLogin(ctx, AccountLogin{
		Runtime: "antigravity", ExternalID: "google-1", Label: "google",
	}, func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	require.NoError(t, s.SetAccountAppeal(ctx, a.ID, "https://forms.gle/appeal"))

	listed := func() Account {
		t.Helper()

		all, err := s.ListAccounts(ctx)
		require.NoError(t, err)

		for _, account := range all {
			if account.ID == a.ID {
				return account
			}
		}

		require.FailNow(t, "the account is listed")

		return Account{}
	}

	assert.Equal(t, "https://forms.gle/appeal", listed().AppealURL)
	assert.Nil(t, listed().Verification, "an appeal is not a verification mark")

	// A verification mark owns the link; the appeal cannot overwrite it, and clearing an appeal leaves it.
	_, err = s.MarkAccountVerification(ctx, a.ID, 0, "https://accounts.google.com/verify", "verify", time.Hour)
	require.NoError(t, err)
	require.NoError(t, s.SetAccountAppeal(ctx, a.ID, "https://forms.gle/other"))

	marked := listed()
	require.NotNil(t, marked.Verification)
	assert.Equal(t, "https://accounts.google.com/verify", marked.Verification.URL)
	assert.Empty(t, marked.AppealURL)

	cleared, err := s.ClearAccountAppeal(ctx, a.ID)
	require.NoError(t, err)
	assert.False(t, cleared, "a verification mark's link is not an appeal")

	_, err = s.ClearAccountVerification(ctx, a.ID, 0)
	require.NoError(t, err)

	require.NoError(t, s.SetAccountAppeal(ctx, a.ID, "https://forms.gle/appeal"))
	cleared, err = s.ClearAccountAppeal(ctx, a.ID)
	require.NoError(t, err)
	assert.True(t, cleared)
	assert.Empty(t, listed().AppealURL)
}

// Scenario (issue #1841): signing in again clears the appeal of an account Google had suspended, as it clears the
// verification mark.
func TestSigningInAgainClearsAnAppealLink(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _, _ := newTestService(t)

	a, err := s.SaveAccountLogin(ctx, AccountLogin{
		Runtime: "antigravity", ExternalID: "google-1", Label: "google",
	}, func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	require.NoError(t, s.SetAccountAppeal(ctx, a.ID, "https://forms.gle/appeal"))
	require.NoError(t, s.SetVerificationLogin(ctx, a.ID, 1))

	all, err := s.ListAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Empty(t, all[0].AppealURL)
}
