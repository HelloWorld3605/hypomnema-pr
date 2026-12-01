package listening_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/signin"
)

// Issue #1618, follow-ups of the review of PR #1617 (issue #1611).

// An account signed out between the backend's probe and the read's own look at the account's state inside its turn:
// the skip each read makes of that state keeps it a setup never done, as the probe's skip does, so a stream that only
// search cards serve after it stays as read. The jar is still in the vault, as it was when LinkedIn's tab opened; no
// account row is kept.
func TestASignOutInTheTurnStaysASetupNeverDone(t *testing.T) {
	t.Parallel()

	jar, err := signin.Encode([]browser.Cookie{{Name: "li_at", Value: "made-up", Domain: ".linkedin.com"}})
	require.NoError(t, err)

	secrets := newVault()
	secrets.secrets["listening-"+listening.SourceLinkedIn] = jar

	s := listening.New(listening.Config{
		Platforms: listening.SignedSources(listening.Endpoints{}, siteClient), Now: newClock().Now, Sleep: noSleep,
		Browser: newBrowser(), Secrets: secrets,
	})

	for read, f := range listening.NotReadyInTurn(t.Context(), s, listening.SourceLinkedIn) {
		require.NotNil(t, f, read)
		assert.Equal(t, listening.CodeNeedLogin, f.Code, read)
		assert.True(t, listening.Unset(f), "%s keeps the setup never done", read)
	}
}

// An account whose row is kept but whose jar is gone from the vault: its cause is unknown, so it is a failure, not a
// setup never done, and the cards after it are partial with need_login. Nothing guesses "never signed in" from it.
func TestAJarGoneFromTheVaultIsAFailure(t *testing.T) {
	rig := newSignedRig(t)
	rig.signInX(t)
	require.NoError(t, rig.vault.Delete(t.Context(), "listening-"+listening.SourceX))

	cov := servedByCards(t, rig.search(t, listening.SourceX), listening.SourceX)
	require.Len(t, cov.Streams[0].Tried, 2)
	assert.Equal(t, listening.BackendXGraphQL, cov.Streams[0].Tried[0].Backend)
	assert.Equal(t, string(listening.CodeNeedLogin), cov.Streams[0].Tried[0].Result)
	assert.Equal(t, listening.StatePartial, cov.State)
	assert.Equal(t, listening.CodeNeedLogin, cov.Code)
}
