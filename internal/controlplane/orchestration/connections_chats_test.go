package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #1412): a git host's token is connected from a terminal with the same choice of "Use in chats" as
// every other account: a new one starts off, a choice is saved with it, connecting again with no choice keeps the
// label's own, and with a choice takes it.
func TestAGitHostConnectionTakesTheChoiceMadeWhileConnecting(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	on, off := true, false

	work, err := w.s.SetConnection(ctx, "github.com", "work", "", "s1", nil)
	require.NoError(t, err)
	assert.False(t, work.Chats, "a git host's new token starts off")

	team, err := w.s.SetConnection(ctx, "github.com", "team", "", "s2", &on)
	require.NoError(t, err)
	assert.True(t, team.Chats)

	team, err = w.s.SetConnection(ctx, "github.com", "team", "", "s3", nil)
	require.NoError(t, err)
	assert.True(t, team.Chats, "connecting again with no choice keeps it")

	team, err = w.s.SetConnection(ctx, "github.com", "team", "", "s3", &off)
	require.NoError(t, err)
	assert.False(t, team.Chats, "connecting again with a choice takes it")
}

// Scenario (issue #1412): Connections made before the change keep their switch, off or on, whatever their kind:
// nothing is filled in after the upgrade, and connecting them again with no choice keeps it.
func TestConnectionsMadeBeforeKeepTheirSwitch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.db.ExecContext(ctx, `INSERT INTO connections (integration, label, account, secret, chats, created_at,
		updated_at) VALUES
		('whatsapp', 'off', '+99966100001', 'conn-whatsapp-off', 0, 100, 100),
		('whatsapp', 'on', '+99966100002', 'conn-whatsapp-on', 1, 100, 100),
		('google', 'off', 'sam@example.com', 'conn-google-off', 0, 100, 100),
		('google', 'on', 'sam@example.com', 'conn-google-on', 1, 100, 100)`)
	require.NoError(t, err)

	require.NoError(t, Migrate(ctx, w.db))

	for _, c := range []Connection{
		{Integration: "whatsapp", Label: "off", Account: "+99966100001", Secret: "conn-whatsapp-off"},
		{Integration: "whatsapp", Label: "on", Account: "+99966100002", Secret: "conn-whatsapp-on"},
		{Integration: "google", Label: "off", Account: "sam@example.com", Secret: "conn-google-off"},
		{Integration: "google", Label: "on", Account: "sam@example.com", Secret: "conn-google-on"},
	} {
		before, err := w.s.ConnectionOf(ctx, c.Integration, c.Label)
		require.NoError(t, err)
		assert.Equal(t, c.Label == "on", before.Chats, "%s:%s after the upgrade", c.Integration, c.Label)

		again, err := w.s.SaveServiceConnection(ctx, c, nil)
		require.NoError(t, err)
		assert.Equal(t, c.Label == "on", again.Chats, "%s:%s connected again", c.Integration, c.Label)
	}
}
