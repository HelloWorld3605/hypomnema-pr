//go:build unix

package coordinator

// A launcher of the owner's own may leave a process behind that still holds pi's output (review of PR #1541, the
// final review's P2; issue #1570): the default launcher's bubblewrap box ends with it (--die-with-parent, a PID
// namespace), another launcher's child does not.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Scenario: the launcher leaves a child that holds pi's stdout and stderr for five minutes, and the chat is deleted.
// pi exits once its stdin closes; Stop returns once the pipes are given up, stopTimeout after pi exited, not when
// the child lets them go; the chat reads as having no pi, and its key ends.
func TestStopDoesNotWaitForAChildThatHoldsPisOutput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child")
	script := `sleep 300 & echo $! > '` + pidFile + `'
exec "$0" fake-pi "$@"`

	keys := &fakeKeys{}
	svc, _ := newStore(t)
	sup := New(svc, Config{Command: []string{"sh", "-c", script, os.Args[0]}, Keys: keys})
	ctx := t.Context()

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	_, err = sup.procFor(ctx, chat.ID)
	require.NoError(t, err)

	b, err := os.ReadFile(pidFile) //nolint:gosec // the test's own directory
	require.NoError(t, err)
	child, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })

	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "hello")
	require.NoError(t, err)
	require.NoError(t, sup.deliver(ctx, chat.ID))
	waitFor(t, svc, chat.ID, orchestration.ChatCoordinator, "echo: hello")

	started := time.Now()

	require.True(t, within(stopTimeout+10*time.Second, func() { sup.Stop(chat.ID) }),
		"Stop waited for the child that holds pi's output")
	t.Logf("Stop returned after %s", time.Since(started).Round(time.Millisecond))

	require.NoError(t, syscall.Kill(child, 0), "the child still runs and holds the output")

	_, ok := sup.Key(chat.ID)
	assert.False(t, ok, "no pi runs for the chat")
	require.Eventually(t, func() bool { return keys.ended("gwk_1") }, 10*time.Second, 20*time.Millisecond,
		"the key ends with the pi")
}
