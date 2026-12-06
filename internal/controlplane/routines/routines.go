// Package routines runs the Routines of the Bots (issue #211): every minute
// it starts a run of each Routine whose time has come, and it follows the
// runs that still go until they end. The record is orchestration's; what a
// run does is here.
//
// A script Routine runs through a root-owned launcher that takes only a
// Bot's name and a Routine's id (deploy/coordinator/hypomnema-routine), as
// pi is started for a chat. A prompt Routine is a new chat with the prompt
// waiting in it: the coordinator's supervisor starts pi for it as for any
// chat, and this package reads the chat to know how the run ended. A prompt
// Routine with a script runs the script first, as a script Routine's, and
// the chat is made only when the script says to wake the Bot (issue #656).
//
// Each rule names the code it follows; the comparison is in
// docs/research/2026-11-12-work-on-a-schedule.md.
package routines

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

const (
	// TickEvery is how often the Routines that are due are looked for
	// (Hermes and OpenMausBot: 60 s).
	TickEvery = 60 * time.Second
	// OverdueAtOnce is how many Routines found overdue when the control
	// plane starts begin at once, and OverdueApart how long apart the rest
	// begin (OpenClaw, src/cron/service/timer-constants.ts L12-16).
	OverdueAtOnce = 5
	OverdueApart  = 5 * time.Second
	// stopGrace is how long a script has to end once it was told to, and how
	// long after its limit the control plane stops waiting for it: the
	// launcher ends the script at the limit itself.
	stopGrace = 30 * time.Second
	// timedOut is the exit code of coreutils' timeout, which the launcher
	// runs the script under.
	timedOut = 124
	// deliverTimeout bounds one delivery of a run's output outside Hypomnema.
	deliverTimeout = 2 * time.Minute
)

// Event environment variables passed to event-triggered script Routine runs (issue #1983).
const (
	EnvEventFile   = "HYPOMNEMA_EVENT_FILE"
	EnvEventSource = "HYPOMNEMA_EVENT_SOURCE"
	EnvEventKind   = "HYPOMNEMA_EVENT_KIND"
	EnvEventKey    = "HYPOMNEMA_EVENT_KEY"
)

type execEnvKey struct{}

func withExecEnv(ctx context.Context, env []string) context.Context {
	if len(env) == 0 {
		return ctx
	}

	return context.WithValue(ctx, execEnvKey{}, slices.Clone(env))
}

// ExecEnv returns extra environment variables (KEY=VALUE) attached to ctx for a script run, if any.
func ExecEnv(ctx context.Context) []string {
	env, _ := ctx.Value(execEnvKey{}).([]string)

	return slices.Clone(env)
}

// Store is what the runner keeps that spans the Routines and other records,
// chats and approvals (orchestration.Service).
type Store interface {
	ClaimDueRoutines(ctx context.Context, limit int) ([]routinestore.StartedRun, bool, error)
	FlushDueRoutineEvents(ctx context.Context) ([]routinestore.StartedRun, error)
	NextPendingRoutineEventFlush(ctx context.Context) (time.Time, bool, error)
	RunRoutineNow(ctx context.Context, id string) (routinestore.StartedRun, error)
	FinishRoutineRun(ctx context.Context, runID string, r routinestore.RunResult) (routinestore.Settled, error)
	RoutineRunAnswers(ctx context.Context, runID string) (orchestration.RunAnswers, error)
	WakeRoutineRun(ctx context.Context, runID, scriptOutput string) (routinestore.StartedRun, error)
	GetChat(ctx context.Context, id string) (orchestration.Chat, error)
	Undelivered(ctx context.Context, chatID string) ([]orchestration.ChatMessage, error)
	ListChatMessages(ctx context.Context, chatID string, after int64, limit int) ([]orchestration.ChatMessage, error)
	TellChat(ctx context.Context, chatID, text, routineID, runID string) error
	GetBot(ctx context.Context, id string) (orchestration.Bot, error)
	Subscribe(ctx context.Context) <-chan struct{}
}

// Routines is what the runner keeps of the Routines alone
// (orchestration.Service.Routines(), issue #404).
type Routines interface {
	BeginDelivery(ctx context.Context, runID string, approvedRevision int, deliver routinestore.Destinations,
		result routinestore.RunResult) error
	RecordDeliveries(ctx context.Context, runID string, ds []routinestore.Delivery) error
	LiveRunOfKey(ctx context.Context, routineID, key string) (string, error)
	GetRoutine(ctx context.Context, id string) (routinestore.Routine, error)
	DeleteRoutine(ctx context.Context, id string) (*routinestore.RoutineRun, error)
	UndoRoutine(ctx context.Context, id string) (routinestore.Routine, bool, *routinestore.RoutineRun, error)
	LiveRoutineRuns(ctx context.Context) ([]routinestore.StartedRun, error)
	PruneRoutineRuns(ctx context.Context) error
}

// Coordinator is the part of the supervisor of the Bots' pi a prompt run
// needs.
type Coordinator interface {
	Enabled() bool
	Working(chatID string) bool
	// Idle reports that the chat's pi runs and works on no turn: its last
	// turn ended, as against pi having exited.
	Idle(chatID string) bool
	Abort(ctx context.Context, chatID string) error
}

// Owner tells the owner something through the Lark Channels of a Bot,
// except a Channel through which he already reads the chat named.
type Owner interface {
	TellOwner(ctx context.Context, bot, chatID, title, text string)
}

// Deliverer sends a script run's output, and the file it names, to one of its Routine's destinations outside
// Hypomnema (issue #1890). An error that
// is a *serviceproxy.RefusedError, or any other, records the run not delivered; one that wraps messaging.ErrMaybeSent
// records it unknown.
type Deliverer interface {
	Deliver(ctx context.Context, routine routinestore.Routine, to routinestore.Destination, runID, text string,
		file *Attachment, approved Approved) error
}

// Exec runs a command until it ends, or until ctx ends, which stops it,
// with the run's token, when there is one, as the first line of its input.
// It returns what the command printed, its exit code, and an error when it
// could not be run at all.
type Exec func(ctx context.Context, argv []string, token string) (output string, exitCode int, err error)

// Tokens makes and ends the token of one script run (issue #260's token per
// pi, for a Routine's script: #211's comment of 2026-11-12). The launcher
// reads it as the first line of its input and gives it to the script in its
// box, so what the script asks the control plane is limited to its Bot.
type Tokens interface {
	// AddRoutineToken returns a new token's secret.
	AddRoutineToken(ctx context.Context, routineID string) (string, error)
	// RevokeBotToken stops it from working.
	RevokeBotToken(secret string)
}

// PreCheck runs a built-in Go pre-run check before a prompt Routine opens its chat (issue #1814).
// It returns what to put before the Routine's prompt, whether to wake the Bot, and any error.
type PreCheck interface {
	Run(ctx context.Context, run routinestore.StartedRun) (output string, wake bool, err error)
}

// Config is what a Runner is made of.
type Config struct {
	// Command runs a script Routine for the Bot's name and the Routine's id
	// appended to it, such as [sudo -n -u coordinator
	// /usr/local/bin/hypomnema-routine]. Empty: a script run fails, saying so.
	Command []string
	// PreChecks maps a Routine's BuiltinCheck key to its built-in Go pre-run check (issue #1814).
	PreChecks map[string]PreCheck
	// Coordinator answers chats; nil when none runs.
	Coordinator Coordinator
	// Tokens makes each script run's token; nil gives the launcher none, and
	// the launcher then runs no script.
	Tokens Tokens
	// Owner tells the owner of repeated failures; nil tells nobody there.
	Owner Owner
	// Deliver sends a script run's output to its Routine's destination outside Hypomnema; nil sends nothing, and a
	// run of a Routine that has a destination records that it was not delivered.
	Deliver Deliverer
	Logger  *slog.Logger
	// Now is the clock a prompt run's limit is read on; time.Now when nil.
	Now func() time.Time
	// Exec runs a script's command; the real one when nil. Tests set it.
	Exec Exec
	// After waits between the Routines found overdue at the start;
	// time.After when nil. Tests set it.
	After func(time.Duration) <-chan time.Time
}

// Runner starts and follows the runs of Routines.
type Runner struct {
	store    Store
	routines Routines
	cfg      Config

	mu sync.Mutex
	// scripts are the runs whose script is running now, by run id, each with
	// what stops it.
	scripts map[string]context.CancelFunc
	// started tracks script/builtin-check run IDs already launched by this Runner so Follow never starts one twice.
	started map[string]struct{}
	// attachments are the files the launchers of live runs gave, by run id (Attach), each taken when its run is
	// delivered or ends.
	attachments map[string]Attachment
	wg          sync.WaitGroup
}

// New returns a Runner; Run starts it.
func New(store Store, routines Routines, cfg Config) *Runner {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.Exec == nil {
		cfg.Exec = run
	}

	if cfg.After == nil {
		cfg.After = time.After
	}

	return &Runner{
		store: store, routines: routines, cfg: cfg, scripts: map[string]context.CancelFunc{},
		started: map[string]struct{}{}, attachments: map[string]Attachment{},
	}
}

// run is the real Exec. The launcher is not signaled: it runs as another
// user, whom the control plane's user cannot signal. It is given a pipe as
// its standard input, the token first on it, and ends its script when the
// pipe closes, as pi is stopped by closing its input.
func run(ctx context.Context, argv []string, token string) (string, int, error) {
	//nolint:gosec // The owner's configured command, with a Bot's name and a Routine's id the control plane made.
	// It is ended by closing its input, below, not by the context.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), argv[0], argv[1:]...)
	if extra := ExecEnv(ctx); len(extra) > 0 {
		cmd.Env = append(os.Environ(), extra...)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", 0, fmt.Errorf("opening the launcher's input: %w", err)
	}

	out := &ending{keep: 4 * routinestore.MaxRunOutput}
	cmd.Stdout, cmd.Stderr = out, out
	// The pipes are given up when something the script left behind still holds them.
	cmd.WaitDelay = stopGrace

	if err := cmd.Start(); err != nil {
		return "", 0, err
	}

	// A secret given on stdin, never on a command line: sudo passes no environment (coordinator/proc.go).
	if token != "" {
		if _, err := io.WriteString(stdin, token+"\n"); err != nil {
			_ = stdin.Close()
			_ = cmd.Wait()

			return out.String(), 0, fmt.Errorf("giving the launcher the run's token: %w", err)
		}
	}

	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	select {
	case err = <-done:
	case <-ctx.Done():
		_ = stdin.Close()

		select {
		case err = <-done:
		case <-time.After(stopGrace):
			return out.String(), 0, errors.New("the script did not stop when it was told to")
		}
	}

	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), exit.ExitCode(), nil
	}

	return out.String(), 0, err
}

// ending keeps the end of what is written to it: a script may print without
// bound, and only the end of its output is kept.
type ending struct {
	mu   sync.Mutex
	keep int
	buf  bytes.Buffer
}

func (e *ending) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.buf.Write(p)

	if over := e.buf.Len() - 2*e.keep; over > 0 {
		e.buf.Next(e.buf.Len() - e.keep)
	}

	return len(p), nil
}

func (e *ending) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return strings.ToValidUTF8(e.buf.String(), "")
}

// Run starts the runs that are due every TickEvery and follows the live
// ones after every commit, until ctx ends; then it waits for the scripts
// that still run to be given up.
func (r *Runner) Run(ctx context.Context) error {
	r.Interrupted(ctx)

	wake := r.store.Subscribe(ctx)
	tick := time.NewTicker(TickEvery)

	defer tick.Stop()
	defer r.wg.Wait()

	r.CatchUp(ctx)

	for {
		r.FlushEvents(ctx)
		r.Follow(ctx)

		var (
			flushC     <-chan time.Time
			flushTimer *time.Timer
		)

		if next, ok, err := r.store.NextPendingRoutineEventFlush(ctx); err != nil {
			r.failed(ctx, "reading the next pending routine event flush time", "", err)
		} else if ok {
			wait := max(next.Sub(r.cfg.Now()), time.Duration(0))
			flushTimer = time.NewTimer(wait)
			flushC = flushTimer.C
		}

		select {
		case <-ctx.Done():
			if flushTimer != nil {
				flushTimer.Stop()
			}

			return nil
		case <-tick.C:
			if flushTimer != nil {
				flushTimer.Stop()
			}

			r.Tick(ctx)
		case <-flushC:
		case <-wake:
			if flushTimer != nil {
				flushTimer.Stop()
			}
		}
	}
}

// FlushEvents starts any debounced event-triggered Routine runs whose quiet window or max wait has elapsed
// (issue #1983).
func (r *Runner) FlushEvents(ctx context.Context) {
	started, err := r.store.FlushDueRoutineEvents(ctx)
	if err != nil {
		r.failed(ctx, "flushing due routine events", "", err)

		return
	}

	for _, s := range started {
		r.begin(ctx, s)
	}
}

// Interrupted ends the runs that were live when the control plane last
// stopped: nothing runs them any more, and what they waited for is gone
// with the call that waited. Each is recorded as failed and is no failure
// of its Routine (OpenClaw, service/startup-run-repair.ts L43-55). Its time
// counts as missed: CatchUp, next, begins one catch-up run of the Routine
// within the start-up's spread, which is told what was cut; a catch-up cut
// in turn gets none (routinestore.SettleRunTx, issue #1170). A script that already reached the delivery
// step finished executing. Its delivery outcome is unknown, and there is no catch-up for that occurrence.
func (r *Runner) Interrupted(ctx context.Context) {
	live, err := r.routines.LiveRoutineRuns(ctx)
	if err != nil {
		r.failed(ctx, "reading the runs a restart interrupted", "", err)

		return
	}

	for _, l := range live {
		if len(l.Run.Deliveries) > 0 {
			// The script ended and its sends began: each that has no outcome may or may not have reached its chat.
			ds := slices.Clone(l.Run.Deliveries)
			for i := range ds {
				if ds[i].Delivery == "" {
					ds[i].Delivery = routinestore.DeliveryUnknown
					ds[i].Error = "the control plane restarted before the delivery outcome was recorded"
				}
			}

			r.finish(ctx, l.Run.ID, routinestore.RunResult{
				State: routinestore.RunSucceeded, ExitCode: l.Run.ExitCode, Output: l.Run.Output,
				Delivery: routinestore.DeliveryOfAll(ds), Deliveries: ds,
			})

			continue
		}

		r.finish(ctx, l.Run.ID, routinestore.RunResult{
			State: routinestore.RunFailed, Interrupted: true, ExitCode: l.Run.ExitCode, Output: l.Run.Output,
			Error: "the control plane restarted while it ran",
		})
	}
}

// CatchUp starts the Routines found overdue when the control plane starts:
// each once, at most OverdueAtOnce at once and the rest OverdueApart apart.
func (r *Runner) CatchUp(ctx context.Context) {
	for limit := OverdueAtOnce; ; limit = 1 {
		more, err := r.claim(ctx, limit)
		if err != nil || !more {
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-r.cfg.After(OverdueApart):
		}
	}
}

// Tick starts a run of every Routine whose time has come and removes the
// runs that are no longer kept.
func (r *Runner) Tick(ctx context.Context) {
	if _, err := r.claim(ctx, 0); err != nil {
		return
	}

	if err := r.routines.PruneRoutineRuns(ctx); err != nil {
		r.failed(ctx, "removing old runs", "", err)
	}
}

func (r *Runner) claim(ctx context.Context, limit int) (more bool, err error) {
	started, more, err := r.store.ClaimDueRoutines(ctx, limit)
	if err != nil {
		r.failed(ctx, "starting the routines that are due", "", err)

		return false, err
	}

	for _, s := range started {
		r.begin(ctx, s)
	}

	return more, nil
}

// RunNow starts a run by hand and returns it. While a run of the Routine is
// live it is a conflict that names that run.
func (r *Runner) RunNow(ctx context.Context, id string) (routinestore.RoutineRun, error) {
	started, err := r.store.RunRoutineNow(ctx, id)
	if err != nil {
		return routinestore.RoutineRun{}, err
	}

	r.begin(ctx, started)

	return started.Run, nil
}

// Remove removes a Routine and stops the run of it that is live (OpenClaw,
// service/ops-mutations.ts L427-456).
func (r *Runner) Remove(ctx context.Context, id string) error {
	live, err := r.routines.DeleteRoutine(ctx, id)
	if err != nil {
		return err
	}

	r.stop(ctx, live)

	return nil
}

// Undo undoes a Bot's last change of a Routine. A Routine the Bot made is
// removed, and its live run stopped.
func (r *Runner) Undo(ctx context.Context, id string) (routinestore.Routine, bool, error) {
	routine, removed, live, err := r.routines.UndoRoutine(ctx, id)
	if err != nil {
		return routinestore.Routine{}, false, err
	}

	r.stop(ctx, live)

	return routine, removed, nil
}

// stop ends a run whose Routine is gone: a script is told to end, pi's turn
// is aborted. The run's record went with the Routine.
func (r *Runner) stop(ctx context.Context, run *routinestore.RoutineRun) {
	if run == nil {
		return
	}

	r.mu.Lock()
	cancel := r.scripts[run.ID]
	r.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	if run.ChatID != "" && r.cfg.Coordinator != nil {
		if err := r.cfg.Coordinator.Abort(ctx, run.ChatID); err != nil {
			r.failed(ctx, "stopping a removed routine's run", run.ID, err)
		}
	}

	r.cfg.Logger.InfoContext(ctx, "a removed routine's run was stopped", slog.String("event", "routines.stopped"),
		slog.String("routine", run.RoutineID), slog.String("run", run.ID))
}

// begin does what a run that just started needs: a script is run, a prompt
// Routine's check too; a prompt alone waits in its chat for the supervisor,
// which the commit has woken.
func (r *Runner) begin(ctx context.Context, s routinestore.StartedRun) {
	r.cfg.Logger.InfoContext(ctx, "a routine's run started", slog.String("event", "routines.started"),
		slog.String("routine", s.Routine.ID), slog.String("bot", s.Routine.Bot), slog.String("run", s.Run.ID),
		slog.String("started_by", s.Run.StartedBy), slog.String("kind", string(s.Routine.Kind)))

	if s.Routine.Script == "" && s.Routine.BuiltinCheck == "" {
		return
	}

	limit := s.Routine.Timeout
	if s.Routine.Script != "" {
		limit += stopGrace
	}

	r.mu.Lock()
	if _, exists := r.started[s.Run.ID]; exists {
		r.mu.Unlock()

		return
	}

	// The run outlives the request that started it; it ends with the control plane, or when it is stopped.
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	r.started[s.Run.ID] = struct{}{}
	r.scripts[s.Run.ID] = cancel
	r.mu.Unlock()

	r.wg.Go(func() {
		defer func() {
			cancel()

			r.mu.Lock()
			delete(r.scripts, s.Run.ID)
			r.mu.Unlock()
		}()

		if s.Routine.BuiltinCheck != "" {
			r.runBuiltinCheck(runCtx, s)

			return
		}

		r.runScript(runCtx, s)
	})
}

// runBuiltinCheck runs a prompt Routine's built-in Go pre-run check (issue #1814) and wakes the Bot only when
// the check says so.
func (r *Runner) runBuiltinCheck(ctx context.Context, s routinestore.StartedRun) {
	record := context.WithoutCancel(ctx)
	name := s.Run.BuiltinCheck
	if name == "" {
		name = s.Routine.BuiltinCheck
	}

	check := r.cfg.PreChecks[name]
	if check == nil {
		r.finish(record, s.Run.ID, routinestore.RunResult{
			State: routinestore.RunFailed,
			Error: fmt.Sprintf("this control plane has no built-in check %q", name),
		})

		return
	}

	output, wake, err := check.Run(ctx, s)
	if err != nil {
		passing := errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) ||
			passes(err.Error())
		errMsg := err.Error()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			errMsg = fmt.Sprintf("the built-in check was stopped at its limit of %s", s.Routine.Timeout)
		}

		r.finish(record, s.Run.ID, routinestore.RunResult{
			State: routinestore.RunFailed, Output: output, Error: errMsg, Passing: passing,
		})

		return
	}

	if s.Run.Prompt != "" && wake {
		r.wake(record, s, output)

		return
	}

	r.finish(record, s.Run.ID, routinestore.RunResult{State: routinestore.RunSucceeded, Output: output})
}

// runScript runs a run's script once, from its first line to its end. A
// request of the script that needs the owner waits inside the script, in the
// call that made it (the service proxy holds it): the script is never
// started again for an answer. A prompt Routine's script then says whether
// its Bot is woken (wakes).
func (r *Runner) runScript(ctx context.Context, s routinestore.StartedRun) {
	// What ends the run is recorded whatever stopped the script.
	record := context.WithoutCancel(ctx)

	if len(r.cfg.Command) == 0 {
		r.finish(record, s.Run.ID, routinestore.RunResult{
			State: routinestore.RunFailed,
			Error: "this control plane runs no scripts (HYPOMNEMA_ROUTINE_COMMAND is not set)",
		})

		return
	}

	// The run's own token, which ends with the run.
	var token string

	if r.cfg.Tokens != nil {
		var err error

		token, err = r.cfg.Tokens.AddRoutineToken(record, s.Routine.ID)
		if err != nil {
			r.finish(record, s.Run.ID, routinestore.RunResult{
				State: routinestore.RunFailed, Error: "making the run's token failed: " + err.Error(),
			})

			return
		}

		defer r.cfg.Tokens.RevokeBotToken(token)
	}

	execCtx := ctx
	removeEventFile := func() {}

	if s.Run.StartedBy == routinestore.StartedByEvent && s.Run.Event != nil {
		eventFile, err := writeEventPayloadFile(s.Run.Event)
		if err != nil {
			r.finish(record, s.Run.ID, routinestore.RunResult{
				State: routinestore.RunFailed, Error: "writing the event payload failed: " + err.Error(),
			})

			return
		}

		// Removed as soon as the script is done, before the run's final state is recorded, so a run seen as ended
		// has no payload file left; the defer covers a panic on the way.
		removeEventFile = func() { _ = os.Remove(eventFile) }
		defer removeEventFile()

		execCtx = withExecEnv(ctx, []string{
			EnvEventFile + "=" + eventFile,
			EnvEventSource + "=" + s.Run.Event.Source,
			EnvEventKind + "=" + s.Run.Event.Kind,
			EnvEventKey + "=" + s.Run.Event.Key,
		})
	}

	argv := append(append([]string{}, r.cfg.Command...), s.Routine.Bot, s.Routine.ID)
	output, code, err := r.cfg.Exec(execCtx, argv, token)
	removeEventFile()
	// The launcher gives the file the script left before it ends (Attach).
	upload := r.takeAttachment(s.Run.ID)

	result := routinestore.RunResult{State: routinestore.RunSucceeded, ExitCode: &code, Output: output}

	// How a script's failure is read is OpenClaw's (src/cron/script-failure.ts L7-15): a script that ran out of
	// time, and one that could not be run at all, may pass by themselves; any other exit is the script's own.
	switch {
	case err != nil:
		result = routinestore.RunResult{
			State: routinestore.RunFailed, Output: output, Passing: true,
			Error: "the script could not be run: " + err.Error(),
		}
	case code == timedOut:
		result.State, result.Passing = routinestore.RunFailed, true
		result.Error = fmt.Sprintf("the script was stopped at its limit of %s", s.Routine.Timeout)
	case code != 0:
		result.State = routinestore.RunFailed
		result.Error = fmt.Sprintf("the script exited with code %d", code)
	}

	result = r.answered(record, s.Run.ID, result)

	if s.Run.Prompt != "" && result.State == routinestore.RunSucceeded && wakes(output) {
		r.wake(record, s, output)

		return
	}

	// A check that woke nobody ends here, succeeded, with what it printed kept on the run and told nowhere (finish).
	r.finish(record, s.Run.ID, r.deliver(record, s, result, upload))
}

// deliver sends what a script Routine's run printed to each of the Routine's destinations outside Hypomnema, when it
// has any, and records how that went on the result, for each destination and as a whole (issue #1890, after
// OpenClaw's announce of a script job's output, docs/automation/cron-jobs/delivery.md, and Hermes's several targets,
// cron/scheduler_delivery.py, each sent to and reported on its own). Only a script Routine's succeeded run is
// delivered: a prompt Routine's words are a model's, and its check prints for its Bot. The destinations are the
// Routine's as they are now; the owner's approval of them holds for the Routine as he set it and for exactly that
// list, so a run of a script changed since, or of a Routine changed since, delivers nowhere and says why for each.
// An output with nothing in it sends nothing; a file the output names (MEDIA:<path>) goes with the text; a send the
// service proxy refuses, the owner's never among them, is not delivered; one whose answer was lost is unknown. One
// destination that fails does not stop the others.
func (r *Runner) deliver(ctx context.Context, s routinestore.StartedRun, result routinestore.RunResult,
	upload *Attachment,
) routinestore.RunResult {
	if result.State != routinestore.RunSucceeded || s.Run.Prompt != "" {
		return result
	}

	now, err := r.routines.GetRoutine(ctx, s.Routine.ID)
	if err != nil || now.Deliver.None() {
		// A Routine removed meanwhile: its run ends into nothing (finish).
		return result
	}

	said, paths := splitMedia(result.Output)
	text, refusal := routinestore.DeliverableText(said)
	file, fileRefused := attached(paths, upload)

	result.Deliveries = make([]routinestore.Delivery, len(now.Deliver))
	for i, to := range now.Deliver {
		result.Deliveries[i].To = to.String()
	}

	switch {
	case !now.DeliverApproved || now.Kind != routinestore.RoutineScript || now.Script != s.Run.Script ||
		now.ScriptText != s.Run.ScriptText:
		refusal = fmt.Sprintf("the routine changed since the owner set where it delivers; he approves it again with "+
			"`hypomnema routines set %s --bot %s --deliver %s`, or stops it with --deliver none", now.Name, now.Bot,
			now.Deliver)
	case refusal != "":
	case fileRefused != "":
		refusal = fileRefused
	case text == "" && file == nil:
		return settleAll(result, routinestore.DeliveryEmpty, "")
	case r.cfg.Deliver == nil:
		refusal = "this control plane delivers nothing outside Hypomnema"
	}

	if refusal != "" {
		return settleAll(result, routinestore.DeliveryNotDelivered, refusal)
	}

	if err := r.routines.BeginDelivery(ctx, s.Run.ID, now.Revision, now.Deliver, result); err != nil {
		return settleAll(result, routinestore.DeliveryNotDelivered, err.Error())
	}

	// The list the run claimed is checked again right before each send (Messaging.Deliver): a list the owner changed
	// or cleared, or a Routine changed, while the run delivers stops each send not yet started (issue #1890).
	approved := func(ctx context.Context) error {
		then, err := r.routines.GetRoutine(ctx, now.ID)
		if err != nil {
			return err
		}

		if then.Revision != now.Revision || !then.DeliverApproved || then.Deliver.String() != now.Deliver.String() {
			return fmt.Errorf("%w: the destinations the owner approved changed while the run delivered; not sent",
				orchestration.ErrConflict)
		}

		return nil
	}

	for i, to := range now.Deliver {
		d := &result.Deliveries[i]

		if why := fileRefusal(to, file); why != "" {
			d.Delivery, d.Error = routinestore.DeliveryNotDelivered, why
		} else {
			sending, cancel := context.WithTimeout(ctx, deliverTimeout)
			d.Delivery, d.Error = deliveryOf(r.cfg.Deliver.Deliver(sending, now, to, s.Run.ID, text, file, approved))
			cancel()
		}

		r.cfg.Logger.InfoContext(ctx, "a routine's delivery ended", slog.String("event", "routines.delivery_ended"),
			slog.String("routine", now.ID), slog.String("run", s.Run.ID), slog.String("to", d.To),
			slog.String("delivery", d.Delivery), slog.String("error", d.Error))

		if err := r.routines.RecordDeliveries(ctx, s.Run.ID, result.Deliveries); err != nil {
			r.failed(ctx, "recording a routine's delivery", s.Run.ID, err)
		}
	}

	result.Delivery = routinestore.DeliveryOfAll(result.Deliveries)

	return result
}

// Attach keeps the file the launcher of a Routine's live run found in the run's output directory once its script
// ended, or why it gave none (issue #1890, row 8), for the run's delivery; key is the run's, which the launcher was
// given. A run takes one: a second is refused.
func (r *Runner) Attach(ctx context.Context, routineID, key string, a Attachment) error {
	runID, err := r.routines.LiveRunOfKey(ctx, routineID, key)
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.attachments[runID]; ok {
		return fmt.Errorf("%w: run %s was given its file already; a run delivers one", orchestration.ErrConflict, runID)
	}

	r.attachments[runID] = a

	return nil
}

// takeAttachment is the file a run's launcher gave, nil when it gave none, which is no longer kept.
func (r *Runner) takeAttachment(runID string) *Attachment {
	r.mu.Lock()
	defer r.mu.Unlock()

	a, ok := r.attachments[runID]
	if !ok {
		return nil
	}

	delete(r.attachments, runID)

	return &a
}

// settleAll gives every destination of a run the same outcome.
func settleAll(result routinestore.RunResult, delivery, why string) routinestore.RunResult {
	for i := range result.Deliveries {
		result.Deliveries[i].Delivery, result.Deliveries[i].Error = delivery, why
	}

	result.Delivery = routinestore.DeliveryOfAll(result.Deliveries)

	return result
}

// deliveryOf reads how a send ended.
func deliveryOf(err error) (delivery, failure string) {
	// A refusal of the service proxy (*serviceproxy.RefusedError) reads as its message, as any other error.
	switch {
	case err == nil:
		return routinestore.DeliveryDelivered, ""
	case errors.Is(err, messaging.ErrMaybeSent):
		return routinestore.DeliveryUnknown, err.Error()
	}

	return routinestore.DeliveryNotDelivered, err.Error()
}

// wakes reads whether a prompt Routine's script, which succeeded, wakes its
// Bot: not when it printed nothing, nor when its last line that is not empty
// is {"wakeAgent": false}; anything else wakes it (Hermes,
// cron/scheduler_prompt.py L21-35 _parse_wake_gate, L342-343).
func wakes(output string) bool {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])

	if last == "" {
		return false
	}

	var gate map[string]any
	if json.Unmarshal([]byte(last), &gate) != nil {
		return true
	}

	wake, said := gate["wakeAgent"]

	return !said || wake != false
}

// wake opens the run's chat with the prompt and what the script printed:
// from there the run is a prompt run, which Follow follows.
func (r *Runner) wake(ctx context.Context, s routinestore.StartedRun, output string) {
	woken, err := r.store.WakeRoutineRun(ctx, s.Run.ID, output)

	switch {
	case errors.Is(err, orchestration.ErrNotFound) || errors.Is(err, orchestration.ErrConflict):
		// The Routine was removed, or the run ended, meanwhile.
		return
	case err != nil:
		r.finish(ctx, s.Run.ID, routinestore.RunResult{
			State: routinestore.RunFailed, Output: output, Error: "waking the bot failed: " + err.Error(),
		})

		return
	}

	r.cfg.Logger.InfoContext(ctx, "a routine's script woke its bot", slog.String("event", "routines.woke"),
		slog.String("routine", s.Routine.ID), slog.String("run", s.Run.ID), slog.String("chat", woken.Run.ChatID))
}

// answered changes how a run ended by what the owner said to what it asked:
// his no ends the run canceled, which is no failure; a request nobody
// answered in time fails it.
func (r *Runner) answered(ctx context.Context, runID string, result routinestore.RunResult) routinestore.RunResult {
	answers, err := r.store.RoutineRunAnswers(ctx, runID)
	if err != nil {
		r.failed(ctx, "reading what the owner answered a run", runID, err)

		return result
	}

	switch {
	case answers.Rejected != nil:
		result.State, result.Passing = routinestore.RunStopped, false
		result.Error = fmt.Sprintf("the owner rejected %q", answers.Rejected.Title)
	case answers.Expired != nil:
		result.State, result.Passing = routinestore.RunFailed, false
		result.Error = fmt.Sprintf("nobody answered the approval of %q in time", answers.Expired.Title)
	}

	return result
}

// Follow looks at every live prompt run and ends those whose Bot has
// answered and stopped working, and starts any live event-triggered script or
// built-in check run that was created directly by TriggerRoutineEvent.
func (r *Runner) Follow(ctx context.Context) {
	live, err := r.routines.LiveRoutineRuns(ctx)
	if err != nil {
		r.failed(ctx, "reading the live runs", "", err)

		return
	}

	liveIDs := make(map[string]struct{}, len(live))
	for _, l := range live {
		liveIDs[l.Run.ID] = struct{}{}
	}

	r.mu.Lock()
	for id := range r.started {
		if _, alive := liveIDs[id]; !alive {
			if _, running := r.scripts[id]; !running {
				delete(r.started, id)
			}
		}
	}
	r.mu.Unlock()

	for _, l := range live {
		if (l.Run.Script != "" || l.Run.BuiltinCheck != "") && l.Run.ChatID == "" && len(l.Run.Deliveries) == 0 {
			r.mu.Lock()
			_, already := r.started[l.Run.ID]
			r.mu.Unlock()

			if !already {
				r.begin(ctx, l)
			}

			continue
		}

		// What the run is, is its own snapshot (routinestore.RoutineRun.Prompt), not the Routine as it is now: a run
		// a check woke stays a prompt run when its Routine becomes a script alone meanwhile, and ends as one (issue
		// #1071).
		if l.Run.Prompt == "" || l.Run.ChatID == "" {
			continue
		}

		if err := r.followPrompt(ctx, l); err != nil && ctx.Err() == nil {
			r.failed(ctx, "following a run", l.Run.ID, err)
		}
	}
}

func writeEventPayloadFile(ev *routinestore.IncomingEvent) (string, error) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return "", fmt.Errorf("marshaling event payload: %w", err)
	}

	f, err := os.CreateTemp("", "hypomnema-event-*.json")
	if err != nil {
		return "", fmt.Errorf("creating event payload file: %w", err)
	}

	path := f.Name()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(path)

		return "", fmt.Errorf("writing event payload file: %w", err)
	}

	if err := f.Close(); err != nil {
		_ = os.Remove(path)

		return "", fmt.Errorf("closing event payload file: %w", err)
	}

	return path, nil
}

func (r *Runner) followPrompt(ctx context.Context, l routinestore.StartedRun) error {
	chat := l.Run.ChatID

	if r.cfg.Coordinator == nil || !r.cfg.Coordinator.Enabled() {
		r.finish(ctx, l.Run.ID, routinestore.RunResult{
			State: routinestore.RunFailed, Error: "nothing answers chats on this control plane (" +
				coordinator.ErrDisabled.Error() + ")",
		})

		return nil
	}

	waiting, err := r.store.Undelivered(ctx, chat)
	if err != nil {
		return err
	}

	// The limit is wall time from the run's start, the time it waits for the owner included (OpenClaw,
	// src/cron/service/timeout-policy.ts L18-31, resolveCronJobTimeoutMs); from its chat's opening when a
	// script woke the Bot, whose own limit was the script's.
	since := l.Run.StartedAt

	if l.Run.Script != "" || l.Run.BuiltinCheck != "" {
		c, err := r.store.GetChat(ctx, chat)
		if err != nil {
			return err
		}

		since = c.CreatedAt
	}

	limit := routinestore.PromptTimeout
	overdue := r.cfg.Now().Sub(since) > limit
	late := routinestore.RunResult{State: routinestore.RunFailed, Passing: true}

	if len(waiting) > 0 || r.cfg.Coordinator.Working(chat) {
		if !overdue {
			return nil
		}

		err = r.cfg.Coordinator.Abort(ctx, chat)
		late.Error = fmt.Sprintf("stopped after %s", limit)
		r.finish(ctx, l.Run.ID, late)

		return err
	}

	answer, failure, err := r.lastWord(ctx, chat)
	if err != nil {
		return err
	}

	switch {
	case failure != "":
		r.finish(ctx, l.Run.ID, r.answered(ctx, l.Run.ID, routinestore.RunResult{
			State: routinestore.RunFailed, Output: answer, Error: failure, Passing: passes(failure),
		}))
	case answer != "" || r.cfg.Coordinator.Idle(chat):
		// pi that runs and works on nothing ended its turn, with words or without: a turn that did its work with
		// tools and said nothing succeeded with an empty answer, which is told nowhere (issue #656; OpenClaw,
		// src/cron/isolated-agent/run-finalize.ts L391-398; OpenMausBot, server/routines.ts L1255-1272).
		r.finish(ctx, l.Run.ID, r.answered(ctx, l.Run.ID, routinestore.RunResult{
			State: routinestore.RunSucceeded, Output: answer,
		}))
	case overdue:
		// The Bot was given the prompt and said nothing, and its pi is gone: it did not start, or exited during
		// its turn.
		late.Error = fmt.Sprintf("the bot gave no answer in %s", limit)
		r.finish(ctx, l.Run.ID, late)
	}

	return nil
}

// lastWord reads how a chat's last turn ended: the Bot's last answer, and
// the failure of its model's call when that came after it.
func (r *Runner) lastWord(ctx context.Context, chatID string) (answer, failure string, err error) {
	after := int64(0)

	for {
		msgs, err := r.store.ListChatMessages(ctx, chatID, after, orchestration.ChatPageMax)
		if err != nil {
			return "", "", err
		}

		for _, m := range msgs {
			switch {
			case m.Role == orchestration.ChatCoordinator && strings.TrimSpace(m.Text) != "":
				answer, failure = m.Text, ""
			case m.Kind == orchestration.ChatFailed:
				failure = m.Text
			}

			after = m.Seq
		}

		if len(msgs) < orchestration.ChatPageMax {
			return answer, failure, nil
		}
	}
}

// finish ends a run and tells whoever its end concerns.
func (r *Runner) finish(ctx context.Context, runID string, result routinestore.RunResult) {
	// A file given for a run that was not delivered is not kept past its end.
	r.takeAttachment(runID)

	settled, err := r.store.FinishRoutineRun(ctx, runID, result)
	if err != nil {
		// A run of a Routine that was removed meanwhile ends into nothing.
		if !errors.Is(err, orchestration.ErrNotFound) && !errors.Is(err, orchestration.ErrConflict) {
			r.failed(ctx, "ending a run", runID, err)
		}

		return
	}

	routine, run := settled.Routine, settled.Run
	if settled.ReadRun {
		return
	}

	r.cfg.Logger.InfoContext(ctx, "a routine's run ended", slog.String("event", "routines.ended"),
		slog.String("routine", routine.ID), slog.String("bot", routine.Bot), slog.String("run", run.ID),
		slog.String("state", string(run.State)), slog.String("error", run.Error),
		slog.Int("failures", routine.Failures), slog.Bool("paused", settled.Paused))

	// A run's answer, or what a script printed, goes to the chat the Routine was made in unless the owner chose
	// none (OpenClaw, src/cron/delivery-defaults.ts L155-189: agent, command and script jobs announce by default).
	// A prompt run that has no chat is one whose check woke nobody: it is told nowhere (issue #656; Hermes,
	// cron/scheduler.py L2279-2290, a silent success). Which it is, is the run's own snapshot: a Routine changed
	// meanwhile does not tell what a check, which may have read only, printed (issue #1071).
	// An output delivered outside goes only there (OpenClaw, docs/automation/cron-jobs/delivery.md L44: delivery to a
	// different chat writes the result only in the destination); one that was not, or may not have been, is told to
	// the owner in the chat with why, whether or not the Routine announces (issue #1890).
	quiet := run.Prompt != "" && run.ChatID == ""
	out := strings.TrimSpace(run.Output)

	switch {
	case run.Delivery == routinestore.DeliveryNotDelivered:
		r.tellOwner(ctx, routine, "A routine's output was not delivered", fmt.Sprintf("Routine %q ran (%s), but what "+
			"it printed was not delivered to each of its destinations:\n%s\n\n%s", routine.Name, run.ID,
			deliveryLines(run.Deliveries), out), run.ID)
	case run.Delivery == routinestore.DeliveryUnknown:
		r.tellOwner(ctx, routine, "A routine's delivery is unknown", fmt.Sprintf("Routine %q ran (%s); whether what "+
			"it printed reached each of its destinations is unknown:\n%s\nLook in that chat before sending it "+
			"again.\n\n%s", routine.Name, run.ID, deliveryLines(run.Deliveries), out), run.ID)
	case len(run.Deliveries) > 0:
	case run.State == routinestore.RunSucceeded && routine.Announce && out != "" && !quiet:
		r.tell(ctx, routine.ChatID, fmt.Sprintf("Routine %q ran (%s):\n\n%s", routine.Name, run.ID, out),
			routine.ID, run.ID)
	}

	switch {
	case settled.Paused:
		// Always told, with the reason and how to switch it on again (OpenClaw, service/auto-disable.ts L20-49).
		r.alert(ctx, routine, "A routine was paused", fmt.Sprintf("Routine %q of %s was %s\n\nFix what fails, then "+
			"switch it on again with `hypomnema routines resume %s`.", routine.Name, r.botName(ctx, routine.Bot),
			routine.PausedReason, routine.ID))
	case settled.Alert:
		r.alert(ctx, routine, "A routine keeps failing", fmt.Sprintf("Routine %q of %s failed %d times in a row. "+
			"The last: %s\n\nRead it with `hypomnema routines show %s`.", routine.Name, r.botName(ctx, routine.Bot),
			routine.Failures, cmp.Or(run.Error, routinestore.DeliveryFailure(run.Deliveries)), routine.ID))
	}
}

// deliveryLines says how a run went to each destination, one line each.
func deliveryLines(ds []routinestore.Delivery) string {
	lines := make([]string, len(ds))

	for i, d := range ds {
		lines[i] = "- " + d.To + ": " + strings.ReplaceAll(d.Delivery, "_", " ")
		if d.Error != "" {
			lines[i] += ": " + d.Error
		}
	}

	return strings.Join(lines, "\n")
}

// botName is what the owner is told a Bot is called: its name, read when told since it may change (issue #466),
// or its id when it cannot be read.
func (r *Runner) botName(ctx context.Context, id string) string {
	b, err := r.store.GetBot(ctx, id)
	if err != nil {
		return id
	}

	return b.Name
}

// alert tells the owner in the chat the Routine was made in and through the
// Bot's Lark Channels.
func (r *Runner) alert(ctx context.Context, routine routinestore.Routine, title, text string) {
	r.tell(ctx, routine.ChatID, text, "", "")

	if r.cfg.Owner != nil {
		r.cfg.Owner.TellOwner(ctx, routine.Bot, routine.ChatID, title, text)
	}
}

// tellOwner tells the owner of a run in the chat the Routine was made in, or through the Bot's Lark Channels when it
// has none.
func (r *Runner) tellOwner(ctx context.Context, routine routinestore.Routine, title, text, runID string) {
	if routine.ChatID == "" {
		if r.cfg.Owner != nil {
			r.cfg.Owner.TellOwner(ctx, routine.Bot, "", title, text)
		}

		return
	}

	r.tell(ctx, routine.ChatID, text, routine.ID, runID)
}

func (r *Runner) tell(ctx context.Context, chatID, text, routineID, runID string) {
	if chatID == "" {
		return
	}

	if err := r.store.TellChat(ctx, chatID, text, routineID, runID); err != nil {
		r.failed(ctx, "telling a chat of a run", chatID, err)
	}
}

func (r *Runner) failed(ctx context.Context, doing, id string, err error) {
	if ctx.Err() != nil {
		return
	}

	r.cfg.Logger.ErrorContext(ctx, doing+" failed", slog.String("event", "routines.failed"), slog.String("id", id),
		slog.Any("error", err))
}
