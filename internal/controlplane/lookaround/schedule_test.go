package lookaround

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The schedule of a look (issue #1811): its local hours, nothing at night, a look by hand standing in, a slot
// missed while the control plane was down caught up once that day, a used-up limit holding it.

var hanoi = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		panic(err)
	}

	return loc
}()

func at(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, hanoi) }

var on = orchestration.LookAround{Bot: orchestration.DefaultBotID, On: true, Every: orchestration.LookEvery4h}

func ran(start time.Time, state string) orchestration.LookRun {
	return orchestration.LookRun{StartedAt: start, State: state}
}

func TestALookIsDueAtItsLocalHoursAndNeverAtNight(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []int{8, 12, 16, 20}, Hours(orchestration.LookEvery4h))
	assert.Equal(t, []int{8, 10, 12, 14, 16, 18, 20}, Hours(orchestration.LookEvery2h))

	for _, c := range []struct {
		name string
		s    orchestration.LookAround
		now  time.Time
		slot time.Time
	}{
		{"before the first", on, at(4, 7, 59), time.Time{}},
		{"the first", on, at(4, 8, 0), at(4, 8, 0)},
		{"between slots, the last one owed", on, at(4, 9, 30), at(4, 8, 0)},
		{"every 2 hours", withEvery(on, 2), at(4, 10, 1), at(4, 10, 0)},
		{"every 4 hours has no 10 o'clock", on, at(4, 10, 1), at(4, 8, 0)},
		{"the last of the day", on, at(4, 23, 0), at(4, 20, 0)},
		{"after midnight, yesterday's is never caught up", on, at(5, 3, 0), time.Time{}},
		{"off", orchestration.LookAround{Every: 4}, at(4, 12, 0), time.Time{}},
		{"turned on after the slot", withSince(on, at(4, 12, 30)), at(4, 13, 0), time.Time{}},
		{"turned on before the slot", withSince(on, at(4, 11, 0)), at(4, 13, 0), at(4, 12, 0)},
	} {
		slot, due := Due(c.s, hanoi, nil, c.now)
		assert.Equal(t, !c.slot.IsZero(), due, c.name)
		assert.True(t, slot.Equal(c.slot), "%s: %s", c.name, slot)
	}

	// The same slots are UTC's 8 to 20 in another zone: the zone decides.
	slot, due := Due(on, time.UTC, nil, time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC))
	assert.False(t, due, "1 AM in UTC is 8 AM in Hanoi, but this setting reads UTC")
	assert.True(t, slot.IsZero())
}

func withEvery(s orchestration.LookAround, every int) orchestration.LookAround {
	s.Every = every

	return s
}

func withSince(s orchestration.LookAround, since time.Time) orchestration.LookAround {
	s.Since = since

	return s
}

func TestALookByHandWithinAnHourStandsInForTheSlot(t *testing.T) {
	t.Parallel()

	byHand := []orchestration.LookRun{ran(at(4, 11, 15), orchestration.LookSucceeded)}
	_, due := Due(on, hanoi, byHand, at(4, 12, 0))
	assert.False(t, due, "a look 45 minutes before noon stands in for it")

	early := []orchestration.LookRun{ran(at(4, 10, 30), orchestration.LookSucceeded)}
	_, due = Due(on, hanoi, early, at(4, 12, 0))
	assert.True(t, due, "90 minutes before is too early")

	failed := []orchestration.LookRun{ran(at(4, 11, 15), orchestration.LookFailed)}
	_, due = Due(on, hanoi, failed, at(4, 12, 0))
	assert.False(t, due, "a failed look stands in too: the next slot tries again")
}

func TestAMissedSlotIsCaughtUpOnceTheSameDay(t *testing.T) {
	t.Parallel()

	// The control plane was down from 11:00 to 14:30: noon is owed.
	slot, due := Due(on, hanoi, []orchestration.LookRun{ran(at(4, 8, 0), orchestration.LookSucceeded)}, at(4, 14, 30))
	assert.True(t, due)
	assert.True(t, slot.Equal(at(4, 12, 0)))

	caught := []orchestration.LookRun{
		ran(at(4, 8, 0), orchestration.LookSucceeded), ran(at(4, 14, 30), orchestration.LookSucceeded),
	}
	_, due = Due(on, hanoi, caught, at(4, 15, 0))
	assert.False(t, due, "once")

	slot, due = Due(on, hanoi, caught, at(4, 16, 0))
	assert.True(t, due, "the next slot is its own")
	assert.True(t, slot.Equal(at(4, 16, 0)))

	// A restart cut the noon look: it is caught up once, and a second cut takes the slot.
	cut := orchestration.LookRun{StartedAt: at(4, 12, 0), State: orchestration.LookFailed, Interrupted: true}
	_, due = Due(on, hanoi, []orchestration.LookRun{cut}, at(4, 12, 10))
	assert.True(t, due, "a look a restart cut leaves its slot owed")

	cutAgain := cut
	cutAgain.StartedAt = at(4, 12, 10)
	_, due = Due(on, hanoi, []orchestration.LookRun{cut, cutAgain}, at(4, 12, 20))
	assert.False(t, due, "caught up once")
}

func TestAUsedUpLimitHoldsTheLooksThenCatchesUpTheSlotOwed(t *testing.T) {
	t.Parallel()

	held := orchestration.LookRun{
		StartedAt: at(4, 12, 0), State: orchestration.LookHeld, HeldUntil: at(4, 13, 0),
	}
	runs := []orchestration.LookRun{held}

	_, due := Due(on, hanoi, runs, at(4, 12, 30))
	assert.False(t, due, "held")

	slot, due := Due(on, hanoi, runs, at(4, 13, 0))
	assert.True(t, due, "at its end the noon slot is still owed")
	assert.True(t, slot.Equal(at(4, 12, 0)))
	assert.True(t, Next(on, hanoi, runs, at(4, 12, 30)).Equal(at(4, 13, 0)), "the next look is the catch-up")

	lifted := append(runs, ran(at(4, 13, 0), orchestration.LookSucceeded))
	assert.True(t, HeldUntil(lifted).IsZero(), "a look that succeeded lifts it")

	assert.True(t, Next(on, hanoi, lifted, at(4, 13, 5)).Equal(at(4, 16, 0)))
	assert.True(t, Next(on, hanoi, lifted, at(4, 21, 0)).Equal(at(4, 21, 0)), "8 PM is owed: now")

	evening := append(lifted, ran(at(4, 20, 0), orchestration.LookSucceeded))
	assert.True(t, Next(on, hanoi, evening, at(4, 21, 0)).Equal(at(5, 8, 0)), "the night is skipped")
	assert.True(t, Next(orchestration.LookAround{}, hanoi, nil, at(4, 9, 0)).IsZero(), "off: none")
}
