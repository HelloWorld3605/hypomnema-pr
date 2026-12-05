package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/githubapp"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Start prepares the runtime and the worktree, starts the shim, and sends
// the first lines.
func (s *Supervisor) Start(ctx context.Context, rt Runtime, d statedb.Dispatch, r daemon.Reporter) error {
	o := d.Offer

	dir := s.dir(d.ID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("making the shim root: %w", err)
	}

	if err := os.Mkdir(dir, 0o700); err != nil {
		return fmt.Errorf("making %s: %w", dir, err)
	}

	started := false
	defer func() {
		if !started {
			if err := os.WriteFile(filepath.Join(dir, neverStartedFile), nil, 0o600); err != nil {
				s.Logger.WarnContext(ctx, "could not record that a shim never started", slog.Any("error", err))
			}
		}
	}()
	if err := os.WriteFile(filepath.Join(dir, shim.PreparingFile), nil, 0o600); err != nil {
		return err
	}

	// Only a launch this marks may prove its stop through its launch scope (review round 2 of PR #1735).
	if err := markLaunched(dir); err != nil {
		return fmt.Errorf("marking the launch: %w", err)
	}

	temp := filepath.Join(dir, "tmp")
	if err := os.Mkdir(temp, 0o700); err != nil {
		return fmt.Errorf("making the Dispatch temp directory: %w", err)
	}

	launch, err := rt.Prepare(ctx, d)
	if err != nil {
		return err
	}

	var (
		hostEnv []string
		// appCLI says the GitHub App's scripts, `hypomnema` among them, were written.
		appCLI        bool
		preCheckpoint *nodeproto.Checkpoint
	)

	if o.Repo != "" {
		// The node's own clone and fetch use a fresh token of the owner's GitHub App when the offer is the App's,
		// which carries none (issue #1262).
		src, err := s.freshSource(ctx, o)
		if err != nil {
			return err
		}

		// The worker's git, gh and glab act with the host's token, when the offer carried one, and commit as the
		// account it belongs to (issue #991).
		hostEnv = src.WorkerEnv()

		// With the App, no token goes into the worker's environment, nor into its spec, which keeps it: its gh and
		// git ask for a fresh one at each call instead (issue #1262, review round 1).
		if o.GitHubApp {
			app, err := githubapp.Prepare(dir, s.Exe, s.URL, o.AgentKey, Path())
			if err != nil {
				return err
			}

			hostEnv, appCLI = append(githubapp.WithoutHostToken(hostEnv), app...), true
		}

		maker := s.Worktrees
		maker.TempDir, maker.Isolation = temp, s.Isolation
		if len(maker.CacheEnv) == 0 && s.Home != "" {
			maker.CacheEnv = SharedCacheEnv(s.Home)
		}

		if err := maker.Ensure(ctx, src, startBranch(o), o.TaskID, o.Worktree); err != nil {
			return err
		}

		preCheckpoint = s.captureTurnCheckpoint(ctx, d.ID, o, "pre")
	} else if err := os.MkdirAll(o.Worktree, 0o700); err != nil {
		return fmt.Errorf("making the worktree: %w", err)
	}

	// Every worker reads the vault's secrets with `hypomnema secret` and its Dispatch's key (issue #1785); the App's
	// offer has written that command already.
	if !appCLI && s.URL != "" && o.AgentKey != "" {
		cli, err := githubapp.PrepareCLI(dir, s.Exe, s.URL, o.AgentKey, PathOf(hostEnv))
		if err != nil {
			return err
		}

		hostEnv = append(hostEnv, cli...)
	}

	spec, err := launch.Write(dir, hostEnv)
	if err != nil {
		return err
	}

	spec.Dir = o.Worktree
	spec.Env = tagEnv(tempEnv(spec.Env, temp), d.ID)
	spec.MemoryScope = s.Memory.On()
	if s.Isolation.On() {
		spec.Argv, spec.Bwrap = s.Isolation.Wrap(spec.Argv, temp), true
	}
	if err := shim.WriteSpec(dir, spec); err != nil {
		return err
	}

	// The worker's tools server reaches the shared browser with the Dispatch's key (issue #212).
	if s.URL != "" && o.AgentKey != "" {
		agent := bridge.Agent{URL: s.URL, Key: o.AgentKey, Worktree: o.Worktree}
		if err := bridge.SetAgent(bridge.Dir(dir), agent); err != nil {
			return err
		}
	}

	if err := transcript.SetFormat(dir, launch.Format); err != nil {
		return err
	}
	if canPublish(o) {
		if err := bridge.EnablePublish(bridge.Dir(dir)); err != nil {
			return err
		}
	}
	// The worker asks several decisions only of a control plane that keeps them (issue #1219).
	if o.QuestionParts {
		if err := bridge.EnableQuestionParts(bridge.Dir(dir)); err != nil {
			return err
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, shim.LaunchingFile), nil, 0o600); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = shim.RevokeLaunch(dir)
		return err
	}
	socketDir := s.socketDir(d.ID)
	pid, err := shim.Start(s.Exe, socketDir, s.Memory.Scope(d.ID, o.MemoryLimit)...)
	if err != nil {
		_ = shim.RevokeLaunch(dir)
		return err
	}
	started = true

	w := &Worker{
		id: d.ID, dir: dir, socketDir: socketDir, pid: pid, r: r, turn: launch.Turn, offer: o,
		preCheckpoint: preCheckpoint,
	}
	w.startCause = cancelCause(ctx)
	s.initLoopGuard(w, launch.Format)

	err = waitSocket(ctx, socketDir)
	if err == nil {
		err = shim.Send(ctx, socketDir, launch.First...)
	}

	if err != nil {
		s.startFailed(ctx, w, err)
	}

	s.watch(ctx, w)

	return nil
}

// startFailed stops a worker whose start failed after its shim launched, and hands it to its reader, which reports
// the failure once the stop is confirmed (C8 of the joint design for issues #1546 and #1548): an unconfirmed one
// leaves the Dispatch starting, for the owner to cancel, rather than let another worker start beside this one. A
// start canceled by a stop ends as that stop, as the daemon reported it before.
func (s *Supervisor) startFailed(ctx context.Context, w *Worker, err error) {
	w.startFailure = err.Error()
	w.stopping = ctx.Err() != nil
	w.confirming = true

	stop := s.proof(w.dir, w.adopted)
	dir := ""
	if rollsBack(ctx) {
		// The stop proves the scope empty with the scope the rollback killed, found before the kill.
		dir = s.rollBack(ctx, w)
		stop.Dir = cmp.Or(dir, stop.Dir)
	}

	if stopErr := shim.StopWith(ctx, w.socketDir, w.startFailure, stop); stopErr != nil {
		s.Logger.WarnContext(ctx, "stopping a worker whose start failed",
			slog.String("event", "node.start_stop_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", stopErr.Error()))
	}

	s.keepProof(ctx, w, dir)
}

// rollsBack says a start that failed after its shim launched may kill what it launched in the Dispatch's scope: it
// failed by its own error, or a stop the control plane asked canceled it. A release, which is no proof the worker may
// go, and the daemon's shutdown never do (issue #1705, I2).
func rollsBack(ctx context.Context) bool {
	return ctx.Err() == nil || errors.Is(context.Cause(ctx), daemon.ErrStopAsked)
}

// rollBack kills what a start that failed launched in the Dispatch's verified scope, before its shim is stopped, so
// the stop then proves the scope empty (issue #1705, D2c): the scope was made by this same start, as runc destroys
// what a start that failed made, its count of kills for memory read first (libcontainer/process_linux.go:800-832 at
// 7403426c0f95). Without a verified scope nothing is killed, and the Dispatch stays starting until a stop confirms it.
// It returns the scope it killed.
func (s *Supervisor) rollBack(ctx context.Context, w *Worker) string {
	if !s.scopeOps().on() {
		return ""
	}

	dir, err := s.verifiedScope(context.WithoutCancel(ctx), w)
	if err != nil {
		s.Logger.WarnContext(ctx, "a start that failed found no scope of the Dispatch to roll back",
			slog.String("event", "node.start_rollback_unverified"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))

		return ""
	}

	if !s.emptyScope(context.WithoutCancel(ctx), w, dir, "a start that failed", func() bool { return rollsBack(ctx) }) {
		return ""
	}

	return dir
}

func waitSocket(ctx context.Context, dir string) error {
	deadline := time.Now().Add(socketWait)

	for {
		// The socket file appears at bind, before the shim listens; only a connection proves it is ready.
		if conn, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, shim.SocketFile)); err == nil {
			_ = conn.Close()

			return nil
		}

		if _, done, _ := shim.ReadExit(dir); done {
			return fmt.Errorf("the worker exited at once: %s", strings.TrimSpace(stderr(dir)))
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("the shim did not open its input socket: %s", strings.TrimSpace(stderr(dir)))
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Adopt follows a worker started by an earlier daemon, from where its journal
// was last read, with the turn's state saved there. A run directory whose
// shim wrote no PID file is given socketWait for it, as a start is, and then
// ends as a start that failed: the daemon stopped before the shim ran
// (Omnara reports a process whose execution was never committed as failed,
// execution_not_started).
func (s *Supervisor) Adopt(ctx context.Context, rt Runtime, d statedb.Dispatch, r daemon.Reporter) error {
	dir := s.dir(d.ID)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("nothing of %s is left on the node: %w", d.ID, err)
	}

	// The adoption is marked before the worker is followed: once a release has stopped its holder, the scope its shim
	// recorded at launch must not prove its stop (review rounds 1 and 2 of PR #1735). The launch's marker goes first,
	// which a full disk does not stop; a worker whose marker stays is not adopted, as one whose run directory is gone
	// is not, and stays a launch no daemon adopted.
	if err := forgetLaunch(dir); err != nil {
		return fmt.Errorf("forgetting the launch of %s: %w", d.ID, err)
	}

	mark := s.markAdoption
	if mark == nil {
		mark = markAdopted
	}
	if err := mark(dir); err != nil {
		s.Logger.WarnContext(ctx, "could not mark an adopted worker's run directory",
			slog.String("event", "node.adopt_mark_failed"), slog.String("dispatch_id", d.ID),
			slog.String("error", err.Error()))
	}

	_, state := readCheckpoint(dir)
	w := &Worker{
		id: d.ID, dir: dir, socketDir: s.socketDir(d.ID), r: r, turn: rt.Adopted(state), offer: d.Offer,
		started: d.StartQueued,
		adopted: true,
	}

	pid, err := shim.PID(dir)
	if err != nil {
		// The shim writes its PID file before it starts the CLI: nothing was reported started.
		s.Logger.WarnContext(ctx, "an adopted worker's shim has no pid file yet",
			slog.String("event", "node.adopt_without_pid"), slog.String("dispatch_id", d.ID),
			slog.String("error", err.Error()))

		w.shimBy = time.Now().Add(socketWait)
	}

	w.pid = pid
	s.initLoopGuard(w, transcript.FormatOf(dir))
	s.watch(ctx, w)

	return nil
}

// watch follows the worker until it ends; it outlives the call that started it.
func (s *Supervisor) watch(ctx context.Context, w *Worker) {
	if w.startCause == nil {
		w.startCause = cancelCause(ctx)
	}

	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	w.cancel, w.logger, w.done = cancel, s.Logger, make(chan struct{})

	if !s.put(w) {
		cancel()

		return
	}

	s.tails.Go(func() { s.tail(ctx, w) })
}
