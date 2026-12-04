package lookaround

import (
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The schedule of a look (issue #1811), Orca's (src/main/bots/bot-look-around-schedule.ts and
// bot-background-run-history.ts, read at e44bfec62d6).

// RecentWithin is how soon before a slot a look stands in for it, as a look the owner started by hand does (Orca's
// LOOK_RECENT_MS, bot-look-around-schedule.ts:16-17).
const RecentWithin = time.Hour

// HoldUnknown is how long a used-up limit holds the scheduled looks when its reset is not known (Orca's
// USAGE_LIMIT_UNKNOWN_RESET_HOLD_MS, bot-look-around-failures.ts:31-32).
const HoldUnknown = time.Hour

// firstHour and lastHour bound a day's looks: none at night (Orca, bot-look-around.ts:25-31).
const (
	firstHour = 8
	lastHour  = 20
)

// Hours are the local hours a preset looks at: every 4 hours 8, 12, 16 and 20, every 2 hours 8 to 20 (Orca's
// LOOK_AROUND_EVERY, bot-look-around.ts:26-31).
func Hours(every int) []int {
	if every != orchestration.LookEvery2h {
		every = orchestration.LookEvery4h
	}

	var out []int
	for h := firstHour; h <= lastHour; h += every {
		out = append(out, h)
	}

	return out
}

// startOfDay is the start of t's day in loc.
func startOfDay(t time.Time, loc *time.Location) time.Time {
	l := t.In(loc)

	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, loc)
}

// slotsOf are the slots of t's day in loc.
func slotsOf(t time.Time, every int, loc *time.Location) []time.Time {
	day := startOfDay(t, loc)
	hours := Hours(every)
	out := make([]time.Time, 0, len(hours))

	for _, h := range hours {
		out = append(out, time.Date(day.Year(), day.Month(), day.Day(), h, 0, 0, 0, loc))
	}

	return out
}

// missed says a look never used its slot up: a used-up limit held it, or a restart cut it short (Orca's
// missedRun, bot-background-run-history.ts:47-50, whose host sleep is a restart here).
func missed(r orchestration.LookRun) bool {
	return r.State == orchestration.LookHeld || r.Interrupted
}

// lastStarted is when the last look that was not missed started; zero when none was (Orca's lastRunStartedAt).
func lastStarted(runs []orchestration.LookRun) time.Time {
	for i := len(runs) - 1; i >= 0; i-- {
		if !missed(runs[i]) {
			return runs[i].StartedAt
		}
	}

	return time.Time{}
}

// slotTaken says a slot had its look: one that was not missed started at or after it, or a restart cut two
// short, so it is caught up once (Orca's slotTaken retries a slept run without end; the Routine scheduler's
// Interrupted gives a cut run one catch-up, issue #1170).
func slotTaken(runs []orchestration.LookRun, slot time.Time) bool {
	cut := 0

	for _, r := range runs {
		if r.StartedAt.Before(slot) {
			continue
		}

		switch {
		case r.Interrupted:
			cut++
		case r.State != orchestration.LookHeld:
			return true
		}
	}

	return cut >= 2
}

// HeldUntil is the end of the used-up limit the last look that was held waits for; zero when none holds. Only a
// later look that succeeded lifts it (Orca's usageLimitedUntil, bot-look-around-failures.ts:34-48).
func HeldUntil(runs []orchestration.LookRun) time.Time {
	for i := len(runs) - 1; i >= 0; i-- {
		switch runs[i].State {
		case orchestration.LookHeld:
			return runs[i].HeldUntil
		case orchestration.LookSucceeded:
			return time.Time{}
		}
	}

	return time.Time{}
}

// Due returns the slot whose look is due at now, and whether one is: the latest slot of today at or before now, in
// loc, not before the setting was turned on, not while a used-up limit holds, not within RecentWithin after a look
// started, and not taken (Orca's lookAroundDueAt, bot-look-around-schedule.ts:23-51). A slot missed while the
// control plane was down is so caught up once, the same day, until the next slot; a slot of an earlier day never is.
// runs are the Bot's looks from before today's first slot, the oldest first.
func Due(s orchestration.LookAround, loc *time.Location, runs []orchestration.LookRun, now time.Time,
) (time.Time, bool) {
	if !s.On {
		return time.Time{}, false
	}

	var slot time.Time

	for _, at := range slotsOf(now, s.Every, loc) {
		if !at.After(now) {
			slot = at
		}
	}

	switch {
	case slot.IsZero(),
		slot.Before(s.Since),
		now.Before(HeldUntil(runs)),
		slot.Sub(lastStarted(runs)) < RecentWithin,
		slotTaken(runs, slot):
		return time.Time{}, false
	}

	return slot, true
}

// Next returns when the next look starts, as Due will see it with the looks that are known now; zero when it is
// off. A used-up limit's end catches up the slot still owed that day (Orca's lookAroundNextAt,
// bot-look-around-schedule.ts:53-87).
func Next(s orchestration.LookAround, loc *time.Location, runs []orchestration.LookRun, now time.Time) time.Time {
	if !s.On {
		return time.Time{}
	}

	if _, due := Due(s, loc, runs, now); due {
		return now
	}

	candidates := []time.Time{}
	if held := HeldUntil(runs); held.After(now) {
		candidates = append(candidates, held)
	}

	for day := range 3 {
		candidates = append(candidates, slotsOf(now.AddDate(0, 0, day), s.Every, loc)...)
	}

	var next time.Time

	for _, at := range candidates {
		if !at.After(now) {
			continue
		}

		if _, due := Due(s, loc, runs, at); due && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}

	return next
}
