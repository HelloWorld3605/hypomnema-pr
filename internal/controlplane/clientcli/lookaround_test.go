package clientcli

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// fakeLooks starts a look by recording it, and says the next look is at noon: no model runs.
type fakeLooks struct {
	svc    *orchestration.Service
	looked []string
}

func (f *fakeLooks) LookNow(ctx context.Context, bot string) (orchestration.LookRun, error) {
	f.looked = append(f.looked, bot)

	return f.svc.StartLook(ctx, bot, time.Time{}, orchestration.LookByHand)
}

func (f *fakeLooks) NextLook(ctx context.Context, bot string) (time.Time, error) {
	l, err := f.svc.LookAround(ctx, bot)
	if err != nil || !l.On {
		return time.Time{}, err
	}

	return time.Date(2026, 12, 4, 5, 0, 0, 0, time.UTC), nil
}

func (f *fakeLooks) Zone() *time.Location { return time.UTC }

// Scenario: issue #1811. The owner reads the main Bot's Look around, on by default; turns another Bot's on, every
// 2 hours in his zone with a focus, from bots set, which saves no other setting; reads it with bots look and looks
// around now. pi, with a coordinator's token, reads it but can neither change it nor look by hand.
func TestLookAroundFromTheCLI(t *testing.T) {
	t.Parallel()

	looks := &fakeLooks{}
	w := newWorldWith(t, nil, func(srv *clientapi.Server) { srv.WithLookAround(looks) })
	looks.svc = w.svc
	w.login(t, bearertoken.Owner)

	out, err := w.cmd(t, "bots", "show", "coordinator")
	require.NoError(t, err)
	assert.Contains(t, out, "look around: on, every 4h, 8 AM to 8 PM UTC, next ")

	_, err = w.cmd(t, "bots", "set", "vmap", "--effort", "high")
	require.NoError(t, err)

	out, err = w.cmd(t, "bots", "show", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "look around: off", "another Bot starts off")

	var versions openapi.BotVersionList
	w.jsonCmd(t, &versions, "", "bots", "versions", "vmap")
	saved := len(versions.Data)

	out, err = w.cmd(t, "bots", "set", "vmap", "--look-around", "on", "--look-around-every", "2h",
		"--look-around-focus", "pull requests waiting on me", "--look-around-zone", "Asia/Ho_Chi_Minh")
	require.NoError(t, err)
	assert.Contains(t, out, "look around: on, every 2h, 8 AM to 8 PM Asia/Ho_Chi_Minh, next ")
	assert.Contains(t, out, "looking for: pull requests waiting on me")

	w.jsonCmd(t, &versions, "", "bots", "versions", "vmap")
	assert.Len(t, versions.Data, saved, "the look around is no setting of the Bot's: no version is saved")

	for _, bad := range [][]string{
		{"--look-around", "maybe"}, {"--look-around-every", "3h"}, {"--look-around-zone", "Mars/Olympus"},
	} {
		_, err = w.cmd(t, append([]string{"bots", "set", "vmap"}, bad...)...)
		require.Error(t, err, bad)
	}

	var look openapi.LookAround
	w.jsonCmd(t, &look, "", "bots", "look", "vmap")
	assert.True(t, look.On)
	assert.Equal(t, openapi.LookEvery2h, look.Every)
	assert.Equal(t, "Asia/Ho_Chi_Minh", look.Zone)
	assert.Equal(t, "Asia/Ho_Chi_Minh", *look.ZoneUsed)
	assert.True(t, look.Stored)
	assert.Empty(t, look.Looks)

	out, err = w.cmd(t, "bots", "look", "vmap", "--now")
	require.NoError(t, err)
	assert.Contains(t, out, "looking around; its suggestions come to your Inbox")
	assert.Equal(t, []string{look.BotId}, looks.looked)

	out, err = w.cmd(t, "bots", "look", "vmap")
	require.NoError(t, err)
	assert.Contains(t, out, "manual\trunning\tfound 0, suggested 0")

	_, err = w.cmd(t, "bots", "look", "vmap", "--now")
	require.ErrorContains(t, err, "looking around already", "one look of a Bot at a time")

	pi := &world{svc: w.svc, url: w.url, home: filepath.Join(t.TempDir(), "coordinator")}
	pi.login(t, bearertoken.Coordinator)

	_, err = pi.cmd(t, "bots", "look", "vmap")
	require.NoError(t, err, "pi reads it")

	_, err = pi.cmd(t, "bots", "set", "vmap", "--look-around", "off")
	require.ErrorContains(t, err, "forbidden")

	_, err = pi.cmd(t, "bots", "look", "coordinator", "--now")
	require.ErrorContains(t, err, "forbidden")
}
