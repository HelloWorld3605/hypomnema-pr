package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1841): the link Google gives to appeal a suspended account is kept on the account and listed
// with it, never in a log; a call that works clears it, and clearing it leaves a verification mark's link alone.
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

	// A verification mark that came after takes the link; clearing an appeal leaves the mark's.
	_, err = s.MarkAccountVerification(ctx, a.ID, 0, "https://accounts.google.com/verify", "verify", time.Hour)
	require.NoError(t, err)

	marked := listed()
	require.NotNil(t, marked.Verification)
	assert.Equal(t, "https://accounts.google.com/verify", marked.Verification.URL)
	assert.Empty(t, marked.AppealURL)

	cleared, err := s.ClearAccountAppeal(ctx, a.ID, "https://accounts.google.com/verify")
	require.NoError(t, err)
	assert.False(t, cleared, "a verification mark's link is not an appeal")

	_, err = s.ClearAccountVerification(ctx, a.ID, 0)
	require.NoError(t, err)

	require.NoError(t, s.SetAccountAppeal(ctx, a.ID, "https://forms.gle/appeal"))

	// A call that started before a newer appeal cannot erase it (OmniRoute's antigravityVerificationState.ts:64).
	cleared, err = s.ClearAccountAppeal(ctx, a.ID, "https://forms.gle/older")
	require.NoError(t, err)
	assert.False(t, cleared, "a newer appeal is kept")
	assert.Equal(t, "https://forms.gle/appeal", listed().AppealURL)

	cleared, err = s.ClearAccountAppeal(ctx, a.ID, "https://forms.gle/appeal")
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

// Scenario (issue #1841, review of PR #1862): Google wanted an account verified, and the gateway's next try under it
// is refused with a typed TOS_VIOLATION and a link to appeal. The newest link Google gave is the one kept and shown,
// as OmniRoute records whichever verification or appeal link came last on the connection
// (open-sse/handlers/chatCore/antigravityVerificationState.ts:34-48): the account is listed with the appeal, no longer
// with a Verify mark. On the reviewed head the appeal was dropped while the mark stood.
func TestAnAppealOnAnAccountToVerifyIsKept(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	s, _, _ := newTestService(t)

	a, err := s.SaveAccountLogin(ctx, AccountLogin{
		Runtime: "antigravity", ExternalID: "google-1", Label: "google",
	}, func(id string) string { return "vault:" + id })
	require.NoError(t, err)

	_, err = s.MarkAccountVerification(ctx, a.ID, 0, "https://accounts.google.com/verify", "verify", time.Hour)
	require.NoError(t, err)
	require.NoError(t, s.SetAccountAppeal(ctx, a.ID, "https://forms.gle/appeal"))

	all, err := s.ListAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "https://forms.gle/appeal", all[0].AppealURL, "the appeal link is kept")
	assert.Nil(t, all[0].Verification, "the newer appeal replaces the mark's link")
}
