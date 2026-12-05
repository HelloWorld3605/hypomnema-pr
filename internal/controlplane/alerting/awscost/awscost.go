// Package awscost is the alerting layer's AWS cost source (issue #1757, decisions 6 to 8): once a day it reads what
// each AWS service cost by day from Cost Explorer through the source's AWS Connection, keeps the answer, and finds
// the services whose cost rose and stayed up, and the new ones. No model takes part.
//
// The read is Cost Explorer's GetCostAndUsage, daily, by service, as slack-aws-cost-guardian reads it
// (collectors/aws_cost_explorer.py:163-220, credits and refunds filtered out at :68-79), Steampipe's
// aws_cost_by_service_daily (aws/table_aws_cost_by_service_monthly.go:65-90) and Komiser
// (providers/aws/costexplorer.go:39-77), each following NextPageToken to the last page. The answer is stored and
// reused, as Komiser keeps its Cost Explorer answer in a cache file (costexplorer.go:15-35), so a stored day is never
// paid for again. Versus's FinOps design (src/in-development/aws-finops-agent.md) gives the cap of 20 paid requests
// a day (:176-178), the rule (:76-78), that credits and one-time fees never alert (:327-328), that a partial day
// never fires (:255-260) and that missing is never zero (:193, :235-237).
package awscost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/aws/smithy-go"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Name is the source's name: its row in the alerting store, the Source of its findings, and how the owner switches
// it on.
const Name = "aws-cost"

const (
	// MaxPaidRequests is how many Cost Explorer requests the source makes a day at most, each page counted: AWS
	// charges $0.01 a request (Versus, aws-finops-agent.md:176-178).
	MaxPaidRequests = 20
	// firstDays is what the first read covers, in one request, so the baseline exists at once (#1757, plan step 3).
	firstDays = 30
	// lagDays is how far back the last complete day is: Cost Explorer's data takes 24 to 48 hours to settle
	// (cost-guardian's cost_data_lag_days of 2, collectors/aws_cost_explorer.py:41,52-53,205). A day read once is never
	// read again, so it is read only once it has settled; today's partial day never counts.
	lagDays = 2
	// region is where Cost Explorer answers for every account (cost-guardian's region of us-east-1).
	region = "us-east-1"
	// metric is what a day cost before credits, as cost-guardian reads it (aws_cost_explorer.py:173).
	metric = "UnblendedCost"
)

// Timing reads the source once a day (decision 6 of #1757; Versus refreshes once a day, aws-finops-agent.md:173-175),
// fires a finding at once, since the rule itself holds a rise for three days, and tells each finding once per
// increase (Versus, aws-finops-agent.md:76-78).
var Timing = alerting.Timing{Every: 24 * time.Hour, Repeat: alerting.NoRepeat}

// ErrNoConnection is a switched-on source the owner named no Connection for: nothing is read and nothing is paid.
var ErrNoConnection = errors.New("awscost: the source has no AWS Connection")

// errCap is a read the day's cap of paid requests stopped.
var errCap = fmt.Errorf("the cap of %d paid Cost Explorer requests a day was reached", MaxPaidRequests)

// Store is what the source keeps: orchestration/alertingstore's Store.
type Store interface {
	LatestCostDay(ctx context.Context, source string) (string, bool, error)
	Costs(ctx context.Context, source, first, last string) ([]alertingstore.Cost, error)
	UpsertCosts(ctx context.Context, source string, costs []alertingstore.Cost) error
	MarkCostsStale(ctx context.Context, source, first, last string) (int, error)
	TakePaidRequest(ctx context.Context, name string, limit int) (bool, error)
}

// Account is the AWS account a Connection reads, and the session it reads it with.
type Account struct {
	// ID is the account's twelve digits.
	ID          string
	Credentials aws.CredentialsProvider
}

// Accounts finds the account of an AWS Connection, such as "aws:main-read".
type Accounts interface {
	Account(ctx context.Context, connection string) (Account, error)
}

// Client is Cost Explorer's GetCostAndUsage, as the SDK's client has it.
type Client interface {
	GetCostAndUsage(ctx context.Context, in *costexplorer.GetCostAndUsageInput,
		optFns ...func(*costexplorer.Options)) (*costexplorer.GetCostAndUsageOutput, error)
}

// CostExplorer returns the SDK's Cost Explorer client of a session, at endpoint, or AWS's when it is empty. It never
// retries: a retry would be another paid request, and a failed read waits for the next day's (Versus,
// aws-finops-agent.md:235-237).
func CostExplorer(endpoint string) func(aws.CredentialsProvider) Client {
	httpClient := awshttp.NewBuildableClient()

	return func(creds aws.CredentialsProvider) Client {
		options := costexplorer.Options{
			Region: region, Credentials: creds, Retryer: aws.NopRetryer{}, HTTPClient: httpClient,
		}
		if endpoint != "" {
			options.BaseEndpoint = aws.String(endpoint)
		}

		return costexplorer.New(options)
	}
}

// Config is what the source is built from.
type Config struct {
	Store    Store
	Accounts Accounts
	// Client gives the Cost Explorer client of a session; nil is CostExplorer("").
	Client func(aws.CredentialsProvider) Client
	// Clock tells the day; nil is the system's.
	Clock platform.Clock
}

// Source is the AWS cost source.
type Source struct {
	store    Store
	accounts Accounts
	client   func(aws.CredentialsProvider) Client
	clock    platform.Clock
}

// New returns the source.
func New(cfg Config) *Source {
	if cfg.Client == nil {
		cfg.Client = CostExplorer("")
	}

	if cfg.Clock == nil {
		cfg.Clock = platform.SystemClock{}
	}

	return &Source{store: cfg.Store, accounts: cfg.Accounts, client: cfg.Client, clock: cfg.Clock}
}

// Register registers the source, read once a day.
func Register(r *alerting.Registry, s *Source) error {
	return r.Register(s, Timing)
}

// Name names the source.
func (s *Source) Name() string { return Name }

// Integration is the Integration of the source's Connections, integration.AWSID: each Connection of it is a role,
// such as aws:main-read.
func (s *Source) Integration() string { return "aws" }

// DailyPaidCap is the cap of paid Cost Explorer requests a day.
func (s *Source) DailyPaidCap() int { return MaxPaidRequests }

// Collect reads, through the Connection the scheduler gives it, the days its account has not stored up to the last
// complete day, and returns what the rule finds over the account's last 30 stored days, scoped to the account: a
// read of one account judges no finding of another. It does not use Since: what is read is decided by the days
// stored for the account, so another Connection's account starts from its own.
//
// The rule runs over the 30 days that end on the last day stored, whatever its age, so a read that fails finds what
// the last good read found (decision 8 of #1757: missing is never zero; Versus keeps the last good data, marked
// stale, aws-finops-agent.md:235-237). Such a read, or one the day's cap stops, stores nothing of its answer, marks
// those days stale, is a finding of its own, and is returned as Failed, so it does not count as a read that
// succeeded. An error is returned only when nothing could be judged: there is no Connection, or the account or the
// stored days could not be read.
func (s *Source) Collect(ctx context.Context, r alerting.Read) (alerting.Collected, error) {
	if r.Connection == "" {
		return alerting.Collected{}, ErrNoConnection
	}

	account, err := s.accounts.Account(ctx, r.Connection)
	if err != nil {
		return alerting.Collected{}, fmt.Errorf("awscost: finding the account of %s: %w", r.Connection, err)
	}

	if account.ID == "" {
		return alerting.Collected{}, fmt.Errorf("awscost: Connection %s names no account", r.Connection)
	}

	key := costKey(account.ID)
	last := lastComplete(s.clock.Now())
	start := last.AddDate(0, 0, -(firstDays - 1))

	latest, stored, err := s.latest(ctx, key)
	if err != nil {
		return alerting.Collected{}, err
	}

	if stored && !latest.Before(start) {
		start = latest.AddDate(0, 0, 1)
	}

	var failed error

	if !start.After(last) {
		costs, err := s.read(ctx, account, start, last)
		if err != nil {
			failed = err
		} else if err := s.store.UpsertCosts(ctx, key, costs); err != nil {
			return alerting.Collected{}, fmt.Errorf("awscost: storing the costs: %w", err)
		}
	}

	if latest, stored, err = s.latest(ctx, key); err != nil {
		return alerting.Collected{}, err
	}

	var costs []alertingstore.Cost

	if stored {
		first := latest.AddDate(0, 0, -(firstDays - 1))

		if failed != nil {
			if _, err := s.store.MarkCostsStale(ctx, key, day(first), day(latest)); err != nil {
				return alerting.Collected{}, fmt.Errorf("awscost: marking the costs stale after a failed read (%w): %w",
					failed, err)
			}
		}

		if costs, err = s.store.Costs(ctx, key, day(first), day(latest)); err != nil {
			return alerting.Collected{}, fmt.Errorf("awscost: reading the stored costs: %w", err)
		}
	}

	found := evaluate(account.ID, costs)
	if failed != nil {
		found = append(found, readFailed(account.ID, r.Connection, costs, failed))
	}

	return alerting.Collected{Findings: found, Scope: map[string]string{"account": account.ID}, Failed: failed}, nil
}

// latest is the last day stored for an account's costs.
func (s *Source) latest(ctx context.Context, key string) (time.Time, bool, error) {
	d, ok, err := s.store.LatestCostDay(ctx, key)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("awscost: reading the stored costs: %w", err)
	}

	if !ok {
		return time.Time{}, false, nil
	}

	t, ok := parseDay(d)

	return t, ok, nil
}

// read asks Cost Explorer for the days from first to last, both included, page after page as Komiser and Steampipe
// follow NextPageToken (costexplorer.go:43-75; aws/cost_explorer.go:167-188), each page a paid request counted before
// it is made. Only a whole answer is returned: a partial one would store days with services
// missing, which a later read would never fill.
func (s *Source) read(ctx context.Context, account Account, first, last time.Time) ([]alertingstore.Cost, error) {
	client := s.client(account.Credentials)
	in := &costexplorer.GetCostAndUsageInput{
		TimePeriod:  &types.DateInterval{Start: aws.String(day(first)), End: aws.String(day(last.AddDate(0, 0, 1)))},
		Granularity: types.GranularityDaily,
		Metrics:     []string{metric},
		GroupBy: []types.GroupDefinition{
			{Type: types.GroupDefinitionTypeDimension, Key: aws.String(string(types.DimensionService))},
			{Type: types.GroupDefinitionTypeDimension, Key: aws.String(string(types.DimensionRecordType))},
		},
		// Credits and refunds are left out (cost-guardian's _record_type_filter, aws_cost_explorer.py:68-79).
		Filter: &types.Expression{Not: &types.Expression{Dimensions: &types.DimensionValues{
			Key: types.DimensionRecordType, Values: []string{"Credit", "Refund"},
		}}},
	}

	sums := map[[2]string]alertingstore.Cost{}

	for {
		taken, err := s.store.TakePaidRequest(ctx, Name, MaxPaidRequests)
		if err != nil {
			return nil, fmt.Errorf("counting a paid request: %w", err)
		}

		if !taken {
			return nil, errCap
		}

		out, err := client.GetCostAndUsage(ctx, in)
		if err != nil {
			return nil, fmt.Errorf("cost explorer: %w", err)
		}

		if err := add(sums, out.ResultsByTime, day(first), day(last)); err != nil {
			return nil, err
		}

		if aws.ToString(out.NextPageToken) == "" {
			break
		}

		in.NextPageToken = out.NextPageToken
	}

	costs := make([]alertingstore.Cost, 0, len(sums))
	for _, c := range sums {
		costs = append(costs, c)
	}

	return costs, nil
}

// add sums a page's groups by day and stored service name.
func add(sums map[[2]string]alertingstore.Cost, results []types.ResultByTime, first, last string) error {
	for _, r := range results {
		if r.TimePeriod == nil {
			continue
		}

		d := aws.ToString(r.TimePeriod.Start)
		if d < first || d > last {
			continue
		}

		for _, g := range r.Groups {
			if len(g.Keys) != 2 {
				return fmt.Errorf("cost explorer answered a group of %d keys, not a service and a record type",
					len(g.Keys))
			}

			m, ok := g.Metrics[metric]
			if !ok {
				continue
			}

			amount, err := strconv.ParseFloat(aws.ToString(m.Amount), 64)
			if err != nil {
				return fmt.Errorf("cost explorer answered an amount %q: %w", aws.ToString(m.Amount), err)
			}

			unit := aws.ToString(m.Unit)
			if unit == "" {
				return fmt.Errorf("cost explorer answered an amount of %s without its unit", g.Keys[0])
			}

			name := storedService(g.Keys[0], g.Keys[1])
			c := sums[[2]string{d, name}]
			c.Day, c.Service, c.Unit = d, name, unit
			c.Amount += amount
			sums[[2]string{d, name}] = c
		}
	}

	return nil
}

// costKey is the source of the stored costs of an account: another account's are never read as this one's.
func costKey(account string) string { return Name + ":" + account }

// lastComplete is the last day whose cost has settled, lagDays before today in UTC, Cost Explorer's days.
func lastComplete(now time.Time) time.Time {
	y, m, d := now.UTC().Date()

	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -lagDays)
}

func day(t time.Time) string { return t.Format(time.DateOnly) }

func parseDay(s string) (time.Time, bool) {
	t, err := time.Parse(time.DateOnly, s)

	return t, err == nil
}

// latestDay is the last day with a stored row.
func latestDay(costs []alertingstore.Cost) (time.Time, bool) {
	if len(costs) == 0 {
		return time.Time{}, false
	}

	latest := slices.MaxFunc(costs, func(a, b alertingstore.Cost) int {
		switch {
		case a.Day < b.Day:
			return -1
		case a.Day > b.Day:
			return 1
		default:
			return 0
		}
	})

	return parseDay(latest.Day)
}

// cause is what failed, AWS's error code and message when AWS answered.
func cause(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode() + ": " + api.ErrorMessage()
	}

	return err.Error()
}
