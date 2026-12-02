//go:build unix

package coordinator

// A pi that starts slowly holds up nothing but its own chat (issue #1520): the launcher (deploy/coordinator/
// hypomnema-pi) waits for `hypomnema pi-models` before it execs pi, and on zm one start took over a minute.

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// promptly bounds a call that must not wait for another chat's start.
const promptly = time.Second

// heldStarts is a launcher whose start of a chat's pi waits while the chat is held, as a slow `hypomnema
// pi-models` does, and then runs the fake pi. A chat made slow to exit keeps its launcher, and so pi's output, open a
// while after pi exits, as a wedged launcher does.
type heldStarts struct {
	dir string
}

func newHeldStarts(t *testing.T) *heldStarts {
	t.Helper()

	return &heldStarts{dir: t.TempDir()}
}

// command is Config.Command: the chat's id is $1, and the fake pi is given it and the flags after it.
func (h *heldStarts) command() []string {
	script := `d='` + h.dir + `'
if [ -e "$d/hold-$1" ]; then
  echo "$1" >> "$d/held"
  while [ -e "$d/hold-$1" ]; do sleep 0.02; done
fi
echo "$1" >> "$d/launched"
if [ -e "$d/slow-exit-$1" ]; then
  "$0" fake-pi "$@"
  sleep 2
  exit 0
fi
exec "$0" fake-pi "$@"`

	return []string{"sh", "-c", script, os.Args[0]}
}

// hold makes the chat's next starts wait until release; the test's end releases it.
func (h *heldStarts) hold(t *testing.T, chatID string) {
	t.Helper()

	require.NoError(t, os.WriteFile(h.hold0(chatID), nil, 0o600))
	t.Cleanup(func() { h.release(chatID) })
}

// slowExit makes the chat's pi take two seconds to be seen to exit once stopped.
func (h *heldStarts) slowExit(t *testing.T, chatID string) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(h.dir, "slow-exit-"+chatID), nil, 0o600))
}

func (h *heldStarts) hold0(chatID string) string { return filepath.Join(h.dir, "hold-"+chatID) }

func (h *heldStarts) release(chatID string) { _ = os.Remove(h.hold0(chatID)) }

// releaseAll lets every held start go.
func (h *heldStarts) releaseAll() {
	held, _ := filepath.Glob(filepath.Join(h.dir, "hold-*"))
	for _, f := range held {
		_ = os.Remove(f)
	}
}

// lines are the chats written to the file name, a line a start.
func (h *heldStarts) lines(name string) []string {
	b, err := os.ReadFile(filepath.Join(h.dir, name)) //nolint:gosec // the test's own directory
	if err != nil {
		return nil
	}

	return strings.Fields(string(b))
}

// waitHeld waits until n starts are held.
func (h *heldStarts) waitHeld(t *testing.T, n int) {
	t.Helper()

	require.Eventually(t, func() bool { return len(h.lines("held")) >= n }, 10*time.Second, 10*time.Millisecond,
		"%d starts held", n)
}

// launched counts the pi processes the launcher ran for the chat.
func (h *heldStarts) launched(chatID string) int {
	n := 0

	for _, id := range h.lines("launched") {
		if id == chatID {
			n++
		}
	}

	return n
}

// within runs f and says whether it returned within d; one that did not runs on.
func within(d time.Duration, f func()) bool {
	done := make(chan struct{})

	go func() {
		defer close(done)
		f()
	}()

	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// runHeld runs a supervisor of held starts on svc until the test ends; the starts it holds are let go first.
func runHeld(t *testing.T, svc *orchestration.Service, h *heldStarts, cfg Config) *Supervisor {
	t.Helper()

	cfg.Command = h.command()
	sup := New(svc, cfg)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- sup.Run(ctx) }()

	t.Cleanup(func() {
		h.releaseAll()
		cancel()
		require.NoError(t, <-done)
	})

	return sup
}

// Scenario (#1520, measured on main: 2.84 s for a 3 s start): one chat's pi starts slowly; another chat's page,
// which reads Working, answers meanwhile.
func TestASlowStartHoldsUpNoOtherChatsRead(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)

	slow, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	other, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	sup := runHeld(t, svc, h, Config{})
	h.hold(t, slow.ID)

	_, err = svc.AddChatMessage(ctx, slow.ID, orchestration.ChatOwner, "hello")
	require.NoError(t, err)
	h.waitHeld(t, 1)

	require.True(t, within(promptly, func() { sup.Working(other.ID) }),
		"the other chat's Working waited for the slow start")

	h.release(slow.ID)
	waitFor(t, svc, slow.ID, orchestration.ChatCoordinator, "echo: hello")
}

// Scenario (#1520, the serial pass, measured on main: 3.03 s for a 3 s start): a message to another chat, whose pi
// runs, written while one chat's pi starts slowly, is answered within 1.5 s, before that start ends. The other
// chat's pi is started first, so that the bound holds the delivery alone, not a start of its own, which a build with
// -race makes slow.
func TestASlowStartDelaysNoOtherChatsReply(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)

	slow, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	other, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	runHeld(t, svc, h, Config{})

	_, err = svc.AddChatMessage(ctx, other.ID, orchestration.ChatOwner, "first")
	require.NoError(t, err)
	waitFor(t, svc, other.ID, orchestration.ChatCoordinator, "echo: first")

	h.hold(t, slow.ID)

	_, err = svc.AddChatMessage(ctx, slow.ID, orchestration.ChatOwner, "hello")
	require.NoError(t, err)
	h.waitHeld(t, 1)

	_, err = svc.AddChatMessage(ctx, other.ID, orchestration.ChatOwner, "hi")
	require.NoError(t, err)

	// The bound of the approved design (#1520): under 1.5 s, where the serial pass waited for the whole start.
	require.Eventually(t, func() bool {
		msgs, err := svc.ListChatMessages(ctx, other.ID, 0, 0)

		return err == nil && slices.ContainsFunc(msgs, func(m orchestration.ChatMessage) bool {
			return m.Role == orchestration.ChatCoordinator && m.Text == "echo: hi"
		})
	}, 1500*time.Millisecond, 10*time.Millisecond, "the other chat's reply waited for the slow start")

	h.release(slow.ID)
	waitFor(t, svc, slow.ID, orchestration.ChatCoordinator, "echo: hello")
}

// Scenario: a second caller for a chat whose pi is starting waits for that start, bounded by its own context, as
// Coder's reload callers share one reload (agentmcp/manager.go Reload): one pi starts, and every caller is given it.
func TestASecondCallerDuringAStartStartsNoSecondPi(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)
	sup := New(svc, Config{Command: h.command()})

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	t.Cleanup(func() { sup.Stop(chat.ID) })
	h.hold(t, chat.ID)

	type got struct {
		p   *proc
		err error
	}

	first, third := make(chan got, 1), make(chan got, 1)

	go func() {
		p, err := sup.procFor(ctx, chat.ID)
		first <- got{p, err}
	}()

	h.waitHeld(t, 1)

	// A caller whose context ends stops waiting; the start goes on.
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()

	var shortErr error

	require.True(t, within(promptly, func() { _, shortErr = sup.procFor(short, chat.ID) }),
		"a caller waited past its own context for another caller's start")
	require.ErrorIs(t, shortErr, context.DeadlineExceeded)

	go func() {
		p, err := sup.procFor(ctx, chat.ID)
		third <- got{p, err}
	}()

	h.release(chat.ID)

	a, c := <-first, <-third
	require.NoError(t, a.err)
	require.NoError(t, c.err)
	assert.Same(t, a.p, c.p, "both callers are given the one pi")
	assert.Equal(t, 1, h.launched(chat.ID), "one pi started")
}

// Scenario: the chat is deleted while its pi starts. Stop waits for that start and ends its pi, which no caller is
// given; its gateway key and token end.
func TestStopDuringAStartEndsThatPiBeforeItIsGivenAnything(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)
	keys, tokens := &fakeKeys{}, &fakeTokens{}
	sup := New(svc, Config{Command: h.command(), Keys: keys, Tokens: tokens})

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	h.hold(t, chat.ID)

	started := make(chan error, 1)

	go func() {
		_, err := sup.procFor(ctx, chat.ID)
		started <- err
	}()

	h.waitHeld(t, 1)

	stopped := make(chan struct{})

	go func() {
		sup.Stop(chat.ID)
		close(stopped)
	}()

	select {
	case <-stopped:
		t.Fatal("Stop returned before the pi that starts was ended")
	case <-time.After(100 * time.Millisecond):
	}

	h.release(chat.ID)

	require.Error(t, <-started, "the pi a stop overlapped is given to no caller")
	<-stopped

	_, ok := sup.Key(chat.ID)
	assert.False(t, ok, "no pi runs for the chat")

	token := "hyp_bot_v1_1_" + chat.ID + "_" + orchestration.DefaultBotID
	require.Eventually(t, func() bool { return keys.ended("gwk_1") && tokens.ended(token) },
		10*time.Second, 10*time.Millisecond, "its key and token end")
}

// Scenario (#1520, the change to #716): an update begins while a pi starts. It begins at once, the start in progress
// is listed for `hypomnema update` to wait for, and the pi is ended before any caller is given it: its key and token
// end.
func TestAnUpdateDuringAStartEndsThatPiBeforeItIsGivenAnything(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)
	keys, tokens := &fakeKeys{}, &fakeTokens{}

	var updating atomic.Bool

	sup := New(svc, Config{Command: h.command(), Keys: keys, Tokens: tokens, Updating: updating.Load})

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	t.Cleanup(func() { sup.Stop(chat.ID) })
	h.hold(t, chat.ID)

	started := make(chan error, 1)

	go func() {
		_, err := sup.procFor(ctx, chat.ID)
		started <- err
	}()

	h.waitHeld(t, 1)

	var working []string

	require.True(t, within(promptly, func() { working = sup.WorkingChats() }), "WorkingChats waited for the start")
	assert.Equal(t, []string{chat.ID}, working, "a start in progress is waited for")

	var began error

	require.True(t, within(promptly, func() {
		began = sup.BeginUpdate(func() error {
			updating.Store(true)

			return nil
		})
	}), "the update waited for the start")
	require.NoError(t, began)

	h.release(chat.ID)

	require.ErrorIs(t, <-started, errUpdating, "the pi is given to no caller")

	_, ok := sup.Key(chat.ID)
	assert.False(t, ok, "no pi runs for the chat")
	assert.Empty(t, sup.WorkingChats())

	token := "hyp_bot_v1_1_" + chat.ID + "_" + orchestration.DefaultBotID
	require.Eventually(t, func() bool { return keys.ended("gwk_1") && tokens.ended(token) },
		10*time.Second, 10*time.Millisecond, "its key and token end")
}

// Scenario (review of PR #1541, P2-1): an update drops a pi that was starting, and the chat is deleted while that pi
// is being stopped. Stop returns only once that pi has exited and its key and token have ended, so the chat's files
// are never removed under a pi that still runs.
func TestStopWaitsForAPiAnUpdateDropped(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)
	keys, tokens := &fakeKeys{}, &fakeTokens{}
	log := &lockedBuffer{}

	var updating atomic.Bool

	sup := New(svc, Config{
		Command: h.command(), Keys: keys, Tokens: tokens, Updating: updating.Load,
		Logger: slog.New(slog.NewTextHandler(log, nil)),
	})

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	h.hold(t, chat.ID)
	h.slowExit(t, chat.ID)

	started := make(chan error, 1)

	go func() {
		_, err := sup.procFor(ctx, chat.ID)
		started <- err
	}()

	h.waitHeld(t, 1)
	require.NoError(t, sup.BeginUpdate(func() error {
		updating.Store(true)

		return nil
	}))
	h.release(chat.ID)

	// The install found the update and is stopping the pi, which takes two seconds to exit.
	require.Eventually(t, func() bool { return strings.Contains(log.String(), "event=coordinator.start_dropped") },
		10*time.Second, 5*time.Millisecond)

	sup.Stop(chat.ID)

	// What Stop returned after: the pi's process is gone, its key and token have ended.
	token := "hyp_bot_v1_1_" + chat.ID + "_" + orchestration.DefaultBotID
	assert.True(t, keys.ended("gwk_1"), "its key ended before Stop returned")
	assert.True(t, tokens.ended(token), "its token ended before Stop returned")

	_, after, ok := strings.Cut(log.String(), "event=coordinator.start_dropped")
	require.True(t, ok)
	_, after, ok = strings.Cut(after, "pid=")
	require.True(t, ok)
	pid, err := strconv.Atoi(strings.Fields(after)[0])
	require.NoError(t, err)
	require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "the pi had exited before Stop returned")

	require.ErrorIs(t, <-started, errUpdating, "the pi is given to no caller")
}

// Scenario: pi asks for its gateway key (`hypomnema model-key`) while its start is in progress; it is answered with
// the key made for it, without waiting.
func TestKeyAnswersDuringAStart(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)
	sup := New(svc, Config{Command: h.command(), Keys: &fakeKeys{}})

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	t.Cleanup(func() { sup.Stop(chat.ID) })
	h.hold(t, chat.ID)

	started := make(chan error, 1)

	go func() {
		_, err := sup.procFor(ctx, chat.ID)
		started <- err
	}()

	h.waitHeld(t, 1)

	var (
		key string
		ok  bool
	)

	require.True(t, within(promptly, func() { key, ok = sup.Key(chat.ID) }), "Key waited for the start")
	require.True(t, ok)
	assert.Equal(t, "secret-"+chat.ID+"-gwk_1", key)

	h.release(chat.ID)
	require.NoError(t, <-started)

	key, ok = sup.Key(chat.ID)
	require.True(t, ok)
	assert.Equal(t, "secret-"+chat.ID+"-gwk_1", key, "the pi keeps the key it started with")
}

// Scenario: more chats than the limit have something for pi while every start is slow: maxDeliveries of them start
// at once (4, the owner's decision on PR #1541), and the next waits for a free slot.
func TestAtMostTheLimitOfChatsDeliverAtOnce(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)

	var chats []string

	for range maxDeliveries + 1 {
		c, err := svc.CreateChat(ctx, "", "")
		require.NoError(t, err)

		chats = append(chats, c.ID)
		h.hold(t, c.ID)
	}

	runHeld(t, svc, h, Config{})

	for _, id := range chats {
		_, err := svc.AddChatMessage(ctx, id, orchestration.ChatOwner, "hello")
		require.NoError(t, err)
	}

	h.waitHeld(t, maxDeliveries)

	// A start past the limit would have been held by now: the launcher holds a start at once.
	time.Sleep(500 * time.Millisecond)
	held := h.lines("held")
	require.Len(t, held, maxDeliveries, "only the limit's chats start at once")

	h.release(held[0])

	waiting := slices.DeleteFunc(slices.Clone(chats), func(id string) bool { return slices.Contains(held, id) })
	require.Len(t, waiting, 1)
	h.waitHeld(t, maxDeliveries+1)
	assert.Contains(t, h.lines("held"), waiting[0], "a freed slot goes to the chat that waited")

	waitFor(t, svc, held[0], orchestration.ChatCoordinator, "echo: hello")
}

// Scenario (review of PR #1541, P3-3): a second caller waits for the chat's start; that start's pi is installed and
// exits before the caller is woken. The caller is given a fresh pi, as it was before #1520, not the one that exited.
func TestAWaiterWhosePiExitedIsGivenAFreshOne(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)
	sup := New(svc, Config{Command: h.command()})

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	t.Cleanup(func() { sup.Stop(chat.ID) })

	// The chat's start in progress, which the caller finds and waits for.
	pending := &pendingStart{done: make(chan struct{})}
	sup.mu.Lock()
	sup.starting[chat.ID] = pending
	sup.mu.Unlock()

	type result struct {
		p   *proc
		err error
	}

	got := make(chan result, 1)

	go func() {
		p, err := sup.procFor(ctx, chat.ID)
		got <- result{p, err}
	}()

	// The caller is waiting by now; the start installs its pi, which exits before the caller wakes.
	time.Sleep(100 * time.Millisecond)

	_, stdin := io.Pipe()
	gone := &proc{stdin: stdin, done: make(chan struct{})}
	close(gone.done)

	sup.mu.Lock()
	delete(sup.starting, chat.ID)
	sup.procs[chat.ID] = gone
	sup.mu.Unlock()

	pending.p = gone
	close(pending.done)

	r := <-got
	require.NoError(t, r.err)
	assert.NotSame(t, gone, r.p, "the caller is not given the pi that exited")
	assert.False(t, r.p.exited(), "the caller's pi runs")
	assert.Equal(t, 1, h.launched(chat.ID), "a fresh pi started")
}

// Scenario (review of PR #1541, P3-4): a chat whose pi starts slowly is woken again and again meanwhile. It holds
// one delivery and so one slot: the other chats, as many as the slots left, start at once beside it, and every message
// is answered once its start ends.
func TestAChatWokenWhileItsPiStartsHoldsOneDelivery(t *testing.T) {
	t.Parallel()

	svc, _ := newStore(t)
	ctx := t.Context()
	h := newHeldStarts(t)

	var chats []string

	for range maxDeliveries {
		c, err := svc.CreateChat(ctx, "", "")
		require.NoError(t, err)

		chats = append(chats, c.ID)
		h.hold(t, c.ID)
	}

	sup := runHeld(t, svc, h, Config{})
	slow := chats[0]

	_, err := svc.AddChatMessage(ctx, slow, orchestration.ChatOwner, "first")
	require.NoError(t, err)
	h.waitHeld(t, 1)

	// Each message commits and wakes a pass, each pass finds the slow chat with something for pi.
	for i := range maxDeliveries {
		_, err := svc.AddChatMessage(ctx, slow, orchestration.ChatOwner, "again "+strconv.Itoa(i))
		require.NoError(t, err)
		sup.settled()
		time.Sleep(50 * time.Millisecond)
	}

	for _, id := range chats[1:] {
		_, err := svc.AddChatMessage(ctx, id, orchestration.ChatOwner, "hello")
		require.NoError(t, err)
	}

	h.waitHeld(t, maxDeliveries)
	h.releaseAll()

	for _, id := range chats[1:] {
		waitFor(t, svc, id, orchestration.ChatCoordinator, "echo: hello")
	}

	waitFor(t, svc, slow, orchestration.ChatCoordinator, "echo: first")
	require.Eventually(t, func() bool {
		msgs, err := svc.Undelivered(ctx, slow)

		return err == nil && len(msgs) == 0
	}, 20*time.Second, 20*time.Millisecond, "the messages sent while its pi started are given to it too")
	assert.Equal(t, 1, h.launched(slow), "one pi started for the slow chat")
}
