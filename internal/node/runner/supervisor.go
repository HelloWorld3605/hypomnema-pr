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
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/daemon"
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

// SendOnce writes line to the worker's input at most once per key for the lifetime of its shim (issue #2137).
func (w *Worker) SendOnce(ctx context.Context, key string, line []byte) error {
	return shim.SendOnce(ctx, w.socketDir, key, line)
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
