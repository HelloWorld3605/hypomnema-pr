// Package lookaround runs the Bots' Look around (issue #1811): a few times a day, in the owner's day, each Bot whose
// look is on reads what waits on him and suggests up to five next steps in his Inbox, after Orca's Look around
// (src/shared/bots/bot-look-around.ts, src/main/bots/bot-look-around-*.ts, read at e44bfec62d6).
//
// A look only reads. The control plane gathers the facts from its own state and the pull requests' hosts
// (orchestration.LookFacts, LookPullRequestFact); the explorer role's chain (#1336), never the Bot's model, is asked
// once, with no tool, to group, rank and word them; and the control plane writes what it suggests, each bound to
// the facts it names, as proposed Inbox items from the Bot (orchestration.PostLookSuggestions). Nothing in the run
// can write anything else: it has no token, no chat and no tool (Orca's reply-only runs,
// bot-look-around-policy.ts:24-33). Anything to do is an item the owner starts.
//
// The scheduler is the Routines' (routines package), reused for its parts rather than its records, so a look is
// never a Routine the owner or a Bot sees or edits: the minute's tick, at start the looks a restart cut are recorded
// failed and the slots owed today begin, a few at once (routines.Interrupted and CatchUp), a run's time limit, and
// the failures in a row after which the owner is told and the look turns off (routinestore's alert and pause).
package lookaround

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Limit is how long a look runs, its reads and its model's answer included (Orca's LOOK_RUN_LIMIT_MS,
// src/main/bots/bot-look-around-runner.ts:41). One that runs out fails (Orca 14945d6b0a0: a run that never settles
// fails and frees its lane).
const Limit = 10 * time.Minute

// readLimit bounds one read of a pull request at its host, as the follower's (controlplane.pullRequestTimeout).
const readLimit = 10 * time.Second

// Store is what a look reads and writes: orchestration.Service.
type Store interface {
	GetBot(ctx context.Context, id string) (orchestration.Bot, error)
	LookArounds(ctx context.Context) ([]orchestration.LookAround, error)
	LookAround(ctx context.Context, bot string) (orchestration.LookAround, error)
	LookRunsSince(ctx context.Context, bot string, since time.Time) ([]orchestration.LookRun, error)
	StartLook(ctx context.Context, bot string, slot time.Time, by string) (orchestration.LookRun, error)
	EndLook(ctx context.Context, id string, end orchestration.LookEnd) (orchestration.LookEnded, error)
	RunningLooks(ctx context.Context) ([]orchestration.LookRun, error)
	PruneLooks(ctx context.Context) error
	LookFacts(ctx context.Context) ([]orchestration.LookFact, error)
	PullRequestsToFollow(ctx context.Context, found bool) ([]orchestration.FollowedRequest, error)
	LookPullRequestFact(ctx context.Context, f orchestration.FollowedRequest,
		st githost.RequestState) (orchestration.LookFact, bool, error)
	LookModels(ctx context.Context) ([]string, error)
	LookHistory(ctx context.Context, bot string) (listed, dropped []string, err error)
	PostLookSuggestions(ctx context.Context, bot, look string, sugs []orchestration.LookSuggestion,
		replace bool) (inboxstore.Suggested, error)
}

// Models asks a gateway chat model in-process (modelgateway.Server).
type Models interface {
	CompleteWithOptionalSchema(ctx context.Context, keyID string, body []byte) ([]byte, error)
}

// Keys gives the gateway key a look's calls are recorded on (modelgateway.Service).
type Keys interface {
	LookAroundKey(ctx context.Context) (string, error)
}

// Config is what a Runner is made of.
type Config struct {
	Models Models
	Keys   Keys
	// Read reads a followed pull request at its host, as the follower does; nil reads none.
	Read orchestration.ReadPullRequest
	// Owner is told of failures in a row and of a look turned off; nil tells nobody.
	Owner routines.Owner
	// Zone is the zone of a setting that names none; nil is UTC.
	Zone   *time.Location
	Logger *slog.Logger
	// Now is the clock; time.Now when nil. After waits between the looks begun at start; time.After when nil.
	Now   func() time.Time
	After func(time.Duration) <-chan time.Time
	// Limit is a look's time limit; Limit when zero. Tests set it.
	Limit time.Duration
}

// Runner starts the looks that are due and runs them.
type Runner struct {
	store Store
	cfg   Config
	wg    sync.WaitGroup
}

// New returns a Runner; Run starts it.
func New(store Store, cfg Config) *Runner {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.After == nil {
		cfg.After = time.After
	}

	if cfg.Zone == nil {
		cfg.Zone = time.UTC
	}

	if cfg.Limit == 0 {
		cfg.Limit = Limit
	}

	return &Runner{store: store, cfg: cfg}
}

// Run records the looks a restart cut, begins those owed today, then every routines.TickEvery begins the looks
// that are due, until ctx ends; then it waits for the looks that run.
func (r *Runner) Run(ctx context.Context) error {
	defer r.wg.Wait()

	r.Interrupted(ctx)
	r.CatchUp(ctx)

	tick := time.NewTicker(routines.TickEvery)
	defer tick.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			r.Tick(ctx)
		}
	}
}

// Zone is the zone of a setting that names none.
func (r *Runner) Zone() *time.Location { return r.cfg.Zone }

// Wait waits for the looks that run.
func (r *Runner) Wait() { r.wg.Wait() }

// Interrupted ends the looks that ran when the control plane last stopped: nothing runs them any more. Each is
// failed and interrupted, no failure of its look, and its slot is caught up once (routines.Runner.Interrupted; Orca
// 14945d6b0a0).
func (r *Runner) Interrupted(ctx context.Context) {
	live, err := r.store.RunningLooks(ctx)
	if err != nil {
		r.failed(ctx, "reading the looks a restart interrupted", "", err)

		return
	}

	for _, l := range live {
		if _, err := r.store.EndLook(ctx, l.ID, orchestration.LookEnd{
			State: orchestration.LookFailed, Interrupted: true, Error: "the control plane restarted while it looked",
		}); err != nil {
			r.failed(ctx, "ending a look a restart interrupted", l.ID, err)
		}
	}
}

// CatchUp begins the looks due when the control plane starts, each once: routines.OverdueAtOnce at once and the
// rest routines.OverdueApart apart, as Routines found overdue begin.
func (r *Runner) CatchUp(ctx context.Context) {
	due := r.due(ctx)

	for i, d := range due {
		if i >= routines.OverdueAtOnce {
			select {
			case <-ctx.Done():
				return
			case <-r.cfg.After(routines.OverdueApart):
			}
		}

		r.begin(ctx, d.bot, d.slot, orchestration.LookBySchedule)
	}
}

// Tick begins every look that is due and removes the looks no longer kept.
func (r *Runner) Tick(ctx context.Context) {
	for _, d := range r.due(ctx) {
		r.begin(ctx, d.bot, d.slot, orchestration.LookBySchedule)
	}

	if err := r.store.PruneLooks(ctx); err != nil {
		r.failed(ctx, "removing old looks", "", err)
	}
}

type dueLook struct {
	bot  string
	slot time.Time
}

func (r *Runner) due(ctx context.Context) []dueLook {
	settings, err := r.store.LookArounds(ctx)
	if err != nil {
		r.failed(ctx, "reading the looks around", "", err)

		return nil
	}

	now := r.cfg.Now()

	var out []dueLook

	for _, s := range settings {
		if !s.On {
			continue
		}

		runs, loc, err := r.history(ctx, s, now)
		if err != nil {
			r.failed(ctx, "reading a bot's looks", s.Bot, err)

			continue
		}

		if slot, ok := Due(s, loc, runs, now); ok {
			out = append(out, dueLook{bot: s.Bot, slot: slot})
		}
	}

	return out
}

// history is what the schedule reads of a Bot: its looks from a while before today's first slot, and its zone.
func (r *Runner) history(ctx context.Context, s orchestration.LookAround, now time.Time,
) ([]orchestration.LookRun, *time.Location, error) {
	loc, err := orchestration.LookZone(s.Zone, r.cfg.Zone)
	if err != nil {
		loc = r.cfg.Zone
	}

	// A used-up limit's hold may have begun the day before; a look stands in for a slot RecentWithin after it.
	since := startOfDay(now, loc).Add(-24 * time.Hour)

	runs, err := r.store.LookRunsSince(ctx, s.Bot, since)
	if err != nil {
		return nil, nil, err
	}

	return runs, loc, nil
}

// NextLook returns when the Bot's next look starts; zero when its look is off.
func (r *Runner) NextLook(ctx context.Context, bot string) (time.Time, error) {
	s, err := r.store.LookAround(ctx, bot)
	if err != nil {
		return time.Time{}, err
	}

	now := r.cfg.Now()

	runs, loc, err := r.history(ctx, s, now)
	if err != nil {
		return time.Time{}, err
	}

	return Next(s, loc, runs, now), nil
}

// LookNow begins a look of the Bot by hand, whether its look is on or not, and returns it while it runs. A look of
// the Bot that runs is a conflict. It stands in for a slot within RecentWithin after it (Orca's Look now).
func (r *Runner) LookNow(ctx context.Context, bot string) (orchestration.LookRun, error) {
	return r.start(ctx, bot, time.Time{}, orchestration.LookByHand)
}

func (r *Runner) begin(ctx context.Context, bot string, slot time.Time, by string) {
	if _, err := r.start(ctx, bot, slot, by); err != nil && !errors.Is(err, orchestration.ErrConflict) {
		r.failed(ctx, "starting a look", bot, err)
	}
}

func (r *Runner) start(ctx context.Context, bot string, slot time.Time, by string) (orchestration.LookRun, error) {
	run, err := r.store.StartLook(ctx, bot, slot, by)
	if err != nil {
		return orchestration.LookRun{}, err
	}

	r.cfg.Logger.InfoContext(ctx, "a look around started", slog.String("event", "lookaround.started"),
		slog.String("bot", bot), slog.String("look", run.ID), slog.String("started_by", by))

	// The look outlives the request that started it; it ends at its limit, or with the control plane.
	lookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.cfg.Limit)

	r.wg.Go(func() {
		defer cancel()

		r.finish(context.WithoutCancel(lookCtx), bot, run, r.look(lookCtx, bot, run))
	})

	return run, nil
}

// look runs one look, from its reads to its suggestions, and says how it ended.
func (r *Runner) look(ctx context.Context, bot string, run orchestration.LookRun) orchestration.LookEnd {
	end, err := r.lookOnce(ctx, bot, run)
	if err == nil {
		return end
	}

	end.State = orchestration.LookFailed
	end.Error = err.Error()

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		end.Error = fmt.Sprintf("stopped at its limit of %s", r.cfg.Limit)
	}

	return end
}

func (r *Runner) lookOnce(ctx context.Context, bot string, run orchestration.LookRun) (orchestration.LookEnd, error) {
	end := orchestration.LookEnd{State: orchestration.LookSucceeded}

	setting, err := r.store.LookAround(ctx, bot)
	if err != nil {
		return end, fmt.Errorf("reading its setting: %w", err)
	}

	facts, err := r.facts(ctx, bot)
	if err != nil {
		return end, err
	}

	end.Facts = len(facts)

	// Nothing waits: no model is asked and nothing is posted (OpenClaw's NO_REPLY, docs/gateway/heartbeat.md:231-239;
	// skipping the call is this project's own), and the Bot's proposals no longer true close.
	if len(facts) == 0 {
		posted, err := r.store.PostLookSuggestions(ctx, bot, run.ID, nil, true)
		if err != nil {
			return end, fmt.Errorf("closing what no longer waits: %w", err)
		}

		r.cfg.Logger.InfoContext(ctx, "a look around found nothing waiting", slog.String("event", "lookaround.quiet"),
			slog.String("bot", bot), slog.String("look", run.ID), slog.Int("closed", len(posted.Closed)))

		return end, nil
	}

	written, model, held, err := r.ask(ctx, bot, setting.Focus, facts)
	end.Model = model

	switch {
	case err != nil:
		return end, err
	case !held.IsZero():
		end.State, end.HeldUntil = orchestration.LookHeld, held
		end.Error = "every model of the explorer's chain has used up its limit"

		return end, nil
	}

	posted, err := r.store.PostLookSuggestions(ctx, bot, run.ID, suggestions(written, facts), true)
	if err != nil {
		return end, fmt.Errorf("adding its suggestions to the inbox: %w", err)
	}

	end.Suggested = len(posted.Added) + len(posted.Kept)

	return end, nil
}

// facts are what waits on the owner that the Bot looks at: the control plane's own, and its pull requests' at
// their hosts. A pull request that cannot be read is left out, as the follower leaves it to its next pass.
func (r *Runner) facts(ctx context.Context, bot string) ([]orchestration.LookFact, error) {
	all, err := r.store.LookFacts(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading what waits: %w", err)
	}

	if r.cfg.Read != nil {
		followed, err := r.store.PullRequestsToFollow(ctx, true)
		if err != nil {
			return nil, fmt.Errorf("listing the pull requests to read: %w", err)
		}

		for _, f := range followed {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}

			fact, waits, err := r.pullRequestFact(ctx, f)
			if err != nil {
				r.failed(ctx, "reading a pull request for a look", f.TaskID, err)

				continue
			}

			if waits {
				all = append(all, fact)
			}
		}
	}

	var out []orchestration.LookFact

	seen := map[string]bool{}

	for _, f := range all {
		if f.Of(bot) && !seen[f.ID] {
			seen[f.ID] = true
			out = append(out, f)
		}
	}

	return out, nil
}

func (r *Runner) pullRequestFact(ctx context.Context, f orchestration.FollowedRequest,
) (orchestration.LookFact, bool, error) {
	readCtx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()

	req, st, err := r.cfg.Read(readCtx, f)
	if err != nil {
		return orchestration.LookFact{}, false, err
	}

	f.Request = req

	return r.store.LookPullRequestFact(ctx, f, st)
}

// ask asks the explorer chain's models in order, until one answers: a model that cannot be served or answers what
// is not the suggestions gives way to the next, as a chain's entries are tried (#1336). When every one refused for
// a used-up limit, the look is held until HoldUnknown from now (Orca, bot-look-around-failures.ts:31-44).
func (r *Runner) ask(ctx context.Context, bot, focus string, facts []orchestration.LookFact,
) (written []suggestion, model string, held time.Time, err error) {
	models, err := r.store.LookModels(ctx)
	if err != nil {
		return nil, "", time.Time{}, err
	}

	if len(models) == 0 {
		return nil, "", time.Time{}, errors.New("the gateway serves no model of the explorer's chain")
	}

	key, err := r.cfg.Keys.LookAroundKey(ctx)
	if err != nil {
		return nil, "", time.Time{}, fmt.Errorf("making the looks' gateway key: %w", err)
	}

	listed, dropped, err := r.store.LookHistory(ctx, bot)
	if err != nil {
		return nil, "", time.Time{}, err
	}

	name := bot
	if b, err := r.store.GetBot(ctx, bot); err == nil {
		name = b.Name
	}

	system := instructions(name, focus, listed, dropped)

	user, err := factsText(facts)
	if err != nil {
		return nil, "", time.Time{}, err
	}

	limited, last := 0, error(nil)

	for _, m := range models {
		body, err := request(m, system, user)
		if err != nil {
			return nil, m, time.Time{}, err
		}

		answer, err := r.cfg.Models.CompleteWithOptionalSchema(ctx, key, body)
		if err == nil {
			written, err = readAnswer(answer)
			if err == nil {
				return written, m, time.Time{}, nil
			}
		}

		if ctx.Err() != nil {
			return nil, m, time.Time{}, ctx.Err()
		}

		if usedUp(err) {
			limited++
		}

		last = fmt.Errorf("%s: %w", m, err)
	}

	if limited == len(models) {
		return nil, models[len(models)-1], r.cfg.Now().Add(HoldUnknown), nil
	}

	return nil, models[len(models)-1], time.Time{}, last
}

// usedUp says the gateway refused for a used-up limit: every account of the model rests (modelgateway's 429).
func usedUp(err error) bool {
	var answered *modelgateway.CompletionError

	return errors.As(err, &answered) && answered.Status == http.StatusTooManyRequests
}

// finish records how a look ended and tells the owner what its end concerns: the failures in a row once a streak,
// and a look turned off (Orca, bot-look-around-failures.ts:83-92; routines.Runner.finish).
func (r *Runner) finish(ctx context.Context, bot string, run orchestration.LookRun, end orchestration.LookEnd) {
	ended, err := r.store.EndLook(ctx, run.ID, end)
	if err != nil {
		if !errors.Is(err, orchestration.ErrConflict) && !errors.Is(err, orchestration.ErrNotFound) {
			r.failed(ctx, "ending a look", run.ID, err)
		}

		return
	}

	r.cfg.Logger.InfoContext(ctx, "a look around ended", slog.String("event", "lookaround.ended"),
		slog.String("bot", bot), slog.String("look", run.ID), slog.String("state", end.State),
		slog.Int("facts", end.Facts), slog.Int("suggested", end.Suggested), slog.String("model", end.Model),
		slog.String("error", end.Error), slog.Int("failures", ended.Failures))

	if r.cfg.Owner == nil {
		return
	}

	name := bot
	if b, err := r.store.GetBot(ctx, bot); err == nil {
		name = b.Name
	}

	switch {
	case ended.Stopped:
		r.cfg.Owner.TellOwner(ctx, bot, "", "Look around was turned off", fmt.Sprintf("The look around of %s failed "+
			"%d times in a row and was turned off. The last: %s\n\nFix what fails, then switch it on again on the "+
			"Bot page or with `hypomnema bots set %s --look-around on`.", name, ended.Failures, end.Error, name))
	case ended.Alert:
		r.cfg.Owner.TellOwner(ctx, bot, "", "Look around keeps failing", fmt.Sprintf("The look around of %s failed "+
			"%d times in a row. The last: %s\n\nIt turns off after %d.", name, ended.Failures, end.Error,
			orchestration.LookStopAfter))
	}
}

func (r *Runner) failed(ctx context.Context, doing, id string, err error) {
	if ctx.Err() != nil {
		return
	}

	r.cfg.Logger.ErrorContext(ctx, doing+" failed", slog.String("event", "lookaround.failed"), slog.String("id", id),
		slog.Any("error", err))
}
