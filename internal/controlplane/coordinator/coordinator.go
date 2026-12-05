// Package coordinator runs pi, the coordinator on the server (issue #41,
// PR 3): one `pi --mode rpc` per chat, started when the chat has something
// for pi and stopped after it has been idle a while; restarted with the same
// session id, so pi keeps its memory in its own session file while the
// control plane keeps the record (orchestration's chats).
//
// The RPC protocol is pi's (pi docs/rpc.md, rpc-commands.md, json.md): JSONL
// split on LF only, a `response` per command matched by id, a turn over at
// `agent_settled`, `message_end` authoritative. As Omnigent's pi executor,
// pi's own retries are off (spike A, OpenClaw) and it is restarted when it
// exits.
package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
)

// Defaults.
const (
	// DefaultIdleAfter is how long pi may sit idle before it is stopped.
	DefaultIdleAfter = 30 * time.Minute
	// tick is the fallback pass when no commit signals.
	tick = 5 * time.Second
	// commandTimeout bounds the wait for a response to one command.
	commandTimeout = 30 * time.Second
	// stopTimeout is how long pi has to exit after its stdin closes.
	stopTimeout = 30 * time.Second
	// maxDeliveries is how many chats a pass delivers to at once (issue #1520), each chat one delivery at a time, as
	// OpenClaw's session lane runs 1 (src/process/command-queue.state.ts). 4, below OpenClaw's floor of 8 for its
	// shared main lane (src/config/agent-limits.ts MIN_AGENT_MAX_CONCURRENT), by the owner's decision on PR #1541
	// (2026-11-30): zm often has little CPU left, and set_auto_retry's 30 s cover the launcher's commands too, so
	// fewer launchers and pis start at once. It bounds the starts in progress, not the pis that run.
	maxDeliveries = 4
)

// Config says how to start pi for a chat.
type Config struct {
	// Mask hides the vault's values agents read in the live frames of a chat (issue #1785); the kept messages are
	// masked where they are kept. nil hides none.
	Mask *secretmask.Masker
	// Command starts pi in RPC mode for the chat id appended to it, such as
	// [sudo -n -u coordinator /usr/local/bin/hypomnema-pi]. Empty disables
	// the coordinator: chats keep their messages and nothing answers.
	Command []string
	// IdleAfter stops an idle pi; DefaultIdleAfter when zero.
	IdleAfter time.Duration
	// Keys makes the model gateway's key of a chat's pi; nil when pi reaches
	// its model another way.
	Keys Keys
	// Tokens makes the token each pi calls the control plane with (issue
	// #260); nil when pi is given none, as in tests that play pi.
	Tokens Tokens
	// Background runs a Bot's background commands as systemd user units (issue #1084), with the launcher's
	// arguments appended, such as [sudo -n -u coordinator /usr/local/bin/hypomnema-background]. Empty: a
	// background command is refused, saying so.
	Background []string
	// Updating says an update of the control plane runs (issue #716,
	// selfupdate.Updating): no pi is started and an idle pi is given no new
	// turn until it ends; a turn that runs goes on, steers included. Nil: none.
	Updating func() bool
	Logger   *slog.Logger
}

// Tokens makes and ends the token of one pi process (issue #260): bound to
// the chat and the Bot it runs as, so what pi asks the control plane is
// limited to them, whatever its environment says. The launcher reads it as
// the first line of its stdin, before pi's commands: a secret given on
// stdin, never on a command line (`gh auth login --with-token`, `docker
// login --password-stdin`), since sudo, which runs the launcher, passes no
// environment.
type Tokens interface {
	// AddBotToken returns a new token's secret.
	AddBotToken(ctx context.Context, chatID, bot string) (string, error)
	// RevokeBotToken stops it from working.
	RevokeBotToken(secret string)
}

// Keys makes and ends the key a chat's pi calls the model gateway with
// (issue #204), as a Dispatch's worker has one of its own. Omnigent gives
// its pi no credential either: pi asks the process that started it.
type Keys interface {
	// AddChatKey returns a new key's id and its secret, good for the model, or
	// for every model when it is empty.
	AddChatKey(ctx context.Context, chatID, model string) (id, secret string, err error)
	// RevokeKey stops a key from working.
	RevokeKey(ctx context.Context, id string) error
}

// Supervisor starts, feeds and stops pi processes, one per chat.
type Supervisor struct {
	svc *orchestration.Service
	cfg Config

	mu    sync.Mutex
	procs map[string]*proc
	// starting are the starts in progress, by chat (issue #1520): a chat is claimed here under mu, its pi is started
	// outside it, and installed in procs under mu again (procFor).
	starting map[string]*pendingStart
	// gen is bumped when an update begins and when every pi is stopped: a start claimed before is not installed.
	gen uint64
	// delivering are the chats whose delivery runs or waits for a slot, and missed those a pass skipped meanwhile
	// (pass); slots holds a place for each delivery that runs, at most maxDeliveries.
	delivering map[string]bool
	missed     map[string]bool
	slots      chan struct{}
	deliveries sync.WaitGroup
	watchers   map[string]map[watcher]struct{}
	// recalls are the recalls of the turns pi has not read yet, by chat (recall.go).
	recalls map[string]turnRecall
	// idleCompactTried holds the last_turn_at timestamp for which idle compaction was already attempted, by chat
	// (idlecompact.go, issue #1928), so a failed compaction and failed delivery never retry-loop on the same turn.
	idleCompactTried map[string]int64
	kick             chan struct{}
	// stopping says the control plane stops every pi: a turn cut now keeps its mark (cutturns.go).
	stopping atomic.Bool
	// running is Run's context, which ends when the control plane stops (SIGTERM): a pi started for a request, such
	// as a compaction, reads with a context of its own, which does not (cutturns.go exitedMidTurn).
	running atomic.Pointer[context.Context]
	// bg runs the Bots' background commands (background.go).
	bg background
	// promptWait overrides commandTimeout for prompt commands in tests when positive.
	promptWait time.Duration
}

// New returns a Supervisor; Run starts it.
func New(svc *orchestration.Service, cfg Config) *Supervisor {
	if cfg.IdleAfter <= 0 {
		cfg.IdleAfter = DefaultIdleAfter
	}

	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	s := &Supervisor{
		svc: svc, cfg: cfg, procs: map[string]*proc{}, starting: map[string]*pendingStart{},
		watchers: map[string]map[watcher]struct{}{}, recalls: map[string]turnRecall{},
		idleCompactTried: map[string]int64{}, kick: make(chan struct{}, 1),
		delivering: map[string]bool{}, missed: map[string]bool{}, slots: make(chan struct{}, maxDeliveries),
	}
	if len(cfg.Background) > 0 {
		s.bg.run = backgroundLauncher(cfg.Background)
	}

	return s
}

// updating says an update runs, during which no pi starts and no new turn begins.
func (s *Supervisor) updating() bool { return s.cfg.Updating != nil && s.cfg.Updating() }

// BeginUpdate runs mark, which names the update in its marker (selfupdate), under the lock a pi start is claimed and
// installed under (issue #716, #1520): a start claimed after it is refused, and one in progress, which may already
// have its key and token, is stopped at its install before it is given anything, and both end (procFor). The
// update does not wait for a start, as it did until #1520: a start runs outside the lock. Once the update has begun,
// every running turn is cut, before the update waits for the turns (issue #1162, cutturns.go).
func (s *Supervisor) BeginUpdate(mark func() error) error {
	s.mu.Lock()
	err := mark()
	if err == nil {
		s.gen++
	}
	s.mu.Unlock()

	if err != nil {
		return err
	}

	s.cutTurns(context.Background())

	return nil
}

// errUpdating refuses to start pi while the control plane is updated.
var errUpdating = fmt.Errorf("%w: the control plane is being updated; pi starts again after it",
	orchestration.ErrConflict)

// Enabled reports whether a command to start pi is configured.
func (s *Supervisor) Enabled() bool { return len(s.cfg.Command) > 0 }

// Working reports whether pi is working on a turn of the chat.
func (s *Supervisor) Working(chatID string) bool {
	s.mu.Lock()
	p := s.procs[chatID]
	s.mu.Unlock()

	return p != nil && p.isWorking()
}

// WorkingChats lists the chats whose pi works on a turn or starts, sorted, for `hypomnema update` to wait for (issue
// #716): a start in progress ends at its install once the update has begun (procFor).
func (s *Supervisor) WorkingChats() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []string

	for id, p := range s.procs {
		if p.isWorking() {
			out = append(out, id)
		}
	}

	for id := range s.starting {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}

	slices.Sort(out)

	return out
}

// Idle reports that the chat's pi runs and works on no turn: its last turn
// ended with agent_settled, as against pi having exited, whose proc is
// exited until it is reaped and then gone (issue #656).
func (s *Supervisor) Idle(chatID string) bool {
	s.mu.Lock()
	p := s.procs[chatID]
	s.mu.Unlock()

	return p != nil && !p.exited() && !p.isWorking() && !p.isCompacting()
}

// Stop ends the chat's pi, if one runs, and waits for it to exit (issue #484): the chat was deleted, and its files
// go next, as t3code detaches a deleted thread's provider session before its files are cleaned up. pi's gateway key
// and token end as it exits. A pi that works is asked to stop by its stdin closing, and killed after stopTimeout. A pi
// that starts is stopped at its install, before it is given anything, and Stop waits for that too (issue #1520).
func (s *Supervisor) Stop(chatID string) {
	s.mu.Lock()
	p := s.procs[chatID]
	delete(s.procs, chatID)
	delete(s.idleCompactTried, chatID)

	pending := s.starting[chatID]
	if pending != nil {
		pending.stopped = true
	}
	s.mu.Unlock()

	if p != nil {
		p.stop()
	}

	if pending != nil {
		<-pending.done
	}
}

// Key returns the model gateway's key of the chat's running pi, or of the pi that starts once its key is made (issue
// #1520): pi may ask for it (`hypomnema model-key`) before its start is over. No pi, or one that has ended, has none.
func (s *Supervisor) Key(chatID string) (string, bool) {
	s.mu.Lock()
	p := s.procs[chatID]

	var key gatewayKey
	if pending := s.starting[chatID]; pending != nil {
		key = pending.key
	}
	s.mu.Unlock()

	if p != nil && !p.exited() {
		key = p.gatewayKey()
	}

	return key.secret, key.secret != ""
}

// Run delivers what chats have for pi after every commit and every tick,
// until ctx ends; then it stops every pi.
func (s *Supervisor) Run(ctx context.Context) error {
	if !s.Enabled() {
		<-ctx.Done()

		return nil
	}

	wake := s.svc.Subscribe(ctx)
	t := time.NewTicker(tick)

	s.running.Store(&ctx)
	s.continueCutTurns(ctx)

	defer t.Stop()
	defer s.deliveries.Wait()
	defer s.stopAll(ctx)

	for {
		s.pass(ctx)

		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-s.kick:
		case <-t.C:
		}
	}
}

// pass wakes chats for new events, delivers what is waiting, and stops pi processes idle for too long. Each chat is
// delivered to in its own goroutine (deliverAsync), so a pi that starts slowly holds up neither the other chats nor
// the rest of the pass (issue #1520).
func (s *Supervisor) pass(ctx context.Context) {
	if _, err := s.svc.WakeChats(ctx); err != nil && ctx.Err() == nil {
		s.cfg.Logger.ErrorContext(ctx, "waking chats failed", slog.String("event", "coordinator.wake_failed"),
			slog.Any("error", err))
	}

	chats, err := s.svc.ChatsWithUndelivered(ctx)
	if err == nil {
		var queued []string

		queued, err = s.svc.ChatsWithQueue(ctx)
		for _, id := range queued {
			if !slices.Contains(chats, id) {
				chats = append(chats, id)
			}
		}
	}

	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Logger.ErrorContext(ctx, "listing chats failed", slog.Any("error", err))
		}

		return
	}

	for _, id := range chats {
		s.deliverAsync(ctx, id)
	}

	s.observeBackground(ctx)
	s.reapIdle()
}

// deliverAsync delivers to the chat in a goroutine of its own, as OpenClaw runs each session's work in a lane of its
// own whose concurrency is 1, under the shared main lane's limit (docs/concepts/queue.md, command-queue.state.ts,
// config/agent-limits.ts): one delivery a chat at a time, and at most maxDeliveries at once, the next waiting for a
// free slot rather than being refused (command-queue.ts drainLane). A chat whose delivery runs is skipped; when that
// delivery ends, the next pass is kicked for it.
func (s *Supervisor) deliverAsync(ctx context.Context, chatID string) {
	s.mu.Lock()
	if s.delivering[chatID] {
		s.missed[chatID] = true
		s.mu.Unlock()

		return
	}

	s.delivering[chatID] = true
	s.mu.Unlock()

	s.deliveries.Go(func() {
		defer func() {
			s.mu.Lock()
			again := s.missed[chatID]
			delete(s.delivering, chatID)
			delete(s.missed, chatID)
			s.mu.Unlock()

			if again {
				s.settled()
			}
		}()

		select {
		case s.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}

		defer func() { <-s.slots }()

		if err := s.deliver(ctx, chatID); err != nil && ctx.Err() == nil {
			s.cfg.Logger.ErrorContext(ctx, "delivering to pi failed", slog.String("event", "coordinator.deliver_failed"),
				slog.String("chat_id", chatID), slog.Any("error", err))
		}
	})
}

// deliver gives pi what the chat has for it and marks it delivered once pi has it. While pi works, only the owner
// messages sent now go, as a steer, and the rest waits for the turn to settle, as pi's own follow-ups did
// (rpc-commands.md: a followUp "is delivered only when agent stops"); a steer counts once pi read it (proc.go).
// When pi is idle it is given one turn of one kind, the kind that waited longest (nextTurn, issue #1172).
func (s *Supervisor) deliver(ctx context.Context, chatID string) error {
	working := s.Working(chatID)

	// While the control plane is updated, what is written waits for the update to end, except what the owner sends a
	// turn that runs (issue #716, as Hermes's update drain refuses new turns and lets the running ones finish).
	if !working && s.updating() {
		return nil
	}

	var (
		msgs []orchestration.ChatMessage
		err  error
	)

	if working {
		msgs, err = s.svc.Undelivered(ctx, chatID)
		msgs = ownerOnly(msgs)
	} else {
		msgs, err = s.nextTurn(ctx, chatID)
	}

	if err != nil || len(msgs) == 0 {
		return err
	}

	p, err := s.procFor(ctx, chatID)
	if err != nil {
		return err
	}

	// A compaction the owner asked for runs as a turn of its own; what was written meanwhile waits for its end.
	if p.isCompacting() {
		return nil
	}

	if working {
		if msgs = p.unsent(msgs); len(msgs) == 0 {
			return nil
		}
	} else {
		p.forgetGiven()
	}

	if err := s.applyModel(ctx, p); err != nil {
		return err
	}

	if !working {
		s.maybeIdleCompact(ctx, chatID, p)
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	seqs := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		seqs = append(seqs, m.Seq)
	}

	// A steer joins a turn that runs; only a turn that starts recalls (recall.go).
	text := promptText(msgs)
	if !working {
		text = s.withRecall(ctx, chatID, msgs, seqs, text)
	}

	read, err := p.send(ctx, text, seqs)
	if err != nil || !read {
		return err
	}

	if !working {
		s.recallRead(chatID)
	}

	return s.svc.MarkDeliveredSeqs(ctx, chatID, seqs)
}

// nextTurn is what an idle pi is given next, of one kind only (issue #1172): the owner's messages, or the control
// plane's lines (the wake-ups, and the line that continues a cut turn), never both, as OpenClaw, Hermes's gateway and
// t3code each give a system notification a turn of its own (OpenClaw session-event-handoff.ts, Hermes
// gateway/run_busy.py, t3code EffectWorker.ts: "Notifications must be queued messages"). The kind that waited longest
// goes first, by when each was written, so that neither holds the other back (t3code QueuedRunOrder.ts; Hermes's
// FIFO): the lines written before the oldest owner message, or else every owner message, the chat's queue moved into
// the chat first (issue #497). A tie goes to the owner, as OpenClaw lets a person's message run first
// (session-event-batch.ts). What is left goes on the next pass, once that turn settles.
func (s *Supervisor) nextTurn(ctx context.Context, chatID string) ([]orchestration.ChatMessage, error) {
	queue, err := s.svc.ChatQueue(ctx, chatID)
	if err != nil {
		return nil, err
	}

	msgs, err := s.svc.Undelivered(ctx, chatID)
	if err != nil {
		return nil, err
	}

	owner := ownerOnly(msgs)

	var (
		ownerAt time.Time
		waits   bool
	)

	if len(queue) > 0 {
		ownerAt, waits = queue[0].CreatedAt, true
	}

	if len(owner) > 0 && (!waits || owner[0].CreatedAt.Before(ownerAt)) {
		ownerAt, waits = owner[0].CreatedAt, true
	}

	var lines []orchestration.ChatMessage

	for _, m := range msgs {
		if m.Role != orchestration.ChatOwner && (!waits || m.CreatedAt.Before(ownerAt)) {
			lines = append(lines, m)
		}
	}

	if len(lines) > 0 {
		return lines, nil
	}

	if len(queue) == 0 {
		return owner, nil
	}

	if _, err := s.svc.TakeChatQueue(ctx, chatID); err != nil {
		return nil, err
	}

	msgs, err = s.svc.Undelivered(ctx, chatID)

	return ownerOnly(msgs), err
}

// ownerOnly keeps the owner messages: what is sent while pi works.
func ownerOnly(msgs []orchestration.ChatMessage) []orchestration.ChatMessage {
	out := msgs[:0:0]

	for _, m := range msgs {
		if m.Role == orchestration.ChatOwner {
			out = append(out, m)
		}
	}

	return out
}

// promptText is a turn of one kind (nextTurn). The owner's messages go as they were written. The control plane's
// lines say they come from it, so pi follows the skill's rule for them: act, then end the turn, an instruction that
// speaks for that turn alone (t3code pullRequestWatch.ts ends its wake turn the same way). The line that wakes a chat
// to continue a turn a restart cut is given as what it asks (cutturns.go).
func promptText(msgs []orchestration.ChatMessage) string {
	var owner, wakes []string

	resumed := false

	for _, m := range msgs {
		switch {
		case m.Role == orchestration.ChatOwner:
			owner = append(owner, ownerText(m))
		case continued(m):
			resumed = true
		default:
			wakes = append(wakes, "- "+ownerText(m))
		}
	}

	if len(owner) > 0 {
		return strings.Join(owner, "\n\n")
	}

	var b strings.Builder

	if resumed {
		b.WriteString("Message from the Hypomnema control plane: " + continuedPrompt + "\n")
	}

	if len(wakes) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}

		b.WriteString("Message from the Hypomnema control plane: these need you.\n")
		b.WriteString(strings.Join(wakes, "\n"))
		b.WriteString("\nAct on them, then end your turn; the control plane wakes you again.\n")
	}

	return b.String()
}

// ownerText is an owner message with a line for each file attached to it (issue #343), as OpenMausBot gives a
// file by its path (pathForFile) and Orca gives its agent the paths of a session's attachments: pi reads them
// with its own tools. The path is relative to the Bot's folder, which is pi's working directory in its box
// (deploy/coordinator/hypomnema-pi binds the folder and starts pi there with --chdir), and pi's tools resolve a
// relative path against it.
func ownerText(m orchestration.ChatMessage) string {
	if len(m.Attachments) == 0 {
		return m.Text
	}

	var b strings.Builder

	if text := strings.TrimSpace(m.Text); text != "" {
		b.WriteString(m.Text)
		b.WriteString("\n\n")
	}

	b.WriteString("The owner attached these files, in your working directory:")

	hasImage := false
	for _, a := range m.Attachments {
		kind := a.Type
		if kind == "" {
			kind = "file"
		}

		fmt.Fprintf(&b, "\n- %s (%s, %d bytes)", a.Path, kind, a.Size)
		hasImage = hasImage || strings.HasPrefix(a.Type, "image/")
	}

	if hasImage {
		// Pi's read tool gives the vision model image content (pi core/tools/read.ts).
		b.WriteString("\nUse the read tool to view the attached images.")
	}

	return b.String()
}

// pendingStart is a pi start in progress for a chat (issue #1520), as Hermes puts a sentinel in its running agents
// before any await (gateway/run.py _AGENT_PENDING_SENTINEL): a second caller finds it and waits for its result.
type pendingStart struct {
	// gen is the Supervisor's generation when the start was claimed.
	gen uint64
	// key is the pi's gateway key once made, for Key.
	key gatewayKey
	// stopped says Stop ended the chat's pi meanwhile.
	stopped bool
	// done closes once the start is over, installed or not; p and err are its result.
	done chan struct{}
	p    *proc
	err  error
}

// errStartStopped is the result of a start that a stop of the chat or of every pi overlapped.
var errStartStopped = fmt.Errorf("%w: the chat's pi was stopped while it started", orchestration.ErrConflict)

// procFor returns the chat's running pi, starting one if needed (issue #1520). Under s.mu the chat is claimed by a
// pending start, unless an update runs; outside it the key and the token are made and pi is started, which takes
// as long as the launcher and set_auto_retry; under s.mu again it is installed, unless an update began, every pi
// was stopped or the chat's pi was stopped meanwhile: then it is stopped before it is given anything and its key
// and token end, outside the lock. So a slow start holds up only its own chat, as Coder's MCP manager classifies
// under its lock, connects outside it and installs under it again, closing what it connected if it closed meanwhile
// (agent/x/agentmcp/manager.go doReload, installServers). A second caller for the chat waits for the start, bounded
// by its own context, as Coder's reload callers share one reload (Reload, startReloadIfNeeded). A pi that exited
// before the caller woke is not given: the caller looks again, and finds a fresh one or starts it, as it would have
// found the chat's pi exited without a start in progress (review of PR #1541, P3-3).
func (s *Supervisor) procFor(ctx context.Context, chatID string) (*proc, error) {
	for {
		p, pending, err := s.procOrStart(ctx, chatID)
		if pending == nil {
			return p, err
		}

		select {
		case <-pending.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		if pending.err != nil || !pending.p.exited() {
			return pending.p, pending.err
		}
	}
}

// procOrStart returns the chat's running pi, or the start in progress that a caller waits for, or else starts the
// chat's pi (procFor).
func (s *Supervisor) procOrStart(ctx context.Context, chatID string) (*proc, *pendingStart, error) {
	s.mu.Lock()

	if p := s.procs[chatID]; p != nil && !p.exited() {
		s.mu.Unlock()

		return p, nil, nil
	}

	if pending := s.starting[chatID]; pending != nil {
		s.mu.Unlock()

		return nil, pending, nil
	}

	if s.updating() {
		s.mu.Unlock()

		return nil, nil, errUpdating
	}

	pending := &pendingStart{gen: s.gen, done: make(chan struct{})}
	s.starting[chatID] = pending
	s.mu.Unlock()

	pending.p, pending.err = s.startPending(ctx, chatID, pending)

	// A start that was not installed stays claimed until its pi has exited and its key and token have ended, so
	// that Stop, which waits for a claimed start, returns only then (review of PR #1541, P2-1).
	if pending.err != nil {
		s.unclaim(chatID, pending)
	}

	close(pending.done)

	return pending.p, nil, pending.err
}

// startPending starts the chat's pi for its pending start and installs it (procFor). Only the install takes the
// claim out; procFor takes it out of a start that failed or was dropped, once its pi has exited and both ended.
func (s *Supervisor) startPending(ctx context.Context, chatID string, pending *pendingStart) (*proc, error) {
	args, bot, model, err := s.botArgs(ctx, chatID)
	if err != nil {
		return nil, err
	}

	var key gatewayKey

	if s.cfg.Keys != nil {
		key.id, key.secret, err = s.cfg.Keys.AddChatKey(ctx, chatID, model.Model)
		if err != nil {
			return nil, fmt.Errorf("making the gateway key of chat %s: %w", chatID, err)
		}

		s.mu.Lock()
		pending.key = key
		s.mu.Unlock()
	}

	if s.cfg.Tokens != nil {
		key.token, err = s.cfg.Tokens.AddBotToken(ctx, chatID, bot)
		if err != nil {
			s.revoke(ctx, chatID, key)

			return nil, fmt.Errorf("making the token of chat %s's pi: %w", chatID, err)
		}
	}

	p, err := start(ctx, s, chatID, args, key)
	if err != nil {
		s.revoke(ctx, chatID, key)

		return nil, fmt.Errorf("starting pi for chat %s: %w", chatID, err)
	}

	p.model = model

	// The install looks for an update under s.mu, which BeginUpdate takes to name it (issue #716): one that began
	// meanwhile, through BeginUpdate or not (a control plane whose control socket did not answer the update, which
	// then names itself), is seen here, and the pi is given nothing.
	s.mu.Lock()
	updating := s.updating()
	live := !updating && !pending.stopped && pending.gen == s.gen && !s.stopping.Load()

	// Logged before the lock is let go: an update that begins next finds the pi started (issue #716).
	if live {
		s.unclaimLocked(chatID, pending)
		s.procs[chatID] = p
		s.cfg.Logger.InfoContext(ctx, "pi started", slog.String("event", "coordinator.started"),
			slog.String("chat_id", chatID), slog.Int("pid", p.cmd.Process.Pid))
	}
	s.mu.Unlock()

	if !live {
		s.cfg.Logger.InfoContext(ctx, "pi stopped before it was given anything",
			slog.String("event", "coordinator.start_dropped"), slog.String("chat_id", chatID),
			slog.Int("pid", p.cmd.Process.Pid), slog.Bool("updating", updating))

		p.stop()
		s.revoke(ctx, chatID, key)

		if updating {
			return nil, errUpdating
		}

		return nil, errStartStopped
	}

	return p, nil
}

// unclaim ends the chat's pending start, if it is still this one.
func (s *Supervisor) unclaim(chatID string, pending *pendingStart) {
	s.mu.Lock()
	s.unclaimLocked(chatID, pending)
	s.mu.Unlock()
}

func (s *Supervisor) unclaimLocked(chatID string, pending *pendingStart) {
	if s.starting[chatID] == pending {
		delete(s.starting, chatID)
	}
}

// botArgs are the launcher's flags for the chat's Bot: its id, by which the
// launcher finds its directory, persona and memory, whether the chat is a
// Lark group's, and the chat's model (model.go): the provider (an id in pi's
// models.json), the model and the effort. The model is returned too: the
// chat's gateway key is good for it; and the Bot's id, which pi's token is
// bound to.
func (s *Supervisor) botArgs(ctx context.Context, chatID string,
) ([]string, string, orchestration.ChatModel, error) {
	none := orchestration.ChatModel{}

	id, m, err := s.chatModel(ctx, chatID)
	if err != nil {
		return nil, "", none, err
	}

	args := []string{"--bot", id}

	// The chat of a Channel's group, Lark's or WhatsApp's, is not given the Bot's memory, which holds what the
	// owner's chats taught it, and is told who writes there (issues #246 and #2153; OpenClaw leaves MEMORY.md out
	// of a group session's prompt).
	group, err := s.svc.Channels().IsChannelGroupChat(ctx, chatID)
	if err != nil {
		return nil, "", none, err
	}

	if group {
		args = append(args, "--group")
	}

	read, err := s.svc.ReadRun(ctx, chatID)
	if err != nil {
		return nil, "", none, err
	}
	if read {
		args = append(args, "--read-run")
	}

	if m.Model != "" {
		if m.Provider != "" {
			args = append(args, "--provider", m.Provider)
		}

		args = append(args, "--model", m.Model)
	}

	if m.Effort != "" {
		args = append(args, "--thinking", piLevel(m.Effort))
	}

	return args, id, m, nil
}

// revoke ends a pi's gateway key and its token. The pi is gone or never
// started, so the caller's context may be over: both are ended all the same.
func (s *Supervisor) revoke(ctx context.Context, chatID string, key gatewayKey) {
	if s.cfg.Tokens != nil && key.token != "" {
		s.cfg.Tokens.RevokeBotToken(key.token)
	}

	if s.cfg.Keys == nil || key.id == "" {
		return
	}

	if err := s.cfg.Keys.RevokeKey(context.WithoutCancel(ctx), key.id); err != nil {
		s.cfg.Logger.ErrorContext(ctx, "revoking pi's gateway key failed",
			slog.String("event", "coordinator.key_revoke_failed"), slog.String("chat_id", chatID),
			slog.String("key_id", key.id), slog.Any("error", err))
	}
}

// settled is called by a proc when a turn ends or it exits, so waiting
// messages go out at once.
func (s *Supervisor) settled() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Supervisor) reapIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()

	for id, p := range s.procs {
		switch {
		case p.exited():
			delete(s.procs, id)
		case p.idleFor() > s.cfg.IdleAfter:
			go p.stop()

			delete(s.procs, id)
		}
	}
}

// stopAll stops every pi, once Run's context ended: the turns that run are cut first, before the wait for pi to
// exit (issue #1162). A pi that starts is stopped at its install, and waited for too (issue #1520), as Hermes's
// shutdown takes its cached agents out under the lock and cleans them up outside it (gateway/run_shutdown.py).
func (s *Supervisor) stopAll(ctx context.Context) {
	s.stopping.Store(true)
	s.cutTurns(ctx)

	s.mu.Lock()
	s.gen++
	procs := s.procs
	s.procs = map[string]*proc{}

	pending := make([]*pendingStart, 0, len(s.starting))
	for _, ps := range s.starting {
		pending = append(pending, ps)
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Go(p.stop)
	}

	for _, ps := range pending {
		<-ps.done
	}

	wg.Wait()
}

// ErrDisabled means no command to start pi is configured.
var ErrDisabled = errors.New("the coordinator is not configured (HYPOMNEMA_COORDINATOR_COMMAND)")
