// Package runner holds what the node's workers share, whatever their CLI
// (issue #392): the Supervisor, which keeps each worker's lifecycle, and the
// worker's first prompt. Each worker runs under a shim (internal/node/shim)
// in its own session, so it survives a daemon restart. The Supervisor reads
// the shim's journal from a saved offset and hands each line to the turn of
// the worker's Runtime, which knows its CLI; the turn's state is saved with
// the offset, so a new daemon's turn knows what the lines before it said
// (issue #403). The worker talks back through MCP tools
// (internal/node/workertools) over the bridge directory: ask,
// whose questions and answers the Supervisor relays, and finish, whose report
// is the outcome. A worker that exits without finish fails, as Orca reports a
// stop without worker_done.
//
// One lifecycle for every CLI follows Omnara's one map of processes behind
// its processRunner and Orca's session host, whose dialects supply the
// launch and keep "lifecycle and row identity shared"; one stop for every CLI
// follows Omnigent's uniform interrupt.
package runner

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/daemon"
	"github.com/kl3inIT/hypomnema/internal/node/githubapp"
	"github.com/kl3inIT/hypomnema/internal/node/memlimit"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/tempns"
	"github.com/kl3inIT/hypomnema/internal/node/transcript"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Timers.
const (
	// pollEvery is how often the journal is read when it has nothing new.
	pollEvery = 200 * time.Millisecond
	// stopGrace: a worker asked to stop that is still alive after this is killed.
	stopGrace = 30 * time.Second
	// socketWait bounds the wait for a new shim's input socket.
	socketWait = 10 * time.Second
	offsetFile = "offset"
)

// Runtime is what one agent CLI supplies; Supervisor does the rest.
type Runtime interface {
	// Prepare refuses an offer this node cannot run and readies what lives
	// outside the run directory (CLI home, skills).
	Prepare(ctx context.Context, d statedb.Dispatch) (Launch, error)
	// Adopted is the turn of a worker that an earlier daemon started, from
	// the state that daemon saved with the journal's offset (Turn.State); nil
	// when it saved none.
	Adopted(state []byte) Turn
}

// Launch is how one worker is started.
type Launch struct {
	// Format names the journal's format (transcript.SetFormat).
	Format string
	// Write writes the CLI's files into the run directory and says what the
	// shim runs; hostEnv is the git host's environment for the worktree.
	Write func(dir string, hostEnv []string) (shim.Spec, error)
	// First is sent once the shim's socket answers.
	First [][]byte
	Turn  Turn
}

// Turn is the state of one worker's turn, as its CLI tells it.
type Turn interface {
	// Line handles one journal line. It is called from one goroutine at a time.
	Line(ctx context.Context, w *Worker, line []byte)
	// Interrupt is the line that asks the CLI to stop; nil: it is killed at once.
	Interrupt() []byte
	// Result is how the turn went, read once the worker exited.
	Result() Result
	// Outcome is a turn that ended without finish.
	Outcome(ex nodeproto.Exit) nodeproto.Finished
	// State is what the turn learnt from the lines read so far that a daemon
	// restarted after them still needs (the session, the result). It is saved
	// with the journal's offset, handed back to Runtime.Adopted, and called
	// from the goroutine that calls Line.
	State() []byte
}

type turnPoller interface {
	Poll(ctx context.Context, w *Worker, caughtUp bool) (changed bool, killReason string)
}

// TurnSteerer is optionally implemented by a Turn whose CLI accepts mid-turn
// messages over live stdin (issue #688). When ok is false, the Supervisor
// sends a fallback MessageAck so the control plane triggers a steered restart.
type TurnSteerer interface {
	Steer(ctx context.Context, w *Worker, m nodeproto.SteerMessage) (ok bool, fallbackReason string)
}

// TurnBackgroundWorker is optionally implemented by a Turn whose CLI keeps
// session/prompt open while an in-turn non-daemon backgrounded command runs
// (issue #2057; agy 1.5.10+, Orca antigravity-dialect.ts:253-254).
type TurnBackgroundWorker interface {
	BackgroundWork() bool
}

// Result is what the CLI said of its turn.
type Result struct {
	// Done says the CLI ended the turn with its result.
	Done bool
	// Failure is what the CLI said went wrong.
	Failure string
	Usage   *nodeproto.Usage
}

// Session is the CLI's session a Dispatch continues: the one its acceptance
// names, else its offer's.
func Session(d statedb.Dispatch) string {
	if d.Accepted != nil && d.Accepted.CLISessionRef != "" {
		return d.Accepted.CLISessionRef
	}

	return d.Offer.CLISessionRef
}

// Supervisor runs the node's workers, of every runtime.
type Supervisor struct {
	// Home is the node's home: run/<dispatch> holds each shim.
	Home       string
	SocketHome string
	// Exe is the node binary, run as `Exe shim --dir D`.
	Exe string
	// URL is the control plane's base URL, where a worker's tools reach the agent API.
	URL       string
	Worktrees worktree.Maker
	// Isolation runs each worker, and its worktree's setup script, with its
	// Dispatch's temp directory as /tmp and /var/tmp (issue #895); off: with
	// TMPDIR only.
	Isolation tempns.Isolation
	// Memory runs each worker, with its shim, in a systemd scope of its own inside the node's workers' slice,
	// under the memory ceiling the control plane sends (issue #1313); off: in the daemon's own cgroup, as before.
	Memory memlimit.Limit
	// Tagged lists the live processes that carry the tag of each of ids (TaggedProcesses), which keep a Dispatch's
	// temp directory and are counted with what it left (issue #1705, D4 and D5); nil: none is looked for, as a test
	// whose workers share made-up ids with another test's needs.
	Tagged func(ids map[string]bool) map[string][]int
	// Decoders make the transcript Decoder for each journal format so the Supervisor can observe
	// normalized tool calls and results across every runtime for live tool-loop protection (issue #1989).
	Decoders map[string]func() transcript.Decoder
	// LoopGuard configures the per-turn tool-loop detector thresholds; zero values use reference defaults.
	LoopGuard LoopGuardConfig
	// OnLoopNotice is optionally called when the tool-loop guard emits a warn or halt ItemNotice.
	OnLoopNotice func(dispatchID string, item nodeproto.Item)
	Logger       *slog.Logger

	mu   sync.Mutex
	jobs map[string]*Worker
	// emptying are the Dispatches whose end was confirmed and whose scope the node may still kill by itself
	// (emptyAfterEnd): the count of leftovers leaves them out and the owner's command refuses them, so the owner is
	// never shown, to stop by hand, what the node is about to stop (review round 1 of PR #1743). Keeping the worker
	// also lets Release cancel an in-flight D2a lookup or wait for a kill already being written after forget dropped
	// it from jobs (issue #1734, I2).
	emptying map[string]*Worker

	// scopes finds and kills a Dispatch's scope for a stop; nil: the host's, through Memory.
	scopes scopeOps
	// markAdoption writes an adopted worker's marker in its run directory; nil: markAdopted. A test makes it fail.
	markAdoption func(dir string) error
	// ending counts the kills of what was left in a scope after a worker's end (issue #1705, D2a), which run after the
	// end is reported.
	ending sync.WaitGroup
	// tails counts the goroutines that follow a worker until it ends (watch). One adds to ending as it ends, so a
	// wait for ending is whole only after this one: a WaitGroup's Add from zero must happen before its Wait.
	tails sync.WaitGroup
}

// scopeOps is how a stop proves a worker ended in its scope (N3 (b) of the joint design for issues #1546 and #1548)
// and kills what is left there (N4): the host's cgroups, or a test's.
type scopeOps interface {
	// on says the node runs its workers in scopes of the workers' slice.
	on() bool
	// held is the scope an adopted worker's holder is in, and the holder's pid (memlimit.Held).
	held(dir string) (string, int)
	// named is the cgroup of the Dispatch's scope, found by its unit's name (memlimit.Limit.ScopeDir).
	named(ctx context.Context, id string) (string, error)
	// kill kills every process of the scope (memlimit.KillScope).
	kill(dir string) error
}

// hostScopes are the host's scopes, as the Supervisor's Memory makes them.
type hostScopes struct{ limit memlimit.Limit }

func (h hostScopes) on() bool { return h.limit.On() }

func (hostScopes) held(dir string) (string, int) { return memlimit.Held(dir) }

func (h hostScopes) named(ctx context.Context, id string) (string, error) {
	return h.limit.ScopeDir(ctx, id)
}

func (hostScopes) kill(dir string) error { return memlimit.KillScope(dir) }

func (s *Supervisor) scopeOps() scopeOps {
	if s.scopes != nil {
		return s.scopes
	}

	return hostScopes{limit: s.Memory}
}

// proof is what a stop of the worker in dir may take as proof from its scope that it ended: none on a node without
// scopes (the owner's strict rule, 2026-12-02); an adopted worker's holder's scope (memlimit.Held); else the scope its
// shim recorded.
func (s *Supervisor) proof(dir string, adopted bool) shim.Scope {
	ops := s.scopeOps()
	if !ops.on() {
		return shim.Scope{}
	}

	scope := shim.Scope{On: true}
	if adopted {
		scope.Dir, scope.Holder = ops.held(dir)
	}

	return scope
}

// stopShim asks the worker's shim to stop it (shim.StopWith), with what its scope may prove.
func (s *Supervisor) stopShim(ctx context.Context, w *Worker, reason string) error {
	return shim.StopWith(ctx, w.socketDir, reason, s.proof(w.dir, w.adopted))
}

// Worker is one worker the Supervisor follows.
type Worker struct {
	id        string
	dir       string
	socketDir string
	r         daemon.Reporter
	turn      Turn
	logger    *slog.Logger
	offer     nodeproto.Offer
	cancel    context.CancelFunc
	// done is closed when the worker's journal reader returned.
	done chan struct{}
	// shimBy, for an adopted worker whose shim had written no PID file, is
	// when it is taken for one that never started.
	shimBy time.Time

	// adopted says an earlier daemon started the worker: its shim may run outside the workers' slice and is moved
	// into its scope (issue #1313, review round 1).
	adopted bool
	// started says the journal reader has durably queued the start report, or an earlier reader did; startFailure
	// is why it could not, and stoppedUnstarted that the worker was stopped for it.
	started          bool
	startFailure     string
	stoppedUnstarted bool
	// preCheckpoint holds the best-effort hidden Git snapshot captured before the shim launched (issue #1980).
	preCheckpoint *nodeproto.Checkpoint
	// startCause is the cancel cause of the context the worker's start ran with, nil while it is not canceled (nil
	// for an adopted worker): read whenever it is asked, it says whether a release or the daemon's shutdown canceled
	// the start (spared).
	startCause func() error

	mu       sync.Mutex
	pid      int
	stopping bool
	// scope is the cgroup directory of the worker's scope in the workers' slice, once found or made; scopeTried
	// says it was tried; scopeRead is when its memory.events was read last, and oomKills the count read there.
	scope      string
	scopeTried bool
	scopeRead  time.Time
	oomKills   int64
	// uncontained says why an adopted worker could not be put in its scope; it was stopped for it.
	uncontained string
	// loopHalted holds the stop reason when the live tool-loop guard halted the worker (issue #1989).
	loopHalted string
	// loopMu guards loopGuard so journal reading and drainSteers (reset on steered message) serialize safely.
	loopMu    sync.Mutex
	loopGuard *LoopGuard
	// decoder and onLine decode journal lines into normalized items for loopGuard on the tail goroutine.
	decoder transcript.Decoder
	onLine  func(ctx context.Context, w *Worker, line []byte)
	// confirming says the worker's end waits for a confirmed exit record: its record is unconfirmed, or a stop of its
	// shim was asked when it was found dead (N1 and C6 of the joint design for issues #1546 and #1548). The reader
	// reports nothing until one is confirmed, and a stop asked again retries the kill.
	confirming bool
	// retrying says a retried stop runs (Supervisor.confirmStop).
	retrying atomic.Bool
	// dropped are the withdrawn questions this reader took out of the outbox (issue #1553, Q4); only the reader uses it.
	dropped map[int]bool
	// killMu orders a retried stop's kill of the scope with Release: the kill is written only while the worker is
	// still the Supervisor's, and Release waits for one in flight before it goes on (review round 1 of PR #1709).
	killMu sync.Mutex
	// released says Release dropped this worker or found it still emptying after its end: no scope is killed for
	// it after (issue #1734, I2). Written under killMu so a kill already being written finishes first.
	released atomic.Bool
	// steerMu guards steerQueue, steerDraining and steered so live steer messages are delivered in strict arrival
	// FIFO order without blocking the daemon reader (issue #688).
	steerMu       sync.Mutex
	steerQueue    []nodeproto.SteerMessage
	steerDraining bool
	steered       map[string]bool
}

func (w *Worker) isConfirming() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.confirming
}

func (w *Worker) confirm() {
	w.mu.Lock()
	w.confirming = true
	w.mu.Unlock()
}

// ID is the worker's Dispatch.
func (w *Worker) ID() string { return w.id }

// Dir is the worker's run directory.
func (w *Worker) Dir() string { return w.dir }

// Logger is the node's logger.
func (w *Worker) Logger() *slog.Logger { return w.logger }

// Started reports the worker started with the CLI's session, once.
func (w *Worker) Started(ctx context.Context, session string) {
	if w.started {
		return
	}

	pid := w.shimPID()
	if pid == 0 {
		// During adoption the shim may write its PID and the CLI's first line after our initial read.
		var err error
		pid, err = shim.PID(w.dir)
		if err != nil {
			w.startFailed(ctx, err)
			return
		}
	}

	if err := w.r.Started(ctx, "shim:"+strconv.Itoa(pid), session, w.preCheckpoint); err != nil {
		w.startFailed(ctx, err)
		return
	}

	w.started = true
}

func (w *Worker) startFailed(ctx context.Context, err error) {
	w.startFailure = "the start report could not be queued: " + err.Error()
	w.Report(ctx, err)
}

func (w *Worker) shimPID() int {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.pid
}

// Send writes lines to the worker's input.
func (w *Worker) Send(ctx context.Context, lines ...[]byte) error {
	return shim.Send(ctx, w.socketDir, lines...)
}

// TurnUsage reports what a turn of a worker that calls its model from the node consumed, as the turn ends (issue
// #2118).
func (w *Worker) TurnUsage(ctx context.Context, u nodeproto.TurnUsage) {
	w.Report(ctx, w.r.TurnUsage(ctx, u))
}

// Report logs an error of reporting or of writing to the worker.
func (w *Worker) Report(ctx context.Context, err error) {
	if err != nil {
		w.logger.WarnContext(ctx, "reporting a worker",
			slog.String("event", "node.report_failed"), slog.String("dispatch_id", w.id), slog.String("error", err.Error()))
	}
}

func (s *Supervisor) dir(id string) string { return filepath.Join(s.Home, "run", id) }

func (s *Supervisor) socketDir(id string) string {
	if s.SocketHome == "" {
		return s.dir(id)
	}
	return filepath.Join(s.SocketHome, "run", id)
}

func (s *Supervisor) put(w *Worker) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.jobs == nil {
		s.jobs = map[string]*Worker{}
	}

	if _, ok := s.jobs[w.id]; ok {
		return false
	}

	s.jobs[w.id] = w

	return true
}

func (s *Supervisor) get(id string) *Worker {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.jobs[id]
}

func (s *Supervisor) drop(id string) *Worker {
	s.mu.Lock()
	defer s.mu.Unlock()

	w := s.jobs[id]
	delete(s.jobs, id)

	return w
}

// dropForRelease drops the active worker for id and also returns any ended worker whose scope D2a may still be
// emptying, so Release can cancel an in-flight lookup or wait for a kill in flight even after forget dropped it
// (issue #1734, I2).
func (s *Supervisor) dropForRelease(id string) (active, emptying *Worker) {
	s.mu.Lock()
	defer s.mu.Unlock()

	active = s.jobs[id]
	delete(s.jobs, id)

	return active, s.emptying[id]
}

// setEmptying says whether the node may still kill the scope of w's Dispatch by itself after its end.
func (s *Supervisor) setEmptying(w *Worker, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !on {
		if s.emptying[w.id] == w {
			delete(s.emptying, w.id)
		}

		return
	}

	if s.emptying == nil {
		s.emptying = map[string]*Worker{}
	}

	s.emptying[w.id] = w
}

// isEmptying says the node may still kill the scope of the Dispatch id by itself after its end (setEmptying).
func (s *Supervisor) isEmptying(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.emptying[id] != nil
}

// forget drops w, unless its Dispatch was started again since.
func (s *Supervisor) forget(w *Worker) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.jobs[w.id] == w {
		delete(s.jobs, w.id)
	}
}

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

// cancelCause returns a function that reports the cancel cause of ctx, or nil while ctx is not canceled.
func cancelCause(ctx context.Context) func() error {
	return func() error {
		if ctx.Err() == nil {
			return nil
		}

		return context.Cause(ctx)
	}
}

// spared says a release or the daemon's shutdown canceled the worker, at whatever point before it is asked:
// no scope is killed for such a worker, not even once its revoked launch or end is confirmed (issue #1705, I2;
// review rounds 1 and 2 of PR #1731; issue #1734). A start canceled by a stop the control plane asked, or that simply
// returned (daemon.ErrStartReturned), spares nothing.
func (w *Worker) spared() bool {
	if w.released.Load() {
		return true
	}

	if w.startCause == nil {
		return false
	}

	cause := w.startCause()

	return cause != nil && !errors.Is(cause, daemon.ErrStopAsked) && !errors.Is(cause, daemon.ErrStartReturned)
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

// Stop sends the turn's interrupt and closes the worker's input; one still
// alive after stopGrace is killed. A turn with no interrupt is killed at once.
func (s *Supervisor) Stop(id string) {
	if bridgeDir := bridge.Dir(s.dir(id)); bridge.AskHoldEnabled(bridgeDir) {
		bridge.WithdrawOpen(bridgeDir)
	}

	w := s.get(id)
	if w == nil {
		_ = shim.RevokeLaunch(s.dir(id))
		return
	}

	w.mu.Lock()
	already := w.stopping
	w.stopping = true
	confirming := w.confirming
	w.mu.Unlock()

	// A worker whose end is not confirmed is killed again at each stop asked (N1 of the joint design for issues
	// #1546 and #1548); the latch guards only the first interrupt.
	if confirming {
		s.confirmStop(w)

		return
	}

	if already {
		return
	}

	interrupt := w.turn.Interrupt()
	if interrupt == nil {
		w.Report(context.Background(), s.stopShim(context.Background(), w, "the worker was asked to stop"))

		return
	}

	_ = shim.Send(context.Background(), w.socketDir, interrupt, []byte(shim.CloseLine))

	time.AfterFunc(stopGrace, func() {
		if s.get(id) == w {
			w.Report(context.Background(), s.stopShim(context.Background(), w, "the worker did not exit after an interrupt"))
		}
	})
}

// confirmStop retries the stop of a worker whose end is not confirmed, away from the caller, one at a time. When
// the retried stop still cannot prove the worker gone, what is left in the Dispatch's verified scope is killed with
// cgroup.kill, the scope's count of kills for memory read first, and the stop is tried once more, which proves it
// once the scope is empty (N4 of the joint design for issues #1546 and #1548: t3code's AgentScope.kill,
// apps/server/src/process/agentScope.ts:371-428 at 4374266d290a; Nomad's process wrangler at a task's stop,
// client/lib/proclib/wrangler.go:67-86 at e69216abad09; runc reads the OOM count before it kills,
// libcontainer/process_linux.go:800-832 at 7403426c0f95). It runs only for a stop asked, never on Release.
func (s *Supervisor) confirmStop(w *Worker) {
	if !w.retrying.CompareAndSwap(false, true) {
		return
	}

	go func() {
		defer w.retrying.Store(false)

		ctx := context.Background()
		const reason = "the worker was asked to stop"

		w.Report(ctx, s.stopShim(ctx, w, reason))

		if exit, done, _ := shim.ReadExit(w.dir); (done && !exit.Unconfirmed) || s.get(w.id) != w {
			return
		}

		// The stop proves the scope empty with the scope found before the kill: the kill takes an adopted worker's
		// holder with it, after which no holder names the scope (review round 1 of PR #1731).
		if dir := s.killScope(ctx, w); dir != "" {
			w.Report(ctx, shim.StopWith(ctx, w.socketDir, reason, shim.Scope{On: true, Dir: dir}))
			s.keepProof(ctx, w, dir)
		}
	}()
}

// keepProof rewrites the stop record as scope-emptied once a stop that followed a kill of the verified scope dir is
// confirmed and finds that scope empty or gone: the scope may empty only after the kill's own wait, while the stop
// waits for its proof, and no holder names an adopted worker's scope any more (review round 2 of PR #1731).
func (s *Supervisor) keepProof(ctx context.Context, w *Worker, dir string) {
	if dir == "" {
		return
	}

	if exit, done, _ := shim.ReadExit(w.dir); !done || exit.Unconfirmed {
		return
	}

	if empty, err := memlimit.ScopeEmpty(dir, 0); err != nil || !empty {
		return
	}

	if err := writeStopRecord(w.dir, proofScopeEmptied); err != nil {
		s.Logger.WarnContext(ctx, "a confirmed stop found its scope empty, but its proof could not be kept",
			slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))
	}
}

// killScope kills every process left in the worker's verified scope (verifiedScope) and returns that scope; empty
// when it found none or killed nothing. Without such a scope, nothing is killed, and the owner's command ends the
// stop.
func (s *Supervisor) killScope(ctx context.Context, w *Worker) string {
	if !s.scopeOps().on() {
		return ""
	}

	dir, err := s.verifiedScope(ctx, w)
	if err != nil {
		s.Logger.WarnContext(ctx, "a stop that could not be confirmed found no scope of the Dispatch to kill",
			slog.String("event", "node.stop_unconfirmed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))

		return ""
	}

	// A release after the lookup wins: once Release dropped the worker no scope is killed for it, and Release waits
	// for a kill already being written.
	if !s.emptyScope(ctx, w, dir, "a stop that could not be confirmed", func() bool { return s.get(w.id) == w }) {
		return ""
	}

	return dir
}

// verifiedScope is the worker's verified scope: for an adopted worker the one its holder is in (memlimit.Held), else
// the one named for its Dispatch (memlimit.Limit.ScopeDir), and either only when it is the Dispatch's own in the
// workers' slice (memlimit.OwnScope); never a path a file recorded (N4 of the joint design for issues #1546 and
// #1548).
func (s *Supervisor) verifiedScope(ctx context.Context, w *Worker) (string, error) {
	dir, _, err := s.verifiedScopeOf(ctx, w.id, w.dir, w.adopted)

	return dir, err
}

// verifiedScopeOf is verifiedScope for the Dispatch id whose run directory is runDir, adopted or not, with the pid
// of the holder in it, 0 for none.
func (s *Supervisor) verifiedScopeOf(ctx context.Context, id, runDir string, adopted bool) (string, int, error) {
	ops := s.scopeOps()

	var dir string
	var holder int
	var err error
	if adopted {
		dir, holder = ops.held(runDir)
	} else {
		dir, err = ops.named(ctx, id)
	}

	switch {
	case err != nil:
		return "", 0, err
	case dir == "":
		return "", 0, errors.New("no holder keeps the scope of the Dispatch")
	case !memlimit.OwnScope(dir, id):
		return "", 0, fmt.Errorf("%s is not the Dispatch's own scope", dir)
	}

	return dir, holder, nil
}

// scopeEmptyWait bounds the wait, after a scope's kill, for the scope to be empty: as long as a stop waits for its
// proof after its own kill (the shim's proofWait).
const scopeEmptyWait = 2 * time.Second

// emptyScope is the one kill of a Dispatch's verified scope dir, for every caller (N4 of the joint design for issues
// #1546 and #1548, which issue #1705 reuses for D2a and D2c): the scope's count of kills for memory is read first, as
// the kill may take the scope away (runc, libcontainer/process_linux.go:800-832 at 7403426c0f95), then every process
// of the scope and its descendants is killed with cgroup.kill (t3code's AgentScope.kill,
// apps/server/src/process/agentScope.ts:371-428 at 4374266d290a; Nomad's process wrangler,
// client/lib/proclib/wrangler.go:67-86 at e69216abad09), and the scope is waited on until its subtree reads
// "populated 0" or it is gone. That proof is kept in the run directory's stop record (writeStopRecord); before the
// kill, the record says the scope was killed and not yet seen empty, so a kill whose proof never follows, a scope
// still populated past the wait or a node stopped before the proof, keeps the Dispatch's temp directory rather than
// let a later cleanup take the shim's group for proof (review round 1 of PR #1731). A kill whose record cannot be
// written is not made. mine says, under the worker's killMu, that the kill is still the caller's to write; why names
// the caller in the log. It says whether the kill was written.
func (s *Supervisor) emptyScope(ctx context.Context, w *Worker, dir, why string, mine func() bool) bool {
	ops := s.scopeOps()

	w.killMu.Lock()
	if !mine() {
		w.killMu.Unlock()

		return false
	}

	if err := writeStopRecord(w.dir, proofScopeKilled); err != nil {
		w.killMu.Unlock()
		s.Logger.WarnContext(ctx, "the scope of "+why+" is not killed: its stop record could not be written",
			slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))

		return false
	}

	s.readScope(w, dir)
	err := ops.kill(dir)
	w.killMu.Unlock()

	// A scope already gone has nothing left to kill: systemd removes a scope with its last process.
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.Logger.WarnContext(ctx, "could not kill the scope of "+why,
			slog.String("event", "node.scope_kill_failed"), slog.String("dispatch_id", w.id),
			slog.String("cgroup", dir), slog.String("error", err.Error()))

		return false
	}

	s.Logger.InfoContext(ctx, "killed the scope of "+why,
		slog.String("event", "node.scope_killed"), slog.String("dispatch_id", w.id), slog.String("cgroup", dir))

	if !scopeEmptied(dir) {
		s.Logger.WarnContext(ctx, "the scope of "+why+" still holds a process after its kill; no proof is kept",
			slog.String("event", "node.scope_not_empty"), slog.String("dispatch_id", w.id), slog.String("cgroup", dir))

		return true
	}

	// An interruption or a failed rename here leaves the record of the kill alone: a later cleanup keeps the
	// Dispatch's temp directory and says why (the design's P2 note).
	if err := writeStopRecord(w.dir, proofScopeEmptied); err != nil {
		s.Logger.WarnContext(ctx, "the scope of "+why+" was emptied, but its proof could not be kept",
			slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))
	}

	return true
}

// scopeEmptied waits, up to scopeEmptyWait, for a killed scope to hold no live process over its whole subtree, or to
// be gone (memlimit.ScopeEmpty with no holder: the kill killed the holder too).
func scopeEmptied(dir string) bool {
	deadline := time.Now().Add(scopeEmptyWait)

	for {
		if empty, err := memlimit.ScopeEmpty(dir, 0); err == nil && empty {
			return true
		}

		if !time.Now().Before(deadline) {
			return false
		}

		time.Sleep(25 * time.Millisecond)
	}
}

// Release kills the worker and forgets it, reporting nothing. It returns once
// the worker's journal reader has, so nothing of the worker is reported
// after it (Omnara's closeOutputWatch cancels its reader and waits for it to
// be done). The reader never calls Release: its reports are queued, not
// answered. The shim is reached at its private socket, so a worker no daemon follows
// is killed too.
func (s *Supervisor) Release(id string) {
	w, emptying := s.dropForRelease(id)
	dir := s.dir(id)

	if bridgeDir := bridge.Dir(dir); bridge.AskHoldEnabled(bridgeDir) {
		bridge.WithdrawOpen(bridgeDir)
	}

	if w != nil {
		// A retried stop's kill in flight ends first; none starts once the worker is dropped (killScope).
		w.killMu.Lock()
		w.released.Store(true)
		if w.cancel != nil {
			w.cancel()
		}
		w.killMu.Unlock()
		if w.done != nil {
			<-w.done
		}
	}

	if emptying != nil && emptying != w {
		// D2a may still be looking up or killing the ended worker's scope: mark and cancel it under killMu so a kill
		// already being written finishes first and none starts after Release (issue #1734, I2).
		emptying.killMu.Lock()
		emptying.released.Store(true)
		if emptying.cancel != nil {
			emptying.cancel()
		}
		emptying.killMu.Unlock()
		if emptying.done != nil {
			<-emptying.done
		}
	}

	// A shim that listens is asked to stop its worker's whole tree; one that never did has its launch revoked.
	if _, err := os.Stat(filepath.Join(dir, shim.SocketFile)); err == nil {
		_ = shim.StopWith(context.Background(), s.socketDir(id), "the worker was released",
			s.proof(dir, w == nil || w.adopted))
	} else {
		_ = shim.RevokeLaunch(dir)
	}

	memlimit.StopHolder(dir)
}

// Asked records the control plane's id for a question the worker asked. The
// daemon's session applies the control plane's acknowledgement apart from the
// relay, so it may come before the relay has marked the question with its
// report id (issue #1506): it is kept by report id first, and the relay reads
// it after its mark, so the id is recorded whichever comes first.
func (s *Supervisor) Asked(id, reportID, questionID string) {
	dir := bridge.Dir(s.dir(id))

	if err := bridge.Acknowledge(dir, reportID, questionID); err != nil {
		s.Logger.Warn("recording a question's id",
			slog.String("event", "node.question_ack_failed"), slog.String("dispatch_id", id),
			slog.String("error", err.Error()))
	}

	qs, err := bridge.Questions(dir)
	if err != nil {
		return
	}

	for _, q := range qs {
		if r, _ := bridge.Marked(dir, q.Seq, "report"); r == reportID {
			_ = bridge.Mark(dir, q.Seq, "question", questionID)
		}
	}
}

// Refused records that the control plane refused for good the question the
// worker asked with reportID, and why: the worker's waiting ask ends with that
// reason (issue #1518), as Omnara fails a waiting call whose report was
// rejected for good (client_socket.go:1322-1366 at 2ef7f95). It is kept by
// report id, as Asked keeps an id, so it holds whether or not the relay has
// marked the question yet.
func (s *Supervisor) Refused(id, reportID, reason string) {
	if err := bridge.Reject(bridge.Dir(s.dir(id)), reportID, reason); err != nil {
		s.Logger.Warn("recording a question's refusal",
			slog.String("event", "node.question_refusal_failed"), slog.String("dispatch_id", id),
			slog.String("error", err.Error()))
	}
}

// Answer passes an answer to the waiting ask and acknowledges it. An answer
// for a question not yet known here is ignored; it comes again until
// acknowledged.
func (s *Supervisor) Answer(id string, q nodeproto.Question) {
	w := s.get(id)
	if w == nil || q.Answer == nil {
		return
	}

	dir := bridge.Dir(w.dir)

	qs, err := bridge.Questions(dir)
	if err != nil {
		return
	}

	ctx := context.Background()

	for _, mine := range qs {
		if qid, _ := bridge.Marked(dir, mine.Seq, "question"); qid != q.ID {
			continue
		}

		if _, done, _ := bridge.Answered(dir, mine.Seq); !done {
			if err := bridge.Answer(dir, mine.Seq, answerText(q)); err != nil {
				return
			}
		}

		w.Report(ctx, w.r.AnswerReceived(ctx, q.ID))

		return
	}
}

// WorkingInBackground reports whether the active worker of Dispatch id is waiting on an in-turn non-daemon
// backgrounded command (issue #2057).
func (s *Supervisor) WorkingInBackground(id string) bool {
	w := s.get(id)
	if w == nil {
		return false
	}

	w.mu.Lock()
	inactive := w.stopping || w.confirming
	w.mu.Unlock()
	if inactive {
		return false
	}

	bw, ok := w.turn.(TurnBackgroundWorker)

	return ok && bw.BackgroundWork()
}

// Steer enqueues a live message for a running worker in strict arrival FIFO order
// and drains it asynchronously, sending a durable MessageAck (or fallback ack when
// the runtime cannot steer mid-turn). Redeliveries of an already-handled message
// id are ignored (issue #688).
func (s *Supervisor) Steer(id string, m nodeproto.SteerMessage) {
	w := s.get(id)
	if w == nil || m.ID == "" {
		return
	}

	w.mu.Lock()
	notReady := w.stopping || w.confirming
	w.mu.Unlock()
	if notReady {
		return
	}

	w.steerMu.Lock()
	if w.steered == nil {
		w.steered = map[string]bool{}
	}
	if w.steered[m.ID] {
		w.steerMu.Unlock()
		return
	}
	w.steered[m.ID] = true
	w.steerQueue = append(w.steerQueue, m)
	startDrainer := !w.steerDraining
	if startDrainer {
		w.steerDraining = true
	}
	w.steerMu.Unlock()

	if startDrainer {
		go s.drainSteers(id, w)
	}
}

func (s *Supervisor) drainSteers(id string, w *Worker) {
	ctx := context.Background()

	for {
		w.steerMu.Lock()
		if len(w.steerQueue) == 0 {
			w.steerDraining = false
			w.steerMu.Unlock()
			return
		}
		m := w.steerQueue[0]
		w.steerQueue = w.steerQueue[1:]
		w.steerMu.Unlock()

		if s.get(id) != w {
			w.steerMu.Lock()
			w.steerDraining = false
			w.steerMu.Unlock()
			return
		}

		steerer, ok := w.turn.(TurnSteerer)
		if !ok {
			w.Report(ctx, w.r.MessageAcked(ctx, nodeproto.MessageAck{
				MessageID: m.ID, Fallback: true, Reason: "runtime does not support active steering",
			}))
			continue
		}

		accepted, reason := steerer.Steer(ctx, w, m)
		if accepted {
			// Committed owner input resets the per-turn tool-loop streak (openclaw tool-repeat-guard.ts:7, 32-35).
			w.resetLoopGuard()
			w.Report(ctx, w.r.MessageAcked(ctx, nodeproto.MessageAck{MessageID: m.ID}))
			continue
		}

		w.Report(ctx, w.r.MessageAcked(ctx, nodeproto.MessageAck{
			MessageID: m.ID, Fallback: true, Reason: reason,
		}))
	}
}

// answerText is the answer a waiting `ask` returns: the chosen option and
// its text, and for a question of several decisions each one's, after its
// header (issue #1219), as opencode tells its model each question with its
// answer (packages/core/src/tool/plugin/question.ts:38-46).
func answerText(q nodeproto.Question) string {
	ds := decisions(q)
	if len(ds) == 1 {
		return ds[0].answer
	}

	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.header+": "+d.answer)
	}

	return strings.Join(out, "\n")
}

// decision is one decision of an answered question, with its answer.
type decision struct {
	header, text, answer string
}

// decisions are an answered question's decisions in order: the first, then
// the more, each with the answer at its place. A question asked before issue
// #1219 is one.
func decisions(q nodeproto.Question) []decision {
	if q.Answer == nil {
		return nil
	}

	out := []decision{{header: q.Header, text: q.Text, answer: choiceText(q.Options, q.Answer.Option, q.Answer.Text)}}

	for i, p := range q.More {
		var c nodeproto.Choice
		if i < len(q.Answer.More) {
			c = q.Answer.More[i]
		}

		out = append(out, decision{header: p.Header, text: p.Text, answer: choiceText(p.Options, c.Option, c.Text)})
	}

	return out
}

func choiceText(options []nodeproto.Option, option *int, text string) string {
	label := ""

	if option != nil && *option >= 0 && *option < len(options) {
		label = options[*option].Label
	}

	return strings.TrimSpace(label + " " + text)
}

// relay submits the questions the worker asked that the daemon has not. Each goes under a report id derived from its
// bridge question (issue #1553, Q5), so a relay repeated after a restart, before the question's mark, sends the same
// report, and a control plane that kept it answers with the same question. A question whose ask was withdrawn is never
// sent, and one queued is taken out of the outbox (Q4).
func (s *Supervisor) relay(ctx context.Context, w *Worker) {
	dir := bridge.Dir(w.dir)

	qs, err := bridge.Questions(dir)
	if err != nil {
		return
	}

	// earlier are the reports an earlier release queued for this worker's unmarked questions, read once a relay
	// needs them (read).
	var (
		earlier map[int]string
		read    bool
	)

	// earlierOf returns the report an earlier release queued for seq; known is false when the outbox could not be
	// read, and the question then waits for the next pass rather than be asked under another id.
	earlierOf := func(seq int) (id string, ok, known bool) {
		if !w.adopted {
			return "", false, true
		}

		if !read {
			queued, err := w.r.QueuedAsks(ctx)
			if err != nil {
				w.Report(ctx, err)

				return "", false, false
			}

			earlier, read = earlierReports(dir, w.id, qs, queued), true
		}

		id, ok = earlier[seq]

		return id, ok, true
	}

	for _, q := range qs {
		reportID, sent := bridge.Marked(dir, q.Seq, "report")
		if bridge.Withdrawn(dir, q.Seq) {
			if w.dropped[q.Seq] {
				continue
			}

			drop := []string{reportID}
			if !sent {
				// A relay stopped before its mark may have queued the derived id, and an earlier release its own.
				drop = []string{daemon.QuestionReportID(w.id, q.Seq)}

				id, ok, known := earlierOf(q.Seq)
				if !known {
					continue
				}

				if ok {
					_ = bridge.Mark(dir, q.Seq, "report", id)
					drop = append(drop, id)
				}
			}

			withdraw(ctx, w, q.Seq, drop)

			continue
		}

		if sent {
			recordAcknowledged(dir, q.Seq, reportID)

			continue
		}

		if w.adopted && !w.started {
			// A question proves the CLI ran, even if an older daemon checkpointed its start line without reporting it.
			w.Started(ctx, "")
			if !w.started {
				// No question goes ahead of its start, and the worker would wait on it for ever: it is stopped,
				// and ends start_failed with the reason (review round 1 of PR #1467).
				if !w.stoppedUnstarted {
					w.stoppedUnstarted = true
					w.Report(ctx, s.stopShim(ctx, w, w.startFailure))
				}

				return
			}
		}

		if reportID, ok := answeredUnmarked(dir, w.id, q.Seq); ok {
			// The control plane answered the report before the daemon that sent it marked the question: it is not
			// sent again.
			_ = bridge.Mark(dir, q.Seq, "report", reportID)
			recordAcknowledged(dir, q.Seq, reportID)

			continue
		}

		reportID, adopted, known := earlierOf(q.Seq)
		if !known {
			continue
		}

		if adopted {
			_ = bridge.Mark(dir, q.Seq, "report", reportID)
			recordAcknowledged(dir, q.Seq, reportID)

			continue
		}

		reportID, err := w.r.Ask(ctx, q.Seq, q.Ask)
		if err != nil {
			w.Report(ctx, err)

			continue
		}

		_ = bridge.Mark(dir, q.Seq, "report", reportID)
		recordAcknowledged(dir, q.Seq, reportID)
	}
}

// withdraw takes a withdrawn question out of the outbox, once for each reader: the report it was sent with, or else
// the one derived from it, which a relay stopped before its mark may have queued, and the one an earlier release queued
// for it (issue #1553, Q4; review round 1 of PR #1722).
func withdraw(ctx context.Context, w *Worker, seq int, reportIDs []string) {
	for _, reportID := range reportIDs {
		if err := w.r.Withdraw(ctx, reportID); err != nil {
			w.Report(ctx, err)

			return
		}
	}

	if w.dropped == nil {
		w.dropped = map[int]bool{}
	}

	w.dropped[seq] = true
}

// answeredUnmarked returns the report id derived from a question when the control plane's answer to it was kept, its
// id or its refusal, though the question was never marked: the daemon stopped between the send and the mark.
func answeredUnmarked(dir, dispatchID string, seq int) (string, bool) {
	reportID := daemon.QuestionReportID(dispatchID, seq)
	if _, ok := bridge.Acknowledged(dir, reportID); ok {
		return reportID, true
	}

	if _, ok := bridge.RefusedReport(dir, reportID); ok {
		return reportID, true
	}

	return "", false
}

// earlierReports pairs the bridge questions an earlier release relayed without marking them with the reports it
// queued for them under random ids (the joint design's follow-up 4, adopted in issue #1553's review): each such
// question, oldest first, takes the oldest queued question of the same text that no bridge question was marked with
// and no earlier one took. Asked again under the derived id, it would be asked twice. A question this release relayed
// (its derived id queued or answered) is none of them. A withdrawn question takes its report too, so the daemon finds
// that report withdrawn and the next question of the same text keeps its own (review round 1 of PR #1722).
func earlierReports(dir, dispatchID string, qs []bridge.Question, queued []nodeproto.Report) map[int]string {
	taken, derived := map[string]bool{}, map[string]bool{}

	for _, q := range qs {
		if id, ok := bridge.Marked(dir, q.Seq, "report"); ok {
			taken[id] = true
		}
	}

	for _, r := range queued {
		if _, ok := daemon.QuestionSeq(dispatchID, r.ReportID); ok {
			derived[r.ReportID] = true
		}
	}

	out := map[int]string{}

	for _, q := range qs {
		if _, sent := bridge.Marked(dir, q.Seq, "report"); sent {
			continue
		}

		if _, ok := answeredUnmarked(dir, dispatchID, q.Seq); ok || derived[daemon.QuestionReportID(dispatchID, q.Seq)] {
			continue
		}

		want, err := json.Marshal(q.Ask)
		if err != nil {
			continue
		}

		for _, r := range queued {
			if taken[r.ReportID] || derived[r.ReportID] {
				continue
			}

			var a nodeproto.Ask
			if json.Unmarshal(r.Payload, &a) != nil {
				continue
			}

			if got, err := json.Marshal(a); err == nil && bytes.Equal(got, want) {
				out[q.Seq], taken[r.ReportID] = r.ReportID, true

				break
			}
		}
	}

	return out
}

// Withdrawn says the worker withdrew the question it asked with reportID (issue #1553, Q4): the daemon checks it just
// before it sends the question. A report an earlier release queued for a question it never marked is found through
// the same pairing the relay adopts it by, so it is found before a relay ran (review round 1 of PR #1722).
func (s *Supervisor) Withdrawn(id, reportID string) bool {
	dir := bridge.Dir(s.dir(id))

	if seq, ok := daemon.QuestionSeq(id, reportID); ok {
		return bridge.Withdrawn(dir, seq)
	}

	qs, err := bridge.Questions(dir)
	if err != nil {
		return false
	}

	for _, q := range qs {
		if marked, _ := bridge.Marked(dir, q.Seq, "report"); marked == reportID {
			return bridge.Withdrawn(dir, q.Seq)
		}
	}

	w := s.get(id)
	if w == nil {
		return false
	}

	queued, err := w.r.QueuedAsks(context.Background())
	if err != nil {
		return false
	}

	for seq, earlier := range earlierReports(dir, id, qs, queued) {
		if earlier == reportID {
			return bridge.Withdrawn(dir, seq)
		}
	}

	return false
}

// recordAcknowledged marks a sent question with the control plane's id once
// Asked has kept it, for an acknowledgement that came before the question's
// report mark (issue #1506).
func recordAcknowledged(dir string, seq int, reportID string) {
	if _, known := bridge.Marked(dir, seq, "question"); known {
		return
	}

	if questionID, ok := bridge.Acknowledged(dir, reportID); ok {
		_ = bridge.Mark(dir, seq, "question", questionID)
	}
}

// tail reads the journal from the saved offset until the worker exits, or
// until it is released: a canceled reader reports nothing more. An exit
// record that is not confirmed ends nothing: the reader keeps the worker and
// watches the record until a confirmed one replaces it (N1 of the joint
// design for issues #1546 and #1548).
func (s *Supervisor) tail(ctx context.Context, w *Worker) {
	defer close(w.done)

	offset, _ := readCheckpoint(w.dir)
	poller, polls := w.turn.(turnPoller)

	for {
		n, err := readFrom(ctx, w, offset, polls)
		offset += n

		if n > 0 {
			writeCheckpoint(w.dir, offset, w.turn.State())
		}
		s.relay(ctx, w)
		s.relayPublish(ctx, w)

		if err != nil {
			s.Logger.WarnContext(ctx, "reading a worker's journal",
				slog.String("event", "node.journal_failed"), slog.String("dispatch_id", w.id),
				slog.String("error", err.Error()))
		}

		if n == 0 && ctx.Err() == nil {
			exit, done, _ := shim.ReadExit(w.dir)
			if done {
				// Read once more: the last lines may have landed with the exit.
				if more, _ := readFrom(ctx, w, offset, polls); more > 0 {
					offset += more
					writeCheckpoint(w.dir, offset, w.turn.State())

					continue
				}

				if exit.Unconfirmed {
					w.confirm()
				} else {
					// A question asked just before the exit is still relayed.
					s.relay(ctx, w)
					s.ended(ctx, w, exit)

					return
				}
			}
		}
		s.watchScope(ctx, w)

		forceStopping := false
		if polls && ctx.Err() == nil {
			changed, reason := poller.Poll(ctx, w, n == 0 && err == nil)
			if changed {
				writeCheckpoint(w.dir, offset, w.turn.State())
			}
			// The turn's kill is asked once; a stop whose end is not confirmed is retried only when one is asked.
			if reason != "" && !w.isConfirming() {
				forceStopping = true
				w.Report(ctx, s.stopShim(ctx, w, reason))
				w.confirm()
			}
		}
		// A shim found dead is stopped once: its exit record, the shim's own or what the stop proved, is read next;
		// with none, the worker's end is unconfirmed (C6 of the joint design for issues #1546 and #1548). No exit is
		// made up while a process of the worker may live.
		if !forceStopping && n == 0 && ctx.Err() == nil && !w.isConfirming() {
			if gone, why := shimGone(w); gone {
				w.Report(ctx, s.stopShim(ctx, w, why))
				w.confirm()

				continue
			}
		}

		if polls && n > 0 && ctx.Err() == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pollEvery):
		}
	}
}

// shimGone says whether the worker's shim is dead, or, for an adopted worker
// whose shim had written no PID file, has not written one within socketWait.
func shimGone(w *Worker) (bool, string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.pid == 0 && !w.shimBy.IsZero() {
		if pid, err := shim.PID(w.dir); err == nil {
			w.pid = pid
		} else if time.Now().After(w.shimBy) {
			return true, "the shim did not start"
		}
	}

	return w.pid > 0 && !shim.Alive(w.pid), "the shim died"
}

// readFrom hands every complete line after offset to the turn and returns
// how many bytes it consumed; a released worker's turn is handed no more.
func readFrom(ctx context.Context, w *Worker, offset int64, batch bool) (int64, error) {
	path := filepath.Join(w.dir, shim.JournalFile)

	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}

	if err != nil {
		return 0, err
	}

	if info.Size() <= offset {
		return 0, nil
	}

	f, err := os.Open(path) //nolint:gosec // the runner's own directory
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}

	if err != nil {
		return 0, err
	}
	defer f.Close() //nolint:errcheck // read only

	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 0, err
	}

	br := bufio.NewReaderSize(f, 64<<10)

	var n int64

	for count := 0; (!batch || count < 128) && ctx.Err() == nil; count++ {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// A partial line waits for the rest.
			return n, nil
		}

		if err != nil {
			return n, err
		}

		n += int64(len(line))

		w.turn.Line(ctx, w, line)
		if w.onLine != nil {
			w.onLine(ctx, w, line)
		}
	}

	return n, nil
}

// ended reports the outcome once the worker exited. An exit that is not
// confirmed reports nothing and keeps the worker (N1 of the joint design for
// issues #1546 and #1548).
func (s *Supervisor) ended(ctx context.Context, w *Worker, exit shim.Exit) {
	if exit.Unconfirmed {
		return
	}

	// What is left in the verified scope is killed once the end is reported (issue #1705, D2a); an adopted worker's
	// scope is the one its holder is in, which the holder keeps until the cleanup proves it (I4).
	held, holder := s.heldScope(w)
	defer s.emptyAfterEnd(ctx, w, held, holder)

	// Marked before the worker is forgotten, so no look finds it neither followed nor being emptied.
	s.setEmptying(w, true)
	s.forget(w)

	postCheckpoint := s.captureTurnCheckpoint(ctx, w.id, w.offer, "post")

	w.mu.Lock()
	stopping := w.stopping
	w.mu.Unlock()

	started := w.started
	res := w.turn.Result()

	code := exit.Code
	ex := nodeproto.Exit{Kind: "exited", Code: &code, Signal: exit.Signal}

	if exit.Signal != "" {
		ex = nodeproto.Exit{Kind: "signaled", Signal: exit.Signal}
	}

	// A process of the worker the kernel killed for memory makes the exit's reason oom_killed, whichever process
	// it was, as containerd says OOMKilled for a container whose child was (internal/cri/server/events.go:197-200).
	// The count is the shim's, read in its scope as it exited, or what the Supervisor read of the scope while the
	// worker ran, for a shim that could not count it (one an earlier daemon started, one the kernel killed).
	kills := max(exit.OOMKills, s.scopeKills(w))
	if kills > 0 && !stopping {
		ex.Reason = nodeproto.ExitOOMKilled
		s.endedForMemory(ctx, w, started, oomSummary(kills), ex, res, postCheckpoint)

		return
	}

	w.mu.Lock()
	uncontained := w.uncontained
	w.mu.Unlock()

	if uncontained != "" && !stopping {
		s.endedUncontained(ctx, w, started, uncontained, ex, res, postCheckpoint)

		return
	}

	w.mu.Lock()
	loopHalted := w.loopHalted
	w.mu.Unlock()

	if loopHalted != "" && !stopping {
		s.endedForToolLoop(ctx, w, started, loopHalted, ex, res, postCheckpoint)

		return
	}

	if stopping {
		w.Report(ctx, w.r.Stopped(ctx, postCheckpoint))

		return
	}

	final, finished, err := bridge.Finished(bridge.Dir(w.dir))
	if err != nil {
		w.Report(ctx, err)
	}

	// A worker whose start the control plane may not have heard says it again before its result: an adopted one, or
	// one whose CLI said it started but whose start report could not be queued (issue #1547). If it still cannot be,
	// the worker ends start_failed with the reason, the one outcome a Dispatch still starting admits, rather than a
	// result the control plane refuses while the Task waits on it.
	unqueued := w.adopted || w.startFailure != ""
	if unqueued && !started && (finished || res.Done) {
		w.Started(ctx, "")
		started = w.started
	}

	switch {
	case !started && (!res.Done || unqueued):
		summary := FirstLine(w.startFailure, res.Failure, exit.Error, stderr(w.dir))
		w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
			Class: "start_failed", Summary: summary, Exit: ex, Checkpoint: postCheckpoint,
		}))
	case finished:
		w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
			Summary: final.Summary, Evidence: final.Evidence, Gate: final.Gate, Exit: ex, Usage: res.Usage,
			Checkpoint: postCheckpoint,
		}))
	case !res.Done && res.Failure == "":
		// No result and nothing said: the outcome is unknown.
		w.Report(ctx, w.r.Exited(ctx, postCheckpoint))
	default:
		out := w.turn.Outcome(ex)
		out.Checkpoint = postCheckpoint
		w.Report(ctx, w.r.Finished(ctx, out))
	}
}

// heldScope is the scope an adopted worker's holder is in, and the holder's pid, while the holder runs; empty and 0
// for any other worker.
func (s *Supervisor) heldScope(w *Worker) (string, int) {
	if !w.adopted || !s.scopeOps().on() {
		return "", 0
	}

	return s.scopeOps().held(w.dir)
}

// emptyAfterEnd kills what is left in the verified scope of a worker whose end is confirmed and reported: processes
// that left the shim's tree, or that an older shim, which did not drain its tree, left behind (issue #1705, D2a). The
// report is not held back for it (the owner's decision I1 of 2026-12-02, as t3code stops a run's scope after its exit
// without blocking, apps/server/src/process/agentScope.ts:371-388 at 4374266d290a; Nomad kills a task's cgroup at
// its stop, client/lib/proclib/wrangler.go:83-84 at e69216abad09). held is an adopted worker's scope and holder its
// holder's pid: a scope where only the holder is left over the whole subtree is not killed, and the holder is left
// for the cleanup that proves it (D3 (b2) and I4). A worker released before its end was read kills nothing: a release
// is no proof.
func (s *Supervisor) emptyAfterEnd(ctx context.Context, w *Worker, held string, holder int) {
	if !s.scopeOps().on() || ctx.Err() != nil || w.spared() {
		s.setEmptying(w, false)

		return
	}

	s.ending.Go(func() {
		defer s.setEmptying(w, false)

		lookup := context.WithoutCancel(ctx)

		dir := held
		if !w.adopted {
			dir, _ = s.scopeOps().named(lookup, w.id)
			holder = 0
		}

		// A scope already gone, as systemd removes one with its last process, leaves nothing to kill.
		if dir == "" || !memlimit.OwnScope(dir, w.id) || ctx.Err() != nil || w.spared() {
			return
		}

		// Only a scope still populated after the end is killed, as t3code stops only such a scope; an empty one, as
		// after a stop's kill, gives its proof as it is. One where only the adopted worker's holder is left keeps it:
		// the cleanup proves it and stops the holder (I4).
		if empty, err := memlimit.ScopeEmpty(dir, 0); err == nil && empty {
			if err := writeStopRecord(w.dir, proofScopeEmptied); err != nil {
				s.Logger.WarnContext(lookup, "the scope of an ended worker is empty, but its proof could not be kept",
					slog.String("event", "node.stop_record_failed"), slog.String("dispatch_id", w.id),
					slog.String("error", err.Error()))
			}

			return
		}

		if alone, err := memlimit.ScopeEmpty(dir, holder); holder > 0 && err == nil && alone {
			return
		}

		s.emptyScope(lookup, w, dir, "an ended worker", func() bool { return ctx.Err() == nil && !w.spared() })
	})
}

// endedForMemory ends a worker one of whose processes the kernel killed for memory the same way whenever it
// happened (issue #1313, review round 1): it failed (worker_error), as Kubernetes takes an OOMKilled container for
// a failure even when it exited 0 (pkg/kubelet/kuberuntime/helpers.go:170-177). The kill comes first in the summary,
// then what the worker said, its finish report's summary and evidence included. A worker killed before its CLI said
// it started did run: it is reported started first, so it does not end as a start that failed.
func (s *Supervisor) endedForMemory(ctx context.Context, w *Worker, started bool, oom string, ex nodeproto.Exit,
	res Result, postCP *nodeproto.Checkpoint,
) {
	// An adopted worker counts as started on the node, but the control plane may not have been told: an earlier
	// daemon may have ended before its started report went (review round 2). It is said again; a control plane
	// that knows already refuses it, which changes nothing.
	switch {
	case !started:
		w.Started(ctx, "")
	case w.adopted:
		w.Report(ctx, w.r.Started(ctx, "shim:"+strconv.Itoa(w.shimPID()), "", w.preCheckpoint))
	}

	f := nodeproto.Finished{Class: "worker_error", Exit: ex, Usage: res.Usage, Checkpoint: postCP}
	said := res.Failure

	final, finished, err := bridge.Finished(bridge.Dir(w.dir))
	if err != nil {
		w.Report(ctx, err)
	}

	if finished {
		said, f.Evidence = final.Summary, final.Evidence
		if final.Gate != nil {
			said = strings.TrimSpace(said + "\n\nIt ended to ask: " + final.Gate.Text)
		}
	}

	f.Summary = withOOM(oom, said)
	w.Report(ctx, w.r.Finished(ctx, f))
}

// scopeEvery is how often a worker's scope's memory.events is read while it runs.
const scopeEvery = time.Second

// watchScope keeps a worker in its scope of the workers' slice and reads that scope's kills for memory while it runs
// (issue #1313). A worker an earlier daemon started outside the slice, before the node limited its workers or before
// it updated itself, is moved into its own scope there (memlimit.Limit.Adopt), so no worker runs outside the
// ceiling; one this daemon started is already in it. A move that fails is logged and not tried again.
func (s *Supervisor) watchScope(ctx context.Context, w *Worker) {
	if !s.Memory.On() {
		return
	}

	w.mu.Lock()
	pid, tried, dir, due := w.pid, w.scopeTried, w.scope, time.Since(w.scopeRead) >= scopeEvery
	w.mu.Unlock()

	if pid <= 0 {
		return
	}

	if !tried {
		var err error
		if w.adopted {
			dir, err = s.adoptScope(ctx, w, pid)
		} else {
			dir, err = memlimit.ScopeOf(pid)
		}

		switch {
		case err != nil && w.adopted:
			// An adopted worker that could not be put under the ceiling, or was left frozen, does not run on: it is
			// stopped and fails, saying why (review round 3).
			s.Logger.ErrorContext(ctx, "could not put an adopted worker in its scope of the workers' slice; stopping it",
				slog.String("event", "node.memory_scope_failed"), slog.String("dispatch_id", w.id),
				slog.String("error", err.Error()))

			w.mu.Lock()
			w.uncontained = err.Error()
			w.mu.Unlock()

			w.Report(ctx, s.stopShim(ctx, w, "the worker could not be moved into the workers' slice"))
		case err != nil:
			s.Logger.WarnContext(ctx, "could not put a worker in its scope of the workers' slice",
				slog.String("event", "node.memory_scope_failed"), slog.String("dispatch_id", w.id),
				slog.String("error", err.Error()))
		case w.adopted:
			s.Logger.InfoContext(ctx, "moved an adopted worker into its scope of the workers' slice",
				slog.String("event", "node.memory_scope_adopted"), slog.String("dispatch_id", w.id),
				slog.String("cgroup", dir))
		}

		w.mu.Lock()
		w.scopeTried, w.scope = true, dir
		w.mu.Unlock()
	}

	if dir != "" && (due || !tried) {
		s.readScope(w, dir)
	}
}

// adoptScope moves a worker an earlier daemon started into its scope, with a holder that keeps the scope until the
// cleanup proves the worker's stop (memlimit.Holder; issue #1705, I4): its shim may not count kills for memory
// itself, and the scope is the proof of its stop. The recorded holder, if
// still alive, is included in the move so adoption can resume after a daemon dies.
func (s *Supervisor) adoptScope(ctx context.Context, w *Worker, pid int) (string, error) {
	holder, err := memlimit.StartHolder(w.dir)
	if err != nil {
		s.Logger.WarnContext(ctx, "could not start the holder of an adopted worker's scope",
			slog.String("event", "node.memory_scope_holder_failed"), slog.String("dispatch_id", w.id),
			slog.String("error", err.Error()))
	}

	tree := func() []int {
		pids := shim.Tree(pid)
		if holder.PID > 0 && len(pids) > 0 {
			pids = append(pids, holder.PID)
		}

		return pids
	}

	dir, err := s.Memory.Adopt(ctx, w.id, w.offer.MemoryLimit, tree)
	if dir == "" {
		memlimit.StopHolder(w.dir)
	}

	return dir, err
}

// readScope reads the kills for memory in a worker's scope, keeping the largest count seen.
func (s *Supervisor) readScope(w *Worker, dir string) {
	n, err := memlimit.ScopeOOMKills(dir)

	w.mu.Lock()
	defer w.mu.Unlock()

	w.scopeRead = time.Now()
	if err == nil && n > w.oomKills {
		w.oomKills = n
	}
}

// scopeKills is the kills for memory read in the worker's scope, read once more as it ended: an adopted worker's
// scope is kept by its holder past this read, so a kill its shim did not count is not lost when the worker's last
// process exits (issue #1313, review round 2). The holder is stopped by the cleanup that proves the worker's stop
// (issue #1705, I4), or by a release.
func (s *Supervisor) scopeKills(w *Worker) int64 {
	w.mu.Lock()
	dir := w.scope
	w.mu.Unlock()

	if dir == "" {
		dir = memlimit.HeldScope(w.dir)
	}

	if dir != "" {
		s.readScope(w, dir)
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	return w.oomKills
}

// endedUncontained ends an adopted worker the Supervisor stopped because it could not put it in its scope of the
// workers' slice (review round 3): it failed, and says why. As after a kill for memory, the control plane is told it
// started first, which it refuses when it knew.
func (s *Supervisor) endedUncontained(ctx context.Context, w *Worker, started bool, why string, ex nodeproto.Exit,
	res Result, postCP *nodeproto.Checkpoint,
) {
	switch {
	case !started:
		w.Started(ctx, "")
	case w.adopted:
		w.Report(ctx, w.r.Started(ctx, "shim:"+strconv.Itoa(w.shimPID()), "", w.preCheckpoint))
	}

	w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
		Class: "worker_error", Exit: ex, Usage: res.Usage, Checkpoint: postCP,
		Summary: "the worker could not be moved into " + nodeproto.WorkerSlice + ": " + why,
	}))
}

// initLoopGuard attaches a per-turn LoopGuard and, when a transcript Decoder is registered for format,
// wires journal-line observation onto w (issue #1989).
func (s *Supervisor) initLoopGuard(w *Worker, format string) {
	w.loopMu.Lock()
	if w.loopGuard == nil {
		w.loopGuard = NewLoopGuard(s.LoopGuard)
	}
	w.loopMu.Unlock()

	if s.Decoders == nil || format == "" {
		return
	}
	fn := s.Decoders[format]
	if fn == nil {
		return
	}
	w.decoder = fn()
	w.onLine = s.observeJournalLine
}

// resetLoopGuard clears w's per-turn tool-loop state after a live steered message is accepted.
func (w *Worker) resetLoopGuard() {
	w.loopMu.Lock()
	if w.loopGuard != nil {
		w.loopGuard.Reset()
	}
	w.loopMu.Unlock()
}

// observeJournalLine decodes one journal line into normalized transcript items and feeds them to w's
// per-turn LoopGuard (issue #1989).
func (s *Supervisor) observeJournalLine(ctx context.Context, w *Worker, line []byte) {
	if w.decoder == nil {
		return
	}

	for _, item := range w.decoder.Line(line) {
		w.loopMu.Lock()
		guard := w.loopGuard
		var decision LoopDecision
		if guard != nil {
			decision = guard.ObserveItem(item)
		}
		w.loopMu.Unlock()

		switch decision.Action {
		case LoopActionAllow:
			continue
		case LoopActionWarn:
			if s.Logger != nil {
				s.Logger.WarnContext(ctx, "detected a repetitive tool-call pattern",
					slog.String("event", "node.tool_loop_warn"), slog.String("dispatch_id", w.id),
					slog.String("code", decision.Code), slog.String("tool", decision.Tool),
					slog.Int("count", decision.Count))
			}
			if s.OnLoopNotice != nil {
				s.OnLoopNotice(w.id, decision.Notice())
			}
		case LoopActionHalt:
			w.mu.Lock()
			already := w.loopHalted != "" || w.stopping
			if !already {
				w.loopHalted = decision.Message
			}
			confirming := w.confirming
			w.mu.Unlock()

			if already {
				return
			}
			if s.Logger != nil {
				s.Logger.WarnContext(ctx, "stopping a worker caught in a tool-call loop",
					slog.String("event", "node.tool_loop_halt"), slog.String("dispatch_id", w.id),
					slog.String("code", decision.Code), slog.String("tool", decision.Tool),
					slog.Int("count", decision.Count))
			}
			if s.OnLoopNotice != nil {
				s.OnLoopNotice(w.id, decision.Notice())
			}
			if !confirming {
				w.Report(ctx, s.stopShim(ctx, w, decision.Message))
				w.confirm()
			}
			return
		}
	}
}

// endedForToolLoop reports a worker halted by the live tool-loop guard as worker_error with the
// explicit loop reason (issue #1989), mirroring endedForMemory and endedUncontained.
func (s *Supervisor) endedForToolLoop(ctx context.Context, w *Worker, started bool, why string, ex nodeproto.Exit,
	res Result, postCP *nodeproto.Checkpoint,
) {
	switch {
	case !started:
		w.Started(ctx, "")
	case w.adopted:
		w.Report(ctx, w.r.Started(ctx, "shim:"+strconv.Itoa(w.shimPID()), "", w.preCheckpoint))
	}

	w.Report(ctx, w.r.Finished(ctx, nodeproto.Finished{
		Class: "worker_error", Exit: ex, Usage: res.Usage, Summary: why, Checkpoint: postCP,
	}))
}

// oomSummary names a kill for memory in a Dispatch's result (issue #1313).
func oomSummary(kills int64) string {
	what := "a process"
	if kills > 1 {
		what = strconv.FormatInt(kills, 10) + " processes"
	}

	return nodeproto.ExitOOMKilled + ": the kernel killed " + what + " of this worker for memory, at the limit of " +
		"the node's workers (" + nodeproto.WorkerSlice + ") or of its profile's limits.memory"
}

// withOOM is the summary of a worker killed for memory: the kill, then what was said besides, if anything.
func withOOM(oom, said string) string {
	if oom == "" {
		return said
	}

	if said = strings.TrimSpace(said); said == "" {
		return oom
	}

	return oom + "\n\n" + said
}

const maxStderrBytes = 64 << 10

func stderr(dir string) string {
	f, err := os.Open(filepath.Join(dir, shim.StderrFile)) //nolint:gosec // the runner's own directory
	if err != nil {
		return ""
	}
	defer f.Close() //nolint:errcheck // read only

	if info, err := f.Stat(); err == nil && info.Size() > maxStderrBytes {
		if _, err := f.Seek(info.Size()-maxStderrBytes, io.SeekStart); err != nil {
			return ""
		}
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxStderrBytes))
	if err != nil {
		return ""
	}

	return string(raw)
}

// FirstLine is the first line of the first value that has one.
func FirstLine(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			line, _, _ := strings.Cut(v, "\n")

			return line
		}
	}

	return "the worker did not start"
}

// checkpoint is how far the journal was read and the turn's state after
// those lines, in one file renamed into place, so that a restart sees both or
// neither. The state is kept, not replayed from the journal: Orca records a
// session's provider id on its persisted record when it learns it, and
// Omnara keeps a process's phase and reports in its state store.
type checkpoint struct {
	Offset int64           `json:"offset"`
	Turn   json.RawMessage `json:"turn,omitempty"`
}

// readCheckpoint reads the offset file's checkpoint.
func readCheckpoint(dir string) (int64, []byte) {
	raw, err := os.ReadFile(filepath.Join(dir, offsetFile)) //nolint:gosec // the runner's own directory
	if err != nil {
		return 0, nil
	}

	var c checkpoint
	if json.Unmarshal(raw, &c) != nil {
		return 0, nil
	}

	return c.Offset, c.Turn
}

func writeCheckpoint(dir string, n int64, state []byte) {
	c := checkpoint{Offset: n}
	if json.Valid(state) {
		c.Turn = state
	}

	raw, err := json.Marshal(c)
	if err != nil {
		return
	}

	tmp := filepath.Join(dir, offsetFile+".tmp")
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(dir, offsetFile))
	}
}
