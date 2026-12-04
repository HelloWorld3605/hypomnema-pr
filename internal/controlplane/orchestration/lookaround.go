package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
)

// Look around (issue #1811): a Bot looks, a few times a day, for what waits on the owner and suggests up to five
// next steps in his Inbox, after Orca's Look around (src/shared/bots/bot-look-around.ts,
// src/main/bots/bot-look-around-*.ts, read at e44bfec62d6). This file keeps the setting, the looks and the facts a
// look reads; the lookaround package runs them. The setting is kept apart from the Bot's settings and versions, as
// Orca keeps a look's record apart from the bot (bot-look-around-store.ts:1-2), and changed only by the owner.

// The presets of a look's hours: every 4 hours (8, 12, 16, 20) or every 2 hours (8 to 20), local time (Orca,
// bot-look-around.ts:17-31, its every-4h and every-2h).
const (
	LookEvery4h = 4
	LookEvery2h = 2
)

// LookFocusMax bounds the owner's focus (Orca's LOOK_AROUND_FOCUS_MAX_LENGTH, bot-look-around.ts:41).
const LookFocusMax = 500

// lookZoneMax bounds a zone's name (the longest IANA names are about 30).
const lookZoneMax = 64

// The states of a look.
const (
	LookRunning   = "running"
	LookSucceeded = "succeeded"
	LookFailed    = "failed"
	// LookHeld is a look every model of the explorer's chain refused for a used-up limit: neither a failure nor a
	// success (Orca, bot-look-around-failures.ts:18-20), and no scheduled look starts before its HeldUntil.
	LookHeld = "held"
)

// What started a look.
const (
	LookBySchedule = "schedule"
	LookByHand     = "manual"
)

// lookRunsKeptFor is how long a look is kept, as a Routine's runs are (routinestore.RoutineRunsKeptFor).
const lookRunsKeptFor = routinestore.RoutineRunsKeptFor

// LookAround is a Bot's Look around setting.
type LookAround struct {
	Bot string
	On  bool
	// Every is the hours between looks, LookEvery4h or LookEvery2h.
	Every int
	// Focus is what to look for, in the owner's words; empty is anything waiting on him.
	Focus string
	// Zone is the IANA zone of its hours; empty is the control plane's.
	Zone string
	// Since is when it was last turned on: a slot before it is never caught up (Orca's since,
	// bot-look-around.ts:51). Zero for the default, on all along.
	Since time.Time
	// StoppedReason says why the control plane turned it off after failures in a row; empty when it did not.
	StoppedReason string
	// Stored is false for a Bot whose setting was never changed: it has the default.
	Stored    bool
	UpdatedAt time.Time
}

// DefaultLookAround is the setting of a Bot whose setting was never changed: on for the main Bot, off for the
// others. Orca turns every bot on (bot-look-around.ts:58-63); here only the main one starts on, for cost (issue
// #1811, Design 1).
func DefaultLookAround(bot string) LookAround {
	return LookAround{Bot: bot, On: bot == DefaultBotID, Every: LookEvery4h}
}

// LookAroundChange is the owner's change of a setting: only what it names changes, so two quick edits never undo
// each other (Orca's patchLookAround, bot-look-around.ts:77-93).
type LookAroundChange struct {
	On    *bool
	Every *int
	Focus *string
	Zone  *string
}

func lookAroundOf(r store.BotLookAround) LookAround {
	l := LookAround{
		Bot: r.BotID, On: r.Enabled == 1, Every: int(r.EveryHours), Focus: r.Focus, Zone: r.Zone,
		StoppedReason: r.StoppedReason, Stored: true, UpdatedAt: time.UnixMilli(r.UpdatedAt).UTC(),
	}
	if r.Since > 0 {
		l.Since = time.UnixMilli(r.Since).UTC()
	}

	return l
}

// LookAround returns a Bot's setting, the default when it was never changed.
func (s *Service) LookAround(ctx context.Context, bot string) (LookAround, error) {
	return lookAroundTx(ctx, s.read(), bot)
}

func lookAroundTx(ctx context.Context, q *store.Queries, bot string) (LookAround, error) {
	if _, err := q.GetBot(ctx, bot); err != nil {
		return LookAround{}, notFound(err, "bot", bot)
	}

	row, err := q.GetBotLookAround(ctx, bot)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return DefaultLookAround(bot), nil
	case err != nil:
		return LookAround{}, fmt.Errorf("reading the look around of bot %s: %w", bot, err)
	}

	return lookAroundOf(row), nil
}

// LookArounds returns every Bot's setting, the default for those never changed, in the Bots' order.
func (s *Service) LookArounds(ctx context.Context) ([]LookAround, error) {
	q := s.read()

	bots, err := q.ListBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the bots: %w", err)
	}

	rows, err := q.ListBotLookArounds(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the looks around: %w", err)
	}

	stored := make(map[string]store.BotLookAround, len(rows))
	for _, r := range rows {
		stored[r.BotID] = r
	}

	out := make([]LookAround, 0, len(bots))

	for _, b := range bots {
		if r, ok := stored[b.ID]; ok {
			out = append(out, lookAroundOf(r))

			continue
		}

		out = append(out, DefaultLookAround(b.ID))
	}

	return out, nil
}

// SetLookAround changes a Bot's setting, as the owner asks. Turning it on stamps Since, so a slot from before is
// never caught up, and clears why the control plane turned it off.
func (s *Service) SetLookAround(ctx context.Context, bot string, c LookAroundChange) (LookAround, error) {
	if err := checkLookAroundChange(c); err != nil {
		return LookAround{}, err
	}

	var out LookAround

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		cur, err := lookAroundTx(ctx, q, bot)
		if err != nil {
			return err
		}

		next := cur
		if c.On != nil {
			next.On = *c.On
		}

		if c.Every != nil {
			next.Every = *c.Every
		}

		if c.Focus != nil {
			next.Focus = strings.TrimSpace(*c.Focus)
		}

		if c.Zone != nil {
			next.Zone = strings.TrimSpace(*c.Zone)
		}

		if next.On && (!cur.On || !cur.Stored) {
			// A default that was on all along keeps no Since: its slots before were owed too (Orca: absent since).
			if !cur.On {
				next.Since = time.UnixMilli(now).UTC()
			}

			next.StoppedReason = ""
		}

		if err := putLookAround(ctx, q, now, next); err != nil {
			return err
		}

		out, err = lookAroundTx(ctx, q, bot)

		return err
	})
	if err != nil {
		return LookAround{}, err
	}

	return out, nil
}

func checkLookAroundChange(c LookAroundChange) error {
	if c.Every != nil && *c.Every != LookEvery4h && *c.Every != LookEvery2h {
		return fmt.Errorf("%w: a look around is every 4 or every 2 hours", ErrInvalid)
	}

	if c.Focus != nil && utf8.RuneCountInString(strings.TrimSpace(*c.Focus)) > LookFocusMax {
		return fmt.Errorf("%w: a look around's focus is at most %d characters", ErrInvalid, LookFocusMax)
	}

	if c.Zone != nil {
		if _, err := LookZone(*c.Zone, nil); err != nil {
			return err
		}
	}

	return nil
}

// LookZone is the zone named, or fallback when none is named (nil: UTC). A name that is not an IANA zone is
// invalid.
func LookZone(name string, fallback *time.Location) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		if fallback == nil {
			return time.UTC, nil
		}

		return fallback, nil
	}

	if len(name) > lookZoneMax || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
		return nil, fmt.Errorf("%w: %q is not a time zone, such as Asia/Ho_Chi_Minh", ErrInvalid, name)
	}

	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %q is not a time zone, such as Asia/Ho_Chi_Minh", ErrInvalid, name)
	}

	return loc, nil
}

func putLookAround(ctx context.Context, q *store.Queries, now int64, l LookAround) error {
	since := int64(0)
	if !l.Since.IsZero() {
		since = l.Since.UnixMilli()
	}

	if err := q.PutBotLookAround(ctx, store.PutBotLookAroundParams{
		BotID: l.Bot, Enabled: boolInt(l.On), EveryHours: int64(l.Every), Focus: l.Focus, Zone: l.Zone, Since: since,
		StoppedReason: l.StoppedReason, Now: now,
	}); err != nil {
		return fmt.Errorf("saving the look around of bot %s: %w", l.Bot, err)
	}

	return nil
}

// LookRun is one look.
type LookRun struct {
	ID  string
	Bot string
	// Slot is the slot it is the look of; zero for a look started by hand.
	Slot      time.Time
	StartedBy string
	State     string
	// Facts is how many things it found waiting, Suggested how many suggestions it kept, Model the model that
	// answered.
	Facts     int
	Suggested int
	Model     string
	Error     string
	HeldUntil time.Time
	// Interrupted: the control plane stopped while it ran.
	Interrupted bool
	Alerted     bool
	StartedAt   time.Time
	EndedAt     time.Time
}

func lookRunOf(r store.LookRun) LookRun {
	l := LookRun{
		ID: r.ID, Bot: r.BotID, StartedBy: r.StartedBy, State: r.State, Facts: int(r.Facts),
		Suggested: int(r.Suggested), Model: r.Model, Error: r.Error, Interrupted: r.Interrupted == 1,
		Alerted: r.Alerted == 1, StartedAt: time.UnixMilli(r.StartedAt).UTC(),
	}
	if r.Slot.Valid {
		l.Slot = time.UnixMilli(r.Slot.Int64).UTC()
	}

	if r.HeldUntil.Valid {
		l.HeldUntil = time.UnixMilli(r.HeldUntil.Int64).UTC()
	}

	if r.EndedAt.Valid {
		l.EndedAt = time.UnixMilli(r.EndedAt.Int64).UTC()
	}

	return l
}

// StartLook records a look of the Bot starting: of slot, or by hand when slot is zero. A look of the Bot that
// still runs is a conflict.
func (s *Service) StartLook(ctx context.Context, bot string, slot time.Time, by string) (LookRun, error) {
	var out LookRun

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		if _, err := q.GetBot(ctx, bot); err != nil {
			return notFound(err, "bot", bot)
		}

		running, err := q.ListRunningLookRuns(ctx)
		if err != nil {
			return fmt.Errorf("reading the looks that run: %w", err)
		}

		for _, r := range running {
			if r.BotID == bot {
				return fmt.Errorf("%w: bot %s is looking around already (%s)", ErrConflict, bot, r.ID)
			}
		}

		at := sql.NullInt64{}
		if !slot.IsZero() {
			at = sql.NullInt64{Int64: slot.UnixMilli(), Valid: true}
		}

		id := s.newID("lka")
		if err := q.InsertLookRun(ctx, store.InsertLookRunParams{
			ID: id, BotID: bot, Slot: at, StartedBy: by, Now: now,
		}); err != nil {
			return fmt.Errorf("recording the look of bot %s: %w", bot, err)
		}

		row, err := q.GetLookRun(ctx, id)
		if err != nil {
			return fmt.Errorf("reading the look %s: %w", id, err)
		}

		out = lookRunOf(row)

		return nil
	})
	if err != nil {
		return LookRun{}, err
	}

	return out, nil
}

// LookEnd is how a look ended.
type LookEnd struct {
	State       string
	Facts       int
	Suggested   int
	Model       string
	Error       string
	HeldUntil   time.Time
	Interrupted bool
}

// LookEnded is a look that ended, and what its end did to the Bot's setting.
type LookEnded struct {
	Run LookRun
	// Failures is the failures in a row it ends with; Alert says the owner is to be told of them now, once a
	// streak, and Stopped that they turned the look off.
	Failures int
	Alert    bool
	Stopped  bool
}

// LookAlertAfter is the failures in a row after which the owner is told, once a streak, and LookStopAfter those
// that turn the look off: a Routine's (routinestore.RoutineAlertAfter, RoutinePauseAfter), the latter Orca's too
// (LOOK_FAILURES_TO_TURN_OFF, bot-look-around-failures.ts:7-8).
const (
	LookAlertAfter = routinestore.RoutineAlertAfter
	LookStopAfter  = routinestore.RoutinePauseAfter
)

// EndLook records a look's end, once: a look that ended already is a conflict. A failure counts the failures in a
// row; a held or interrupted look and a success are none (Orca, bot-look-around-failures.ts:18-20). At
// LookStopAfter the look is turned off with the reason.
func (s *Service) EndLook(ctx context.Context, id string, end LookEnd) (LookEnded, error) {
	switch end.State {
	case LookSucceeded, LookFailed, LookHeld:
	default:
		return LookEnded{}, fmt.Errorf("%w: a look ends succeeded, failed or held, not %q", ErrInvalid, end.State)
	}

	if end.State == LookHeld && end.HeldUntil.IsZero() {
		return LookEnded{}, fmt.Errorf("%w: a held look says until when", ErrInvalid)
	}

	var out LookEnded

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		row, err := q.GetLookRun(ctx, id)
		if err != nil {
			return notFound(err, "look", id)
		}

		failures := 0

		alerted := false
		if end.State == LookFailed && !end.Interrupted {
			failures, alerted, err = lookFailuresBefore(ctx, q, row)
			if err != nil {
				return err
			}

			failures++
		}

		out.Failures = failures
		out.Alert = failures >= LookAlertAfter && !alerted && failures < LookStopAfter
		out.Stopped = failures >= LookStopAfter

		held := sql.NullInt64{}
		if end.State == LookHeld {
			held = sql.NullInt64{Int64: end.HeldUntil.UnixMilli(), Valid: true}
		}

		n, err := q.EndLookRun(ctx, store.EndLookRunParams{
			State: end.State, Facts: int64(end.Facts), Model: end.Model, Suggested: int64(end.Suggested),
			Error: truncateRunes(end.Error, 2000), HeldUntil: held, Interrupted: boolInt(end.Interrupted),
			Alerted: boolInt(out.Alert || alerted || out.Stopped), Now: nullInt64(now), ID: id,
		})
		if err != nil {
			return fmt.Errorf("ending the look %s: %w", id, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: the look %s ended already", ErrConflict, id)
		}

		if out.Stopped {
			cur, err := lookAroundTx(ctx, q, row.BotID)
			if err != nil {
				return err
			}

			cur.On = false
			cur.StoppedReason = truncateRunes(fmt.Sprintf("it failed %d times in a row; the last: %s", failures,
				end.Error), 2000)

			if err := putLookAround(ctx, q, now, cur); err != nil {
				return err
			}
		}

		ended, err := q.GetLookRun(ctx, id)
		if err != nil {
			return fmt.Errorf("reading the look %s: %w", id, err)
		}

		out.Run = lookRunOf(ended)

		return nil
	})
	if err != nil {
		return LookEnded{}, err
	}

	return out, nil
}

// lookFailuresBefore counts the failed looks of the Bot before this one, back to its last success or to when the owner
// last turned its look on, and whether the owner was told of them; held and interrupted looks are skipped. Turning
// it on starts a new streak, its notice included, as switching a paused Routine on leaves its failures and its last
// alert at zero (routinestore switchRoutine, routinestore.go:993-1001).
func lookFailuresBefore(ctx context.Context, q *store.Queries, this store.LookRun) (int, bool, error) {
	setting, err := lookAroundTx(ctx, q, this.BotID)
	if err != nil {
		return 0, false, err
	}

	runs, err := q.ListLookRunsOfBot(ctx, store.ListLookRunsOfBotParams{BotID: this.BotID, Limit: LookStopAfter * 4})
	if err != nil {
		return 0, false, fmt.Errorf("reading the looks of bot %s: %w", this.BotID, err)
	}

	failed, alerted := 0, false

	for _, r := range runs {
		if r.ID == this.ID || r.State == LookRunning || r.State == LookHeld || r.Interrupted == 1 {
			continue
		}

		if r.State != LookFailed || time.UnixMilli(r.StartedAt).Before(setting.Since) {
			break
		}

		failed++
		alerted = alerted || r.Alerted == 1
	}

	return failed, alerted, nil
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}

	return string([]rune(s)[:n])
}

// LookRuns returns a Bot's looks, the newest first, at most limit.
func (s *Service) LookRuns(ctx context.Context, bot string, limit int) ([]LookRun, error) {
	rows, err := s.read().ListLookRunsOfBot(ctx, store.ListLookRunsOfBotParams{BotID: bot, Limit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("reading the looks of bot %s: %w", bot, err)
	}

	out := make([]LookRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, lookRunOf(r))
	}

	return out, nil
}

// LookRunsSince returns a Bot's looks started at or after since, the oldest first.
func (s *Service) LookRunsSince(ctx context.Context, bot string, since time.Time) ([]LookRun, error) {
	rows, err := s.read().ListLookRunsOfBotSince(ctx, store.ListLookRunsOfBotSinceParams{
		BotID: bot, Since: since.UnixMilli(),
	})
	if err != nil {
		return nil, fmt.Errorf("reading the looks of bot %s: %w", bot, err)
	}

	out := make([]LookRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, lookRunOf(r))
	}

	return out, nil
}

// RunningLooks returns the looks that run, as the control plane recorded them.
func (s *Service) RunningLooks(ctx context.Context) ([]LookRun, error) {
	rows, err := s.read().ListRunningLookRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the looks that run: %w", err)
	}

	out := make([]LookRun, 0, len(rows))
	for _, r := range rows {
		out = append(out, lookRunOf(r))
	}

	return out, nil
}

// PruneLooks removes the looks that ended longer ago than they are kept.
func (s *Service) PruneLooks(ctx context.Context) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.PruneLookRuns(ctx, now-lookRunsKeptFor.Milliseconds()); err != nil {
			return fmt.Errorf("removing old looks: %w", err)
		}

		return nil
	})
}

// LookSuggestion is one next step a look suggests: its title and the notes that hold why, what to ask the Bot and
// the evidence.
type LookSuggestion = inboxstore.LookSuggestion

// PostLookSuggestions writes a look's suggestions to the owner's Inbox as items from its Bot
// (inboxstore.Suggest): kept when still listed, never again when he dropped one lately, at most
// inboxstore.LookSuggestionsMax. A look that succeeded also closes the Bot's proposals it did not repeat.
func (s *Service) PostLookSuggestions(ctx context.Context, bot, look string, sugs []LookSuggestion, replace bool,
) (inboxstore.Suggested, error) {
	return s.inbox.Suggest(ctx, bot, look, sugs, replace)
}

// LookHistory returns the titles of the Bot's look items still listed, and those the owner dropped lately, for the
// next look's prompt (Orca, bot-look-around-prompt.ts:49-59).
func (s *Service) LookHistory(ctx context.Context, bot string) (listed, dropped []string, err error) {
	return s.inbox.LookHistory(ctx, bot)
}

// LookRole and LookKind are the role and the Task kind whose chain a look asks (issue #1811, Design 2): the
// explorer, cheap and told to change nothing (#1336), never the Bot's own model.
const (
	LookRole = "explorer"
	LookKind = "quick"
)

// LookModels returns the gateway's names of the models of the explorer role's chain, in its order: each entry the
// gateway serves (gatewayBotModel); an entry it does not is left out.
func (s *Service) LookModels(ctx context.Context) ([]string, error) {
	q := s.read()

	chain, err := profilestore.RoleChainTx(ctx, q, LookRole, LookKind)
	if err != nil {
		return nil, fmt.Errorf("reading the %s chain: %w", LookRole, err)
	}

	out := make([]string, 0, len(chain))

	for _, e := range chain {
		name, err := gatewayBotModel(ctx, q, e.Provider, e.Model)
		if err != nil {
			continue
		}

		out = append(out, name)
	}

	return out, nil
}
