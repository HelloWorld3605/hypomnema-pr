package alerting_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
)

// Scenario: a cost rise is seen on every read of a source whose rule holds a finding for a minute. It stays pending,
// and the owner is told nothing, until it has been seen for that minute; then it fires and he is told once. A blip
// seen on one read only resolves untold.
func TestForHoldsAFindingBack(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		blip := ec2(alerting.SeverityWarning)
		blip.Subject, blip.Title = "AWS Lambda", "AWS Lambda costs more"
		cost.set(ec2(alerting.SeverityWarning), blip)
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, every10s(alerting.Timing{For: time.Minute})})
		defer stop()

		w.at(15 * time.Second) // read at 10 s: both open pending
		require.Len(t, w.open(cost.name), 2)

		for _, f := range w.open(cost.name) {
			assert.Equal(t, alertingstore.StatePending, f.State)
		}

		cost.set(ec2(alerting.SeverityWarning))
		w.at(65 * time.Second) // read at 60 s: seen for 50 s
		open := w.open(cost.name)
		require.Len(t, open, 1)
		assert.Equal(t, alertingstore.StatePending, open[0].State)
		assert.Empty(t, w.owner.titles())

		w.at(75 * time.Second) // read at 70 s: seen for a minute
		assert.Equal(t, alertingstore.StateFiring, w.open(cost.name)[0].State)
		assert.Equal(t, []string{"Warning: Amazon EC2 costs more"}, w.owner.titles())

		w.at(5 * time.Minute)
		assert.Len(t, w.owner.titles(), 1, "firing on, it is not told again before the resend delay")

		for _, f := range w.recent(cost.name) {
			if f.Subject == "AWS Lambda" {
				assert.Equal(t, alertingstore.StateResolved, f.State)
				assert.Nil(t, f.NotifiedAt, "a pending finding resolves untold")
			}
		}
	})
}

// Scenario: a firing finding whose condition stops holding keeps firing, recovering, for its rule's minute. Seen
// again meanwhile, it fires on and nobody is told again; gone for the whole minute, it resolves and the owner is
// told once.
func TestKeepFiringForKeepsAFindingFiring(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityWarning))
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, every10s(alerting.Timing{KeepFiringFor: time.Minute})})
		defer stop()

		w.at(15 * time.Second)
		require.Len(t, w.open(cost.name), 1)
		assert.Equal(t, alertingstore.StateFiring, w.open(cost.name)[0].State)
		assert.Equal(t, []string{"Warning: Amazon EC2 costs more"}, w.owner.titles())

		cost.set()
		w.at(25 * time.Second) // read at 20 s: gone
		assert.Equal(t, alertingstore.StateRecovering, w.open(cost.name)[0].State)

		cost.set(ec2(alerting.SeverityWarning))
		w.at(45 * time.Second) // read at 40 s: back within the minute
		assert.Equal(t, alertingstore.StateFiring, w.open(cost.name)[0].State)

		cost.set()
		w.at(55 * time.Second) // read at 50 s: gone again, recovering from 50 s
		assert.Equal(t, alertingstore.StateRecovering, w.open(cost.name)[0].State)

		w.at(105 * time.Second) // read at 100 s: gone for 50 s
		assert.Equal(t, alertingstore.StateRecovering, w.open(cost.name)[0].State)
		assert.Len(t, w.owner.titles(), 1, "recovering, and firing again, tell nothing")

		w.at(115 * time.Second) // read at 110 s: gone for a minute
		assert.Empty(t, w.open(cost.name))
		assert.Equal(t, []string{
			"Warning: Amazon EC2 costs more", "Resolved (was Warning): Amazon EC2 costs more",
		}, w.owner.titles())

		recent := w.recent(cost.name)
		require.Len(t, recent, 1, "one episode: seen again while recovering, it was the same finding")
		require.NotNil(t, recent[0].EndsAt)
		assert.Equal(t, w.start.Add(110*time.Second).UTC(), recent[0].EndsAt.UTC())
	})
}

// Scenario: a finding firing for a day is told again each time four hours have gone by since it was last told, at
// the first read after, and not between.
func TestAFiringFindingIsToldAgainAfterTheResendDelay(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityWarning))
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, alerting.Timing{Every: 10 * time.Minute}})
		defer stop()

		w.at(10 * time.Minute)
		reads := cost.readTimes()
		require.Len(t, reads, 1)
		first := reads[0].Sub(w.start)
		assert.Len(t, w.owner.titles(), 1)

		w.at(first + alerting.ResendDelay - time.Second)
		assert.Len(t, w.owner.titles(), 1, "not before the resend delay")

		w.at(first + alerting.ResendDelay + time.Second)
		assert.Equal(t, []string{"Warning: Amazon EC2 costs more", "Still Warning: Amazon EC2 costs more"},
			w.owner.titles())

		w.at(first + 2*alerting.ResendDelay - time.Second)
		assert.Len(t, w.owner.titles(), 2)

		w.at(first + 2*alerting.ResendDelay + time.Second)
		assert.Len(t, w.owner.titles(), 3)
	})
}

// Scenario: a source whose rule is told once per episode (Versus's "once per increase") keeps a finding firing for a
// day without telling it again; its escalation is still told at once.
func TestAFindingToldOncePerEpisodeIsNotRepeated(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityWarning))
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, alerting.Timing{Every: 10 * time.Minute, Repeat: alerting.NoRepeat}})
		defer stop()

		w.at(24 * time.Hour)
		assert.Equal(t, []string{"Warning: Amazon EC2 costs more"}, w.owner.titles(), "told once in a day")

		cost.set(ec2(alerting.SeverityCritical))
		w.at(24*time.Hour + 10*time.Minute)
		assert.Equal(t, []string{"Warning: Amazon EC2 costs more", "Now Critical: Amazon EC2 costs more"},
			w.owner.titles())
	})
}

// Scenario: a firing warning becomes critical and the owner is told at once, without waiting for the resend delay.
// Back to a warning, and critical again, it tells nothing more: the highest severity he was told is critical.
func TestAnEscalationIsToldAgain(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityWarning))
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, every10s(alerting.Timing{})})
		defer stop()

		w.at(15 * time.Second)
		cost.set(ec2(alerting.SeverityCritical))
		w.at(25 * time.Second)
		assert.Equal(t, []string{"Warning: Amazon EC2 costs more", "Now Critical: Amazon EC2 costs more"},
			w.owner.titles())

		cost.set(ec2(alerting.SeverityWarning))
		w.at(35 * time.Second)
		cost.set(ec2(alerting.SeverityCritical))
		w.at(45 * time.Second)
		assert.Len(t, w.owner.titles(), 2)

		open := w.open(cost.name)
		require.Len(t, open, 1)
		assert.Equal(t, alertingstore.SeverityCritical, open[0].NotifiedSeverity)
	})
}

// Scenario: a told finding resolves, and the owner is told so once, however long its source keeps finding nothing.
// Its condition holding again later is a new episode, told as new.
func TestAResolvedFindingIsToldOnce(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityCritical))
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, every10s(alerting.Timing{})})
		defer stop()

		w.at(15 * time.Second)
		cost.set()
		w.at(10 * time.Minute)
		assert.Equal(t, []string{
			"Critical: Amazon EC2 costs more", "Resolved (was Critical): Amazon EC2 costs more",
		}, w.owner.titles())

		cost.set(ec2(alerting.SeverityCritical))
		w.at(10*time.Minute + 15*time.Second)
		assert.Equal(t, []string{
			"Critical: Amazon EC2 costs more", "Resolved (was Critical): Amazon EC2 costs more",
			"Critical: Amazon EC2 costs more",
		}, w.owner.titles())
		assert.Len(t, w.recent(cost.name), 2)
	})
}

// Scenario: the control plane restarts while a finding fires, and again after it resolved. What was told is read
// back from the store: the restarted layer tells nothing that was told before the restart, and the resolve it sees
// is told once.
func TestARestartTellsNothingTwice(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityWarning))
		w.switchOn(cost.name)
		timing := every10s(alerting.Timing{})

		stop := w.runToOwner(registration{cost, timing})
		w.at(15 * time.Second)
		stop()
		assert.Len(t, w.owner.titles(), 1)

		before := w.owner
		w.owner = &channelsSink{}
		stop = w.runToOwner(registration{cost, timing})
		w.at(10 * time.Minute)
		assert.Empty(t, w.owner.titles(), "a finding told before the restart is not told again")
		assert.Len(t, before.titles(), 1)

		cost.set()
		w.at(10*time.Minute + 15*time.Second)
		stop()
		assert.Equal(t, []string{"Resolved (was Warning): Amazon EC2 costs more"}, w.owner.titles())

		w.owner = &channelsSink{}
		stop = w.runToOwner(registration{cost, timing})
		defer stop()

		w.at(20 * time.Minute)
		assert.Empty(t, w.owner.titles(), "a resolve told before the restart is not told again")

		recent := w.recent(cost.name)
		require.Len(t, recent, 1)
		assert.Equal(t, alertingstore.StateResolved, recent[0].State)
		assert.Equal(t, alertingstore.SeverityWarning, recent[0].NotifiedSeverity)
	})
}
