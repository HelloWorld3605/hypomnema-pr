package orchestration

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// bootHello says hello as a connecting node (it lists what it holds) with the given boot ID.
func (w *world) bootHello(boot string, held []string, claims ...Claim) Connected {
	w.t.Helper()

	got, err := w.s.NodeConnect(w.t.Context(), w.node.ID, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}}, Held: held, ListsHeld: true,
		BootID: boot,
	}, claims)
	require.NoError(w.t, err)

	return got
}

// installCheck says hello as `hypomnema node check` does, without the held list, with the given boot ID.
func (w *world) installCheck(boot string) Connected {
	w.t.Helper()

	got, err := w.s.NodeConnect(w.t.Context(), w.node.ID, Hello{WorktreeRoot: "/srv/wt", BootID: boot}, nil)
	require.NoError(w.t, err)

	return got
}

// savedBootID is the boot ID the node's record keeps.
func (w *world) savedBootID() string {
	w.t.Helper()

	var boot string
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(), "SELECT boot_id FROM nodes WHERE id = ?", w.node.ID).
		Scan(&boot))

	return boot
}

// Scenario (issue #1608, as the kubelet's setters.go:244-255): a node says the same boot ID at each reconnect or
// restart of its service, which is no reboot; a hello without one (an older release, or a failed read) neither
// finds a reboot nor clears the saved ID; the first different ID after it is one reboot.
func TestAHelloFindsARebootOnlyWhenTheBootIDChanges(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	require.Empty(t, w.savedBootID(), "a node that never said one")

	assert.False(t, w.bootHello("boot-1", []string{}).Rebooted, "the first ID is no reboot")
	assert.Equal(t, "boot-1", w.savedBootID(), "the first ID is saved")

	assert.False(t, w.bootHello("boot-1", []string{}).Rebooted, "the same ID: a restart of the service or a reconnect")

	assert.False(t, w.bootHello("", []string{}).Rebooted, "a missing ID is no reboot")
	assert.Equal(t, "boot-1", w.savedBootID(), "a missing ID keeps the saved one")

	assert.True(t, w.bootHello("boot-2", []string{}).Rebooted, "a changed ID after a missing one is a reboot")
	assert.Equal(t, "boot-2", w.savedBootID())

	for _, boot := range []string{"boot-2", "", "boot-2"} {
		assert.False(t, w.bootHello(boot, []string{}).Rebooted, "a repeated hello with the new ID is no new reboot")
	}
}

// Scenario (issue #1608): `hypomnema node check` says hello to check an install, without the held list. It saves no
// boot ID and finds no reboot, even with an ID that differs from the saved one.
func TestAnInstallCheckSavesNoBootID(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	assert.False(t, w.installCheck("boot-1").Rebooted)
	assert.Empty(t, w.savedBootID(), "an install check saves nothing")

	w.bootHello("boot-1", []string{})

	assert.False(t, w.installCheck("boot-2").Rebooted, "an install check finds no reboot")
	assert.Equal(t, "boot-1", w.savedBootID())
}

// Scenario (issue #1608; Nomad's and Omnara's registration compare and save in one transaction, which the kubelet
// lacks and works around with a sync.Once, kubernetes PR #129151): a node's hellos with the same new boot ID come
// together, as a retry of one whose answer was lost. One of them finds the reboot.
func TestConcurrentHellosWithTheSameNewBootIDFindOneReboot(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.bootHello("boot-1", []string{})

	const hellos = 8

	var (
		wg       sync.WaitGroup
		rebooted atomic.Int32
	)

	errs := make(chan error, hellos)

	for range hellos {
		wg.Go(func() {
			got, err := w.s.NodeConnect(t.Context(), w.node.ID, Hello{
				WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}}, Held: []string{}, ListsHeld: true,
				BootID: "boot-2",
			}, nil)
			if got.Rebooted {
				rebooted.Add(1)
			}

			errs <- err
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	assert.Equal(t, "boot-2", w.savedBootID())
	assert.Equal(t, int32(1), rebooted.Load())
}

// Scenario (issue #1608): what the node is told of its Dispatches, and how they end, does not depend on its boot ID.
// The same node state is met by a hello with the saved ID, a changed one and none.
func TestTheBootIDChangesNoDispatchAnswer(t *testing.T) {
	t.Parallel()

	type outcome struct {
		answers  []Disposition
		statuses map[string]DispatchStatus
		failures map[string]FailureClass
		slots    map[string]int64
	}

	connect := func(t *testing.T, boot string) outcome {
		t.Helper()

		w := newWorld(t)
		w.bootHello("boot-1", []string{})

		tasks := w.tasks(specs(4)...)
		unknown, _ := w.start(tasks[0].ID)
		w.loseLease()

		running, _ := w.start(tasks[1].ID)
		accepting := w.dispatch(tasks[2].ID)
		w.accept(accepting)
		kept, _ := w.start(tasks[3].ID)

		got := w.bootHello(boot, []string{accepting.ID, kept.ID},
			Claim{DispatchID: kept.ID, Epoch: 1}, Claim{DispatchID: "dsp_gone", Epoch: 1})

		out := outcome{
			answers: got.Dispositions, statuses: map[string]DispatchStatus{}, failures: map[string]FailureClass{},
			slots: w.slots(),
		}

		for _, id := range []string{unknown.ID, running.ID, accepting.ID, kept.ID} {
			d := w.dispatchOf(id)
			out.statuses[id], out.failures[id] = d.Status, d.FailureClass
		}

		return out
	}

	same := connect(t, "boot-1")
	require.NotEmpty(t, same.answers)
	assert.Equal(t, same, connect(t, "boot-2"), "a changed ID")
	assert.Equal(t, same, connect(t, ""), "a missing ID")
}

// Scenario (issue #1608): a node registered before the boot ID's migration keeps an empty one through it, and its
// first hello after it saves the ID and finds no reboot.
func TestANodeFromBeforeTheBootIDMigrationFindsNoRebootAtItsFirstHello(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, p := databaseAt(t, migrationVersion(t, "_node_boot_id.sql")-1)

	_, err := db.ExecContext(ctx,
		`INSERT INTO nodes (id, name, status, created_at, updated_at) VALUES ('nod_1', 'worker-a', 'active', 1, 1)`)
	require.NoError(t, err)

	_, err = p.Up(ctx)
	require.NoError(t, err)
	require.NoError(t, CheckSchema(ctx, db))

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_1" })
	w := &world{t: t, s: s, db: db, node: Node{ID: "nod_1"}}

	assert.Empty(t, w.savedBootID())

	assert.False(t, w.bootHello("boot-1", []string{}).Rebooted)
	assert.Equal(t, "boot-1", w.savedBootID())
}

// cutClock cancels a hello's context when the hello's second transaction, the Dispatch step, asks the time: after
// the first, which saved the boot ID, committed. A node's request cut there ends the same way.
type cutClock struct {
	platform.Clock

	calls  atomic.Int32
	cancel context.CancelFunc
}

func (c *cutClock) Now() time.Time {
	if c.calls.Add(1) == 2 {
		c.cancel()
	}

	return c.Clock.Now()
}

// Scenario (issue #1608, review of PR #1613): the node's request is cut after the hello's transaction saved a new
// boot ID and before the Dispatch step commits. The hello still says the reboot it found, with the error, so it is
// recorded once: the node's retry brings the same ID, which is no reboot.
func TestARebootIsSaidWhenTheDispatchStepIsCut(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.bootHello("boot-1", []string{})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	clock := w.s.clock
	w.s.clock = &cutClock{Clock: clock, cancel: cancel}

	got, err := w.s.NodeConnect(ctx, w.node.ID, Hello{
		WorktreeRoot: "/srv/wt", Runtimes: []RuntimeInfo{{Runtime: "claude"}}, Held: []string{}, ListsHeld: true,
		BootID: "boot-2",
	}, nil)
	require.Error(t, err, "the Dispatch step was cut")
	assert.True(t, got.Rebooted, "the reboot the committed hello found")
	assert.Empty(t, got.Dispositions)
	assert.Equal(t, "boot-2", w.savedBootID(), "the hello's own transaction committed")

	w.s.clock = clock
	assert.False(t, w.bootHello("boot-2", []string{}).Rebooted, "the node's retry with the same ID")
}
