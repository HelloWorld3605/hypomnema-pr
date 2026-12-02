//go:build linux

package daemon

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// sweepWorld is a node home in a temp folder with what one cleanup pass looks at: an ended Dispatch's temp
// directory holding a read-only module cache, a live Dispatch's, a worktree of a finished Run, one of an open Run,
// and Conversations whose codex/.tmp is free, used by a live Dispatch, or used by a process.
type sweepWorld struct {
	home, finished, open                string
	endedTemp, liveTemp                 string
	freeConv, liveConv, busyConv        string
	runID, finishedTask, openTask       string
	endedDispatch, liveDispatch, worker string
	d                                   *Daemon
}

func newSweepWorld(t *testing.T) *sweepWorld {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(home, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	w := &sweepWorld{
		home: home, runID: platform.NewID("run"), finishedTask: platform.NewID("tsk"), openTask: platform.NewID("tsk"),
		endedDispatch: platform.NewID("dsp"), liveDispatch: platform.NewID("dsp"), worker: platform.NewID("dsp"),
	}
	run := filepath.Join(home, "run")
	w.endedTemp = filepath.Join(run, w.endedDispatch, "tmp")
	w.liveTemp = filepath.Join(run, w.liveDispatch, "tmp")
	w.finished = filepath.Join(home, "worktrees", w.runID, w.finishedTask)
	w.open = filepath.Join(home, "worktrees", w.runID, w.openTask)
	for _, dir := range []string{w.endedTemp, w.liveTemp, w.finished, w.open} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "work"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "work", "file"), []byte("data"), 0o600))
	}
	readOnly(t, w.endedTemp)

	conversations := filepath.Join(home, "conversations")
	conv := func() string {
		dir := filepath.Join(conversations, platform.NewID("cnv"), "codex")
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".tmp", "plugins"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".tmp", "plugins.sha"), []byte("sha"), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "sessions", "2026"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "sessions", "2026", "rollout.jsonl"), []byte("{}"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "state_5.sqlite"), []byte("db"), 0o600))
		return filepath.Dir(dir)
	}
	w.freeConv, w.liveConv, w.busyConv = conv(), conv(), conv()

	for id, conversation := range map[string]string{w.liveDispatch: "", w.worker: filepath.Base(w.liveConv)} {
		accept := nodeproto.Report{ReportID: platform.NewID("rep"), DispatchID: id, Kind: nodeproto.ReportAccept}
		_, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: id, ConversationID: conversation}, accept)
		require.NoError(t, err)
	}
	// A process that holds the Conversation as its working directory, as a CLI does.
	busy := exec.CommandContext(ctx, "sleep", "60")
	busy.Dir = filepath.Join(w.busyConv, "codex")
	busy.Env = []string{"PATH=" + os.Getenv("PATH")} // no PWD: the working directory alone names it
	require.NoError(t, busy.Start())
	t.Cleanup(func() {
		_ = busy.Process.Kill()
		_ = busy.Wait()
	})

	w.d = New(Config{WorktreeRoot: filepath.Join(home, "worktrees"), Maintenance: &Maintenance{
		NodeHome: home, ShimRoot: run,
		Stopped: func(id string, _ bool) error {
			if id == w.endedDispatch {
				return nil
			}
			return diskguard.ErrInUse
		},
		CleanTemp: func(ctx context.Context, id string) error {
			path := filepath.Join(run, id, "tmp")
			return diskguard.RemoveManagedTree(ctx, path, home, path, func() bool { return id == w.endedDispatch })
		},
		CleanWorktree: func(ctx context.Context, path string, _ bool, stopped func() bool) error {
			return diskguard.RemoveManagedTree(ctx, path, home, filepath.Join(home, "worktrees"), stopped)
		},
		TrimCaches: func(context.Context, func(func())) bool { return false },
	}}, db, nil, slog.New(slog.DiscardHandler))
	return w
}

// readOnly makes the directories under dir read-only, as Go leaves its module cache, and gives the write bit back
// when the test ends.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, os.Chmod(filepath.Join(dir, "work", "file"), 0o444)) //nolint:gosec // read-only as Go leaves it
	require.NoError(t, os.Chmod(filepath.Join(dir, "work"), 0o555))         //nolint:gosec // read-only as Go leaves it
	t.Cleanup(func() {
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0o700) //nolint:gosec // the test's own directory
			}
			return nil
		})
	})
}

// pass runs one cleanup pass against a control plane that confirms the finished Run's worktree only.
func (w *sweepWorld) pass(t *testing.T, ctx context.Context) CleanupReport {
	t.Helper()
	out, acks := make(chan nodeproto.Message), make(chan nodeproto.CleanupAck)
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		for {
			select {
			case msg := <-out:
				var check nodeproto.CleanupCheck
				if json.Unmarshal(msg.Payload, &check) != nil {
					return
				}
				ack := nodeproto.CleanupAck{ID: check.ID, Protected: &[]string{}}
				for _, path := range check.Paths {
					if path.TaskID == w.finishedTask {
						ack.Worktrees = append(ack.Worktrees, nodeproto.CleanupWorktree{
							WorktreePath: path, Dispatches: []string{w.endedDispatch}, Accepted: []string{w.endedDispatch},
						})
					}
				}
				select {
				case acks <- ack:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() {
		cancel()
		<-answered
	}()
	return w.d.cleanupPass(ctx, out, acks)
}

// decisions are a record's choices without its time and mode, in a stable order.
func decisions(r CleanupReport) CleanupReport {
	r.At, r.DryRun, r.NotLookedAt, r.GoCache = time.Time{}, false, nil, nil
	sort.Slice(r.Kept, func(i, j int) bool { return r.Kept[i].Class+r.Kept[i].ID < r.Kept[j].Class+r.Kept[j].ID })
	sort.Slice(r.Removed, func(i, j int) bool { return r.Removed[i].Class < r.Removed[j].Class })
	return r
}

// Scenario: issue #1472, section 3A. A Conversation's codex/.tmp goes when no live Dispatch and no process uses the
// Conversation, and stays for one with either; its sessions and sqlite files are never touched.
func TestConversationTempGoesOnlyWhenNothingUsesIt(t *testing.T) {
	t.Parallel()
	w := newSweepWorld(t)
	var scans [][]string
	w.d.cfg.Maintenance.ProcessesUsing = func(dirs []string) (map[string]bool, bool) {
		scans = append(scans, dirs)
		return ProcessesUsingAny(dirs)
	}
	ctx := diskguard.WithProtection(t.Context())
	var r CleanupReport
	w.d.cleanConversationTemps(ctx, &r)

	// Issue #1517, point 5: one scan of the processes for all three, and one again before the free one goes.
	require.Len(t, scans, 2)
	assert.ElementsMatch(t, []string{w.freeConv, w.liveConv, w.busyConv}, scans[0])
	assert.Equal(t, []string{w.freeConv}, scans[1])

	assert.NoDirExists(t, filepath.Join(w.freeConv, "codex", ".tmp"))
	assert.DirExists(t, filepath.Join(w.liveConv, "codex", ".tmp"), "a live Dispatch's Conversation")
	assert.DirExists(t, filepath.Join(w.busyConv, "codex", ".tmp"), "a Conversation a process works in")
	for _, conv := range []string{w.freeConv, w.liveConv, w.busyConv} {
		assert.FileExists(t, filepath.Join(conv, "codex", "sessions", "2026", "rollout.jsonl"))
		assert.FileExists(t, filepath.Join(conv, "codex", "state_5.sqlite"))
	}
	require.Len(t, r.Removed, 1)
	assert.Equal(t, ClassConversationTemp, r.Removed[0].Class)
	assert.Equal(t, 1, r.Removed[0].Count)
	assert.Positive(t, r.Removed[0].Bytes)
	assert.ElementsMatch(t, []ReportItem{
		{Class: ClassConversationTemp, ID: filepath.Base(w.liveConv), Reason: KeepInUse},
		{Class: ClassConversationTemp, ID: filepath.Base(w.busyConv), Reason: KeepInUse},
	}, r.Kept)
}

// Scenario: issue #1472, section 7. A dry run removes nothing and lists the decisions the real pass then makes.
func TestDryRunListsWhatTheRealPassDoes(t *testing.T) {
	t.Parallel()
	w := newSweepWorld(t)

	dry := w.pass(t, diskguard.WithDryRun(t.Context()))

	assert.True(t, dry.DryRun)
	for _, dir := range []string{w.endedTemp, w.liveTemp, w.finished, w.open,
		filepath.Join(w.freeConv, "codex", ".tmp"), filepath.Join(w.endedTemp, "work")} {
		assert.DirExists(t, dir, "a dry run removes nothing")
	}
	info, err := os.Stat(filepath.Join(w.endedTemp, "work"))
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o555), info.Mode().Perm(), "a dry run changes no mode")
	assert.NoFileExists(t, filepath.Join(w.home, ReportFile), "a dry run is not the record of the last pass")

	done := w.pass(t, t.Context())

	assert.NoDirExists(t, w.endedTemp)
	assert.NoDirExists(t, w.finished)
	assert.NoDirExists(t, filepath.Join(w.freeConv, "codex", ".tmp"))
	assert.DirExists(t, w.liveTemp)
	assert.DirExists(t, w.open)
	assert.Equal(t, decisions(done), decisions(dry))
	assert.ElementsMatch(t, []string{ClassDispatchTemp, ClassWorktree, ClassConversationTemp},
		[]string{done.Removed[0].Class, done.Removed[1].Class, done.Removed[2].Class})
	assert.Contains(t, done.Kept, ReportItem{Class: ClassWorktree, ID: w.runID + "/" + w.openTask, Reason: KeepOpenRun})
	assert.Contains(t, done.Kept, ReportItem{Class: ClassDispatchTemp, ID: w.liveDispatch, Reason: KeepInUse})
	assert.Empty(t, done.Failed)
}

// Scenario: issue #1705, D5. A dry run counts what the Dispatches the node does not hold live left, and a real pass
// counts nothing: the count is the owner's, to read before the command that kills one scope, and never a step of the
// cleanup.
func TestDryRunCountsWhatNonLiveDispatchesLeft(t *testing.T) {
	t.Parallel()
	w := newSweepWorld(t)
	counted := 0
	live := map[string]bool{}
	left := Leftovers{Dispatches: []DispatchLeftovers{{ID: w.endedDispatch, Scope: "hypomnema-worker-" +
		w.endedDispatch + ".scope", Processes: []LeftoverProcess{{PID: 4242, Command: "sleep", RSS: 1 << 20}}}}}
	w.d.cfg.Maintenance.Leftovers = func(_ context.Context, isLive func(string) bool) Leftovers {
		counted++
		for _, id := range []string{w.endedDispatch, w.liveDispatch, w.worker} {
			live[id] = isLive(id)
		}
		return left
	}

	dry := w.pass(t, diskguard.WithDryRun(t.Context()))

	require.NotNil(t, dry.Leftovers)
	assert.Equal(t, left, *dry.Leftovers)
	assert.Equal(t, map[string]bool{w.endedDispatch: false, w.liveDispatch: true, w.worker: true}, live,
		"the Dispatches the node holds and that have not ended are live")

	done := w.pass(t, t.Context())

	assert.Nil(t, done.Leftovers)
	assert.Equal(t, 1, counted, "a real pass counts nothing")
}

// Scenario: issue #1472, sections 6 and 7. A pass that leaves the node blocked records the build caches by age and
// saves its record; one that does not leaves the ages out.
func TestBlockedPassRecordsTheCacheByAge(t *testing.T) {
	t.Parallel()
	w := newSweepWorld(t)
	ages := &diskguard.CacheAges{UnderHourBytes: 7 << 30, ThreeHoursToFiveBytes: 1 << 30, Entries: 3}
	w.d.cfg.Maintenance.CacheAges = func(context.Context) *diskguard.CacheAges { return ages }

	free := w.pass(t, t.Context())
	assert.False(t, free.Blocked)
	assert.Nil(t, free.GoCache, "the ages are measured only for a blocked node")

	w.d.cfg.Maintenance.TrimCaches = func(context.Context, func(func())) bool { return true }
	blocked := w.pass(t, t.Context())
	w.d.saveReport(t.Context(), blocked)

	assert.True(t, blocked.Blocked)
	assert.Equal(t, ages, blocked.GoCache)
	saved, err := ReadReport(w.home)
	require.NoError(t, err)
	assert.True(t, saved.Blocked)
	assert.Equal(t, *ages, *saved.GoCache)
}

// Scenario: issue #1472, section 7. `hypomnema-node cleanup --dry-run` reaches the session's maintenance loop and
// gets a pass that removes nothing; with no session it is told so at once.
func TestDryRunIsAnsweredByTheSessionsLoop(t *testing.T) {
	t.Parallel()
	w := newSweepWorld(t)
	_, err := w.d.DryRunCleanup(t.Context())
	require.ErrorIs(t, err, errNotConnected)

	ctx, cancel := context.WithCancel(t.Context())
	out, acks := make(chan nodeproto.Message), make(chan nodeproto.CleanupAck)
	var answering, looping sync.WaitGroup
	answering.Go(func() {
		for {
			select {
			case msg := <-out:
				var check nodeproto.CleanupCheck
				if json.Unmarshal(msg.Payload, &check) != nil {
					return
				}
				select {
				case acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &[]string{}}:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	})
	looping.Go(func() { w.d.maintain(ctx, out, acks) })
	t.Cleanup(func() {
		cancel()
		looping.Wait()
		answering.Wait()
	})
	require.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(w.home, ReportFile))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the first real pass saves its record")
	require.NoError(t, os.MkdirAll(filepath.Join(w.freeConv, "codex", ".tmp"), 0o700))

	dry, err := w.d.DryRunCleanup(t.Context())

	require.NoError(t, err)
	assert.True(t, dry.DryRun)
	require.Len(t, dry.Removed, 1, "kept %+v failed %+v not looked at %+v", dry.Kept, dry.Failed, dry.NotLookedAt)
	assert.Equal(t, ClassConversationTemp, dry.Removed[0].Class, "what the next pass would remove")
	assert.DirExists(t, filepath.Join(w.freeConv, "codex", ".tmp"))
}

// Scenario: issue #1517, point 3. A dry run trims no cache, so it says whether the volume is below its floor by
// what the last real trim found: `cleanup --dry-run` on a blocked node says it takes no new work.
func TestDryRunSaysTheNodeIsStillBlocked(t *testing.T) {
	t.Parallel()
	w := newSweepWorld(t)
	w.d.cfg.Maintenance.TrimCaches = func(context.Context, func(func())) bool { return true }

	require.True(t, w.pass(t, t.Context()).Blocked)
	dry := w.pass(t, diskguard.WithDryRun(t.Context()))

	assert.True(t, dry.DryRun)
	assert.True(t, dry.Blocked, "the last real trim left the volume below its floor")
}
