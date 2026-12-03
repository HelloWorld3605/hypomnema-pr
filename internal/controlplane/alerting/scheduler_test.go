package alerting_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
)

// Scenario: three sources: one switched on and read every minute, one registered but switched off, one switched on
// in the store that no code registers. For ten minutes, the first is read once a minute on the dot of its turn, each
// read told when the last began; the others are never read.
func TestTheSchedulerReadsTheSwitchedOnSourcesOnTheirInterval(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		on := &fakeSource{name: "aws-cost"}
		off := &fakeSource{name: "servers"}
		w.switchOn(on.name)
		w.switchOn("kubernetes")

		stop := w.runToOwner(registration{on, alerting.Timing{Every: time.Minute}},
			registration{off, alerting.Timing{Every: alerting.BaseInterval}})
		defer stop()

		w.at(10 * time.Minute)

		reads := on.readTimes()
		require.Len(t, reads, 10)

		for i := 1; i < len(reads); i++ {
			assert.Equal(t, time.Minute, reads[i].Sub(reads[i-1]))
		}

		assert.Zero(t, reads[0].Sub(w.start)%alerting.BaseInterval, "reads fall on the ticks")
		assert.Empty(t, off.readTimes())

		on.mu.Lock()
		assert.True(t, on.sinces[0].IsZero())

		for i, since := range on.sinces[1:] {
			assert.Equal(t, reads[i].UTC(), since.UTC(), "each read asks from the start of the last")
		}
		on.mu.Unlock()

		source, err := w.store.GetSource(t.Context(), off.name)
		require.Error(t, err, "a source switched off leaves no row")
		assert.Empty(t, source.Name)
	})
}

// Scenario: the server stops while a source is being read. The read sees its context end, and the scheduler
// returns only once the read has returned.
func TestTheSchedulerStopsOnShutdown(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		slow := &fakeSource{name: "aws-cost", hold: 5 * time.Second}
		w.switchOn(slow.name)

		registry := alerting.NewRegistry()
		require.NoError(t, registry.Register(slow, alerting.Timing{Every: alerting.BaseInterval}))

		a := alerting.New(alerting.Config{Store: w.store, Registry: registry})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})

		go func() {
			defer close(done)

			a.Run(ctx)
		}()

		w.at(15 * time.Second)
		require.Len(t, slow.readTimes(), 1)

		cancel()
		w.at(16 * time.Second)
		select {
		case <-done:
			t.Fatal("the scheduler returned while a read was under way")
		default:
		}

		w.at(25 * time.Second)
		select {
		case <-done:
		default:
			t.Fatal("the scheduler did not return after its read did")
		}

		slow.mu.Lock()
		require.ErrorIs(t, slow.ended, context.Canceled)
		slow.mu.Unlock()
		assert.Len(t, slow.readTimes(), 1, "nothing is read after the stop")
	})
}

// Scenario: with no source switched on, three of its hourly turns go by and nothing is read, written or told.
func TestNothingRunsWithNoSourceSwitchedOn(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityCritical))
		require.NoError(t, w.store.SetSource(t.Context(), alertingstore.SourceSettings{Name: cost.name}))

		stop := w.runToOwner(registration{cost, alerting.Timing{Every: time.Hour}})
		defer stop()

		w.at(3 * time.Hour)

		assert.Empty(t, cost.readTimes())
		assert.Empty(t, w.recent(""))
		assert.Empty(t, w.owner.titles())

		source, err := w.store.GetSource(t.Context(), cost.name)
		require.NoError(t, err)
		assert.Nil(t, source.LastCollectedAt)
	})
}

// Scenario: a source that fails to read leaves its firing finding firing and untold as resolved, and its next read
// still asks from the last read that succeeded (decision 8 of #1757: missing is never zero).
func TestAFailedReadChangesNothing(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		cost.set(ec2(alerting.SeverityWarning))
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, every10s(alerting.Timing{})})
		defer stop()

		w.at(15 * time.Second)
		cost.set()
		cost.fail(errors.New("Cost Explorer: throttled"))
		w.at(5 * time.Minute)

		open := w.open(cost.name)
		require.Len(t, open, 1)
		assert.Equal(t, alertingstore.StateFiring, open[0].State)
		assert.Equal(t, []string{"Warning: Amazon EC2 costs more"}, w.owner.titles())

		cost.mu.Lock()
		last := cost.sinces[len(cost.sinces)-1]
		cost.mu.Unlock()
		assert.Equal(t, w.start.Add(10*time.Second).UTC(), last.UTC())
	})
}

// Scenario: a source reads one account at a time, and says so in each read's Scope. Account A's finding fires; the
// source then reads account B and finds nothing there. A's finding is left firing and is never told as resolved,
// while B's reads judge B's findings only; B's finding resolves when B's read stops finding it.
func TestAReadJudgesOnlyTheFindingsOfItsScope(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		inA := ec2(alerting.SeverityWarning)
		inA.Subject = "A/Amazon EC2"
		cost.covers(map[string]string{"account": "A"})
		cost.set(inA)
		w.switchOn(cost.name)

		stop := w.runToOwner(registration{cost, every10s(alerting.Timing{})})
		defer stop()

		w.at(15 * time.Second)
		open := w.open(cost.name)
		require.Len(t, open, 1)
		assert.Equal(t, "A", open[0].Labels["account"], "a finding is given its read's scope")

		inB := ec2(alerting.SeverityWarning)
		inB.Subject = "B/Amazon EC2"
		cost.covers(map[string]string{"account": "B"})
		cost.set(inB)
		w.at(25 * time.Second)
		require.Len(t, w.open(cost.name), 2, "B's read leaves A's finding open")

		cost.set()
		w.at(35 * time.Second)
		open = w.open(cost.name)
		require.Len(t, open, 1)
		assert.Equal(t, "A/Amazon EC2", open[0].Subject, "B's empty read resolves B's finding only")
		assert.Equal(t, []string{
			"Warning: Amazon EC2 costs more", "Warning: Amazon EC2 costs more", "Resolved (was Warning): Amazon EC2 costs more",
		}, w.owner.titles())
	})
}

// Scenario: the owner's card is set for the findings labeled team=infra, and a second card for team=data. An infra
// finding fires: the infra card sends one card, through the main Bot's Channels in no chat, with its text written by
// the template from the finding; the data card sends none.
func TestAMatchingDestinationSendsOneCard(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		cost := &fakeSource{name: "aws-cost"}
		infra := ec2(alerting.SeverityCritical)
		infra.Labels = map[string]string{"team": "infra", "account": "891762599330"}
		infra.Blocks = []alerting.Block{
			{Kind: alerting.BlockText, Text: "Daily cost rose for 3 days."},
			{Kind: alerting.BlockTable, Headers: []string{"day", "USD"}, Rows: [][]string{
				{"2026-12-01", "38.10"}, {"2026-12-02", "41.20"},
			}},
			{Kind: alerting.BlockLink, URL: "https://console.aws.amazon.com/cost-management/", Name: "Cost Explorer"},
			{Kind: alerting.BlockFile, Name: "costs.csv", Content: "day,usd\n2026-12-02,41.20\n"},
		}
		cost.set(infra)
		w.switchOn(cost.name)

		data := &channelsSink{}
		stop := w.run([]alerting.Destination{
			alerting.NewOwnerCard(w.owner, mainBot, map[string]string{"team": "infra"}),
			alerting.NewOwnerCard(data, mainBot, map[string]string{"team": "data"}),
		}, registration{cost, every10s(alerting.Timing{})})
		defer stop()

		w.at(15 * time.Second)

		assert.Empty(t, data.sent())
		assert.Equal(t, []sentCard{{
			bot: mainBot, chatID: "", title: "Critical: Amazon EC2 costs more",
			text: "**critical** · aws-cost · daily-rise\n" +
				"Subject: Amazon EC2\n" +
				"Since 2000-01-01 00:00 UTC\n" +
				"\n" +
				"Daily cost rose for 3 days.\n" +
				"\n" +
				"| day | USD |\n" +
				"| --- | --- |\n" +
				"| 2026-12-01 | 38.10 |\n" +
				"| 2026-12-02 | 41.20 |\n" +
				"\n" +
				"[Cost Explorer](https://console.aws.amazon.com/cost-management/)\n" +
				"\n" +
				"File: costs.csv\n" +
				"\n" +
				"Labels: account=891762599330 team=infra",
		}}, w.owner.sent())
	})
}

func TestARegistryRefusesWhatItCannotSchedule(t *testing.T) {
	t.Parallel()

	r := alerting.NewRegistry()
	require.NoError(t, r.Register(&fakeSource{name: "aws-cost"}, alerting.Timing{Every: time.Hour}))

	for name, c := range map[string]struct {
		source alerting.Source
		timing alerting.Timing
	}{
		"a second source of one name": {&fakeSource{name: "aws-cost"}, alerting.Timing{Every: time.Hour}},
		"a source without a name":     {&fakeSource{}, alerting.Timing{Every: time.Hour}},
		"no interval":                 {&fakeSource{name: "servers"}, alerting.Timing{}},
		"an interval between ticks":   {&fakeSource{name: "servers"}, alerting.Timing{Every: 15 * time.Second}},
		"a negative for":              {&fakeSource{name: "servers"}, alerting.Timing{Every: time.Minute, For: -1}},
	} {
		assert.Error(t, r.Register(c.source, c.timing), name)
	}
}
