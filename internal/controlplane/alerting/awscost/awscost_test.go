package awscost_test

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting/awscost"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// The tests read through the SDK's real Cost Explorer client against a fake endpoint that answers in AWS's JSON from
// made-up bills, and keep what they read in the real alerting store over a migrated SQLite database. No AWS account
// is called: each real request costs $0.01.

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = t
}

func (c *fakeClock) advance(d time.Duration) { c.set(c.Now().Add(d)) }

// On 2026-12-03 the last complete day is 2026-12-01, two days back, and the first read covers the 30 days from
// 2026-11-02.
var (
	morning   = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	lastDay   = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	firstDay  = lastDay.AddDate(0, 0, -29)
	monthBack = lastDay.AddDate(0, 0, -39)
)

type world struct {
	t      *testing.T
	clock  *fakeClock
	store  *alertingstore.Store
	ce     *endpoint
	source *awscost.Source
	// connection is the Connection the source is set to, as the scheduler gives it to a read.
	connection string
}

func newWorld(t *testing.T) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	var ids atomic.Int64

	clock := &fakeClock{now: morning}
	store := alertingstore.New(db, clock, func(prefix string) string {
		return fmt.Sprintf("%s_%04d", prefix, ids.Add(1))
	}, func() {})
	ce := newEndpoint(t)

	w := &world{t: t, clock: clock, store: store, ce: ce, source: awscost.New(awscost.Config{
		Store: store, Accounts: bothAccounts, Client: awscost.CostExplorer(ce.URL), Clock: clock,
	})}
	w.connect(mainConn)

	return w
}

// connect switches the source on to read a Connection, as the owner will.
func (w *world) connect(connection string) {
	w.t.Helper()

	w.connection = connection

	require.NoError(w.t, w.store.SetSource(w.t.Context(), alertingstore.SourceSettings{
		Name: awscost.Name, Enabled: true, Connection: connection,
	}))
}

func (w *world) collectRaw() alerting.Collected {
	w.t.Helper()

	got, err := w.source.Collect(w.t.Context(), alerting.Read{Connection: w.connection})
	require.NoError(w.t, err)

	for _, f := range got.Findings {
		assert.Equal(w.t, got.Scope["account"], f.Labels["account"], "a finding is of the account read")
	}

	return got
}

func (w *world) collect() []alerting.Finding {
	w.t.Helper()

	got := w.collectRaw()
	require.NoError(w.t, got.Failed, "expected Cost Explorer read to succeed")

	return got.Findings
}

func (w *world) collectFailed() []alerting.Finding {
	w.t.Helper()

	got := w.collectRaw()
	require.Error(w.t, got.Failed, "expected Cost Explorer read to fail")

	return got.Findings
}

// costs returns an account's stored costs of the days from first to last.
func (w *world) costs(account string, first, last time.Time) []alertingstore.Cost {
	w.t.Helper()

	costs, err := w.store.Costs(w.t.Context(), "aws-cost:"+account, day(first), day(last))
	require.NoError(w.t, err)

	return costs
}

func (w *world) settings() alertingstore.Source {
	w.t.Helper()

	s, err := w.store.GetSource(w.t.Context(), awscost.Name)
	require.NoError(w.t, err)

	return s
}

func day(t time.Time) string { return t.Format(time.DateOnly) }

// days returns the distinct days of costs.
func days(costs []alertingstore.Cost) []string {
	var out []string
	for _, c := range costs {
		if !slices.Contains(out, c.Day) {
			out = append(out, c.Day)
		}
	}

	return out
}

// kinds returns each finding as its subject, rule and severity.
func kinds(found []alerting.Finding) []string {
	out := make([]string, 0, len(found))
	for _, f := range found {
		out = append(out, f.Subject+" "+f.Rule+" "+string(f.Severity))
	}

	slices.Sort(out)

	return out
}

// Scenario: the first read asks Cost Explorer once for the last 30 complete days, daily, by service and record type,
// with credits and refunds left out, and stores the answer; today and yesterday, not yet settled, are not asked.
func TestTheFirstReadAsksForThirtyDaysInOneRequest(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.ce.bill(mainAccount).daily(ec2, 10, monthBack, morning)

	assert.Empty(t, w.collect(), "a flat bill finds nothing")

	asked := w.ce.asked()
	require.Len(t, asked, 1, "one paid request")
	assert.Equal(t, day(firstDay), asked[0].TimePeriod.Start)
	assert.Equal(t, "2026-12-02", asked[0].TimePeriod.End, "the end is exclusive: the last day asked is 2026-12-01")
	assert.Equal(t, "DAILY", asked[0].Granularity)
	assert.Equal(t, []string{"UnblendedCost"}, asked[0].Metrics)
	require.Len(t, asked[0].GroupBy, 2)
	assert.Equal(t, "SERVICE", asked[0].GroupBy[0].Key)
	assert.Equal(t, "RECORD_TYPE", asked[0].GroupBy[1].Key)
	assert.JSONEq(t, leaveCreditsOutFilter, string(asked[0].Filter))
	assert.Equal(t, []string{mainAccount}, w.ce.accountsAsked(), "read with the Connection's session")

	stored := w.costs(mainAccount, monthBack, morning)
	require.Len(t, days(stored), 30)
	require.NotEmpty(t, stored)
	assert.Equal(t, day(firstDay), stored[0].Day)
	assert.Equal(t, day(lastDay), stored[len(stored)-1].Day)

	s := w.settings()
	assert.Equal(t, 1, s.PaidRequests)
	assert.Equal(t, "2026-12-03", s.PaidDay)
}

// Scenario: a later read the same day asks nothing, the stored days being reused; the next day it asks for the one
// new complete day only, and never for a stored day again.
func TestLaterReadsAskOnlyForTheLastCompleteDay(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.ce.bill(mainAccount).daily(ec2, 10, monthBack, morning.AddDate(0, 0, 5))

	w.collect()
	storedFirst := w.costs(mainAccount, firstDay, firstDay)
	require.Len(t, storedFirst, 1, "first day should be stored after initial collect")
	firstRead := storedFirst[0].ReadAt

	w.clock.advance(6 * time.Hour)
	w.collect()
	assert.Len(t, w.ce.asked(), 1, "the same day asks nothing more")

	w.clock.advance(18 * time.Hour)
	w.collect()

	asked := w.ce.asked()
	require.Len(t, asked, 2)
	assert.Equal(t, "2026-12-02", asked[1].TimePeriod.Start, "only the new complete day")
	assert.Equal(t, "2026-12-03", asked[1].TimePeriod.End)

	assert.Len(t, days(w.costs(mainAccount, monthBack, morning.AddDate(0, 0, 5))), 31)
	storedFirstAgain := w.costs(mainAccount, firstDay, firstDay)
	require.Len(t, storedFirstAgain, 1, "first day should remain stored")
	assert.Equal(t, firstRead, storedFirstAgain[0].ReadAt, "a stored day is not read again")
}

// Scenario: Cost Explorer's recorded answer comes in two pages. Both are asked, the second with the first's
// NextPageToken, and each is a paid request; the usage of a service's record types is summed, a fee and a
// recurring fee are stored as rows of their own. The second page is asked after midnight: it counts on the new
// day, and the count never goes back to the old one.
func TestTheRecordedAnswerIsReadPageByPage(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.clock.set(time.Date(2026, 12, 3, 23, 59, 30, 0, time.UTC))
	w.ce.replay = []string{recorded(t, "get_cost_and_usage_page1.json"), recorded(t, "get_cost_and_usage_page2.json")}
	w.ce.served = func(n int) {
		if n == 1 {
			w.clock.advance(time.Minute)
		}
	}

	assert.Empty(t, w.collect(), "three days are too few for any rule")

	asked := w.ce.asked()
	require.Len(t, asked, 2)
	assert.Empty(t, asked[0].NextPageToken)
	assert.Equal(t, "AAMA-EFRSURBSGlqMDYwOEp5NmFYK2tQ-page2", asked[1].NextPageToken)
	assert.Equal(t, asked[0].TimePeriod, asked[1].TimePeriod)

	got := map[string]float64{}
	for _, c := range w.costs(mainAccount, monthBack, morning) {
		got[c.Day+" "+c.Service] = c.Amount
	}

	assert.InDeltaMapValues(t, map[string]float64{
		"2026-11-29 " + ec2:                      41.2034567891,
		"2026-11-29 " + s3:                       1.25,
		"2026-11-29 Tax: Tax":                    0,
		"2026-11-30 " + ec2:                      42.5,
		"2026-11-30 " + s3:                       1.26,
		"2026-12-01 " + ec2:                      42.75,
		"2026-12-01 Fee: AWS Support (Business)": 100,
		"2026-12-01 SavingsPlanRecurringFee: Savings Plans for AWS Compute usage": 360,
	}, got, 1e-9)

	s := w.settings()
	assert.Equal(t, "2026-12-04", s.PaidDay, "the page asked after midnight counts on the new day")
	assert.Equal(t, 1, s.PaidRequests)
}

// Scenario: an answer of more than 20 pages stops at the 20th, each page counted: nothing of it is stored, and the
// read says why in its own finding. The same day nothing more is asked.
func TestTheCapOfTwentyRequestsADayCountsPages(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	b := w.ce.bill(mainAccount)
	b.daily(ec2, 10, monthBack, morning)
	b.daily(s3, 1, monthBack, morning)
	w.ce.pageSize = 2

	found := w.collectFailed()
	assert.Len(t, w.ce.asked(), awscost.MaxPaidRequests, "30 pages wanted, 20 asked")
	assert.Empty(t, w.costs(mainAccount, monthBack, morning), "a partial answer is not stored")

	require.Len(t, found, 1)
	assert.Equal(t, awscost.RuleReadFailed, found[0].Rule)
	assert.Contains(t, found[0].Blocks[0].Text, "the cap of 20 paid Cost Explorer requests a day was reached")

	w.collectFailed()
	assert.Len(t, w.ce.asked(), awscost.MaxPaidRequests, "the cap holds for the day")
	assert.Equal(t, awscost.MaxPaidRequests, w.settings().PaidRequests)
}

// Scenario: the rule over 30 days of made-up bills. A service's cost above its 14-day average for 3 days running,
// adding $100 a month or more, fires, critical from $200; 2 days, or less than $100 a month, do not. A new service
// at $1 or more on the last day fires. Credits, one-time and recurring fees and tax never fire, nor change a
// service's baseline. An account with fewer than the days a rule needs is still learning.
func TestTheRule(t *testing.T) {
	t.Parallel()

	riseFrom := lastDay.AddDate(0, 0, -2)

	cases := []struct {
		name string
		bill func(b *bill)
		want []string
	}{
		{
			name: "a rise for 3 days adding $150 a month fires",
			bill: func(b *bill) {
				b.daily(ec2, 10, monthBack, riseFrom.AddDate(0, 0, -1))
				b.daily(ec2, 15, riseFrom, lastDay)
			},
			want: []string{mainAccount + "/" + ec2 + " daily-rise warning"},
		},
		{
			name: "a rise adding $300 a month is critical",
			bill: func(b *bill) {
				b.daily(ec2, 10, monthBack, riseFrom.AddDate(0, 0, -1))
				b.daily(ec2, 20, riseFrom, lastDay)
			},
			want: []string{mainAccount + "/" + ec2 + " daily-rise critical"},
		},
		{
			name: "a rise for 2 days does not fire",
			bill: func(b *bill) {
				b.daily(ec2, 10, monthBack, riseFrom)
				b.daily(ec2, 20, riseFrom.AddDate(0, 0, 1), lastDay)
			},
		},
		{
			name: "a rise whose lowest day adds under $100 a month does not fire",
			bill: func(b *bill) {
				b.daily(ec2, 10, monthBack, riseFrom.AddDate(0, 0, -1))
				b.daily(ec2, 20, riseFrom, riseFrom.AddDate(0, 0, 1))
				b.add(lastDay, ec2, "Usage", 13)
			},
		},
		{
			name: "a new service at $1 or more fires, under $1 it does not",
			bill: func(b *bill) {
				b.daily(ec2, 10, monthBack, lastDay)
				b.add(lastDay, "Amazon Bedrock", "Usage", 1.5)
				b.add(lastDay, "Amazon Polly", "Usage", 0.5)
			},
			want: []string{mainAccount + "/Amazon Bedrock new-service warning"},
		},
		{
			name: "credits, fees and tax never fire",
			bill: func(b *bill) {
				b.daily(ec2, 10, monthBack, lastDay)
				for d := monthBack; d.Before(riseFrom); d = d.AddDate(0, 0, 1) {
					b.add(d, ec2, "Credit", -8)
				}
				b.add(riseFrom.AddDate(0, 0, 1), ec2, "Refund", -50)
				b.add(lastDay, "AWS Support (Business)", "Fee", 3000)
				b.add(lastDay, "Savings Plans for AWS Compute usage", "SavingsPlanRecurringFee", 720)
				b.add(lastDay, "Tax", "Tax", 25)
				b.daily("Amazon Route 53", 1, monthBack, riseFrom.AddDate(0, 0, -1))
				for d := riseFrom; !d.After(lastDay); d = d.AddDate(0, 0, 1) {
					b.add(d, "Amazon Route 53", "Fee", 400)
				}
			},
		},
		{
			name: "an account read for 10 days is still learning",
			bill: func(b *bill) {
				b.daily(ec2, 10, lastDay.AddDate(0, 0, -9), riseFrom.AddDate(0, 0, -1))
				b.daily(ec2, 50, riseFrom, lastDay)
				b.add(lastDay, "Amazon Bedrock", "Usage", 9)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			tc.bill(w.ce.bill(mainAccount))

			assert.Equal(t, tc.want, nilIfEmpty(kinds(w.collect())))
		})
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}

	return s
}

// Scenario: a read that fails keeps the last data and marks it stale, and is a finding of its own, while what the
// last data shows stays found; the next read that succeeds asks for every missing day in one request, and the
// failed read's finding is no longer found.
func TestAFailedReadKeepsTheLastDataMarkedStale(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	b := w.ce.bill(mainAccount)
	b.daily(ec2, 10, monthBack, lastDay.AddDate(0, 0, -3))
	b.daily(ec2, 20, lastDay.AddDate(0, 0, -2), morning.AddDate(0, 0, 2))

	rise := mainAccount + "/" + ec2 + " daily-rise critical"
	require.Equal(t, []string{rise}, kinds(w.collect()))

	w.clock.advance(24 * time.Hour)
	w.ce.fail("LimitExceededException")

	found := w.collectFailed()
	require.Equal(t, []string{mainAccount + " read-failed warning", rise}, kinds(found))

	failed := found[slices.IndexFunc(found, func(f alerting.Finding) bool { return f.Rule == awscost.RuleReadFailed })]
	assert.Contains(t, failed.Blocks[0].Text, "LimitExceededException: Rate exceeded")
	assert.Contains(t, failed.Blocks[0].Text, "to 2026-12-01")
	assert.Equal(t, map[string]string{"account": mainAccount, "connection": mainConn}, failed.Labels)

	kept := w.costs(mainAccount, firstDay.AddDate(0, 0, 1), lastDay.AddDate(0, 0, 1))
	require.Len(t, kept, 29, "the 30 days to 2026-12-02 hold 29 stored")

	for _, c := range kept {
		assert.True(t, c.Stale, "%s is marked stale", c.Day)
	}

	assert.InDelta(t, 20.0, kept[28].Amount, 1e-9, "missing is never zero: the last answer stays")

	w.clock.advance(24 * time.Hour)
	w.ce.fail("")

	assert.Equal(t, []string{rise}, kinds(w.collect()), "a read that succeeds finds no failed read")

	asked := w.ce.asked()
	require.Len(t, asked, 3)
	assert.Equal(t, "2026-12-02", asked[2].TimePeriod.Start, "both missing days in one request")
	assert.Equal(t, "2026-12-04", asked[2].TimePeriod.End)

	fresh := w.costs(mainAccount, lastDay.AddDate(0, 0, 1), morning.AddDate(0, 0, 2))
	require.Len(t, fresh, 2)
	assert.False(t, fresh[0].Stale)
}

// Scenario: the owner switches the source to another Connection, of another account. Its costs are read for that
// account, with that Connection's session, from its own first read; the first account's stored costs and findings
// never show as the second's. Switched back, the first account's stored days are reused.
func TestAnotherConnectionDoesNotMixAccounts(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	main := w.ce.bill(mainAccount)
	main.daily(ec2, 10, monthBack, lastDay.AddDate(0, 0, -3))
	main.daily(ec2, 20, lastDay.AddDate(0, 0, -2), morning)
	w.ce.bill(otherAccount).daily(s3, 3, monthBack, morning)

	assert.Equal(t, []string{mainAccount + "/" + ec2 + " daily-rise critical"}, kinds(w.collect()))

	w.connect(otherConn)
	assert.Empty(t, w.collect(), "the other account's flat bill finds nothing")

	asked := w.ce.asked()
	require.Len(t, asked, 2)
	assert.Equal(t, day(firstDay), asked[1].TimePeriod.Start, "a first read for the other account")
	assert.Equal(t, []string{mainAccount, otherAccount}, w.ce.accountsAsked())

	for _, c := range w.costs(otherAccount, monthBack, morning) {
		assert.Equal(t, s3, c.Service)
	}

	assert.Len(t, w.costs(otherAccount, monthBack, morning), 30)
	assert.Len(t, w.costs(mainAccount, monthBack, morning), 30, "the first account's costs stay its own")

	w.connect(mainConn)
	assert.Equal(t, []string{mainAccount + "/" + ec2 + " daily-rise critical"}, kinds(w.collect()))
	assert.Len(t, w.ce.asked(), 2, "the first account's stored days are reused")
}

// Scenario: a source switched on without a Connection reads nothing and pays nothing.
func TestNoConnectionReadsNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.connect("")

	_, err := w.source.Collect(t.Context(), alerting.Read{})
	require.ErrorIs(t, err, awscost.ErrNoConnection)
	assert.Empty(t, w.ce.asked())
	assert.Zero(t, w.settings().PaidRequests)
}

// Scenario: Cost Explorer keeps failing for three weeks after a read that found a rise. Every failed read still
// finds the rise, over the last data, however old it grows, besides its own finding (review of #1778).
func TestAProlongedFailureKeepsTheLastRise(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	b := w.ce.bill(mainAccount)
	b.daily(ec2, 10, monthBack, lastDay.AddDate(0, 0, -3))
	b.daily(ec2, 20, lastDay.AddDate(0, 0, -2), morning.AddDate(0, 0, 30))

	rise := mainAccount + "/" + ec2 + " daily-rise critical"
	require.Equal(t, []string{rise}, kinds(w.collect()))

	w.ce.fail("LimitExceededException")

	for day := 1; day <= 21; day++ {
		w.clock.advance(24 * time.Hour)
		assert.Equal(t, []string{mainAccount + " read-failed warning", rise}, kinds(w.collectFailed()),
			"day %d of the failure", day)
	}
}
