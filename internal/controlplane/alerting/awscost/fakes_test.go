package awscost_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/alerting/awscost"
)

// The made-up AWS accounts and the Connections that read them.
const (
	mainAccount  = "111111111111"
	otherAccount = "222222222222"
	mainConn     = "aws:main-read"
	otherConn    = "aws:other-read"
	ec2          = "Amazon Elastic Compute Cloud - Compute"
	s3           = "Amazon Simple Storage Service"
)

// accounts finds the made-up account of a Connection; its session's access key names the account, so the fake
// endpoint answers with that account's bill.
type accounts map[string]string

func (a accounts) Account(_ context.Context, connection string) (awscost.Account, error) {
	id, ok := a[connection]
	if !ok {
		return awscost.Account{}, fmt.Errorf("no connection %s", connection)
	}

	return awscost.Account{ID: id, Credentials: credentials.NewStaticCredentialsProvider("AKID"+id, "secret", "")}, nil
}

var bothAccounts = accounts{mainConn: mainAccount, otherConn: otherAccount}

// line is one made-up amount of a bill: a service's cost of one record type on one day.
type line struct {
	day, service, recordType string
	amount                   float64
}

// bill is an account's made-up costs.
type bill struct{ lines []line }

func (b *bill) add(day time.Time, service, recordType string, amount float64) {
	b.lines = append(b.lines, line{day: day.Format(time.DateOnly), service: service, recordType: recordType,
		amount: amount})
}

// daily adds a service's usage of amount on every day from first to last, both included.
func (b *bill) daily(service string, amount float64, first, last time.Time) {
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		b.add(d, service, "Usage", amount)
	}
}

// ceRequest is what the endpoint is asked, in Cost Explorer's JSON.
type ceRequest struct {
	TimePeriod struct {
		Start string
		End   string
	}
	Granularity string
	Metrics     []string
	GroupBy     []struct {
		Type string
		Key  string
	}
	Filter        json.RawMessage
	NextPageToken string
}

// leavesCreditsOut says whether the request's filter leaves credits and refunds out.
func (r ceRequest) leavesCreditsOut() bool {
	var f struct {
		Not struct {
			Dimensions struct {
				Key    string
				Values []string
			}
		}
	}

	return json.Unmarshal(r.Filter, &f) == nil && f.Not.Dimensions.Key == "RECORD_TYPE" &&
		slices.Equal(f.Not.Dimensions.Values, []string{"Credit", "Refund"})
}

// leaveCreditsOutFilter is the filter that leaves credits and refunds out, in Cost Explorer's JSON.
//
//nolint:gosec // G101: a filter on billing credits, no credential
const leaveCreditsOutFilter = `{"Not":{"Dimensions":{"Key":"RECORD_TYPE","Values":["Credit","Refund"]}}}`

// page is the lines of a period that the request's filter keeps, from the offset its token names, at most size,
// and the token of the next page.
func (b *bill) page(start, end, token string, excludeCredits bool, size int) ([]line, string) {
	var kept []line

	for _, l := range b.lines {
		if l.day < start || l.day >= end {
			continue
		}

		if excludeCredits && (l.recordType == "Credit" || l.recordType == "Refund") {
			continue
		}

		kept = append(kept, l)
	}

	slices.SortStableFunc(kept, func(a, b line) int { return strings.Compare(a.day, b.day) })

	offset := 0
	if token != "" {
		offset, _ = strconv.Atoi(strings.TrimPrefix(token, "page-"))
	}

	if size <= 0 || offset+size >= len(kept) {
		return kept[min(offset, len(kept)):], ""
	}

	return kept[offset : offset+size], fmt.Sprintf("page-%d", offset+size)
}

func nextDay(day string) string {
	t, _ := time.Parse(time.DateOnly, day)

	return t.AddDate(0, 0, 1).Format(time.DateOnly)
}

// endpoint is a fake Cost Explorer: it answers GetCostAndUsage from each account's bill in AWS's JSON, or replays
// recorded answers, and records what it was asked.
type endpoint struct {
	*httptest.Server

	mu       sync.Mutex
	bills    map[string]*bill
	pageSize int
	failWith string
	replay   []string
	requests []ceRequest
	keys     []string
	// served runs for each request before its answer is written, with the number of requests so far.
	served func(n int)
}

var accessKey = regexp.MustCompile(`Credential=AKID(\d{12})/`)

func newEndpoint(t *testing.T) *endpoint {
	t.Helper()

	e := &endpoint{bills: map[string]*bill{}}
	e.Server = httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(e.Close)

	return e
}

func (e *endpoint) bill(account string) *bill {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.bills[account] == nil {
		e.bills[account] = &bill{}
	}

	return e.bills[account]
}

func (e *endpoint) fail(errorType string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.failWith = errorType
}

func (e *endpoint) asked() []ceRequest {
	e.mu.Lock()
	defer e.mu.Unlock()

	return slices.Clone(e.requests)
}

func (e *endpoint) accountsAsked() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return slices.Clone(e.keys)
}

func (e *endpoint) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get("X-Amz-Target") != "AWSInsightsIndexService.GetCostAndUsage" {
		http.Error(w, "not GetCostAndUsage", http.StatusBadRequest)

		return
	}

	body, _ := io.ReadAll(r.Body)

	var req ceRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	account := ""
	if m := accessKey.FindStringSubmatch(r.Header.Get("Authorization")); m != nil {
		account = m[1]
	}

	e.mu.Lock()
	e.requests = append(e.requests, req)
	e.keys = append(e.keys, account)
	n, served := len(e.requests), e.served
	failWith := e.failWith
	answer := ""

	if len(e.replay) > 0 {
		answer, e.replay = e.replay[0], e.replay[1:]
	}

	b := e.bills[account]
	size := e.pageSize
	e.mu.Unlock()

	if served != nil {
		served(n)
	}

	w.Header().Set("Content-Type", "application/x-amz-json-1.1")

	if failWith != "" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"__type":"%s","message":"Rate exceeded"}`, failWith)

		return
	}

	if answer == "" {
		if b == nil {
			b = &bill{}
		}

		answer = b.answer(req, size)
	}

	_, _ = io.WriteString(w, answer)
}

// answer is a page of the bill in Cost Explorer's JSON.
func (b *bill) answer(req ceRequest, size int) string {
	lines, next := b.page(req.TimePeriod.Start, req.TimePeriod.End, req.NextPageToken, req.leavesCreditsOut(), size)

	type metric struct{ Amount, Unit string }

	type group struct {
		Keys    []string
		Metrics map[string]metric
	}

	type result struct {
		TimePeriod struct{ Start, End string }
		Total      map[string]metric
		Groups     []group
		Estimated  bool
	}

	var results []result

	for _, l := range lines {
		if len(results) == 0 || results[len(results)-1].TimePeriod.Start != l.day {
			r := result{Total: map[string]metric{}, Groups: []group{}}
			r.TimePeriod.Start, r.TimePeriod.End = l.day, nextDay(l.day)
			results = append(results, r)
		}

		last := &results[len(results)-1]
		last.Groups = append(last.Groups, group{
			Keys:    []string{l.service, l.recordType},
			Metrics: map[string]metric{"UnblendedCost": {Amount: strconv.FormatFloat(l.amount, 'f', 10, 64), Unit: "USD"}},
		})
	}

	out := map[string]any{
		"GroupDefinitions": []map[string]string{
			{"Type": "DIMENSION", "Key": "SERVICE"}, {"Type": "DIMENSION", "Key": "RECORD_TYPE"},
		},
		"ResultsByTime":            results,
		"DimensionValueAttributes": []any{},
	}
	if next != "" {
		out["NextPageToken"] = next
	}

	data, err := json.Marshal(out)
	if err != nil {
		return err.Error()
	}

	return string(data)
}

// stubClient is Cost Explorer at the SDK's boundary, for a test in a synctest bubble, where the fake endpoint's
// network would not wait with the bubble's time: it answers each account, named by its session's access key, from
// its bill, or fails; while hold is set, a request waits for it to close.
type stubClient struct {
	mu    sync.Mutex
	bills map[string]*bill
	fails map[string]error
	hold  chan struct{}
	calls []string
}

func newStub() *stubClient {
	return &stubClient{bills: map[string]*bill{}, fails: map[string]error{}}
}

// stubAccount is the stub as one account's session sees it.
type stubAccount struct {
	stub  *stubClient
	creds aws.CredentialsProvider
}

func (c *stubClient) client(creds aws.CredentialsProvider) awscost.Client {
	return stubAccount{stub: c, creds: creds}
}

func (a stubAccount) GetCostAndUsage(
	ctx context.Context, in *costexplorer.GetCostAndUsageInput, _ ...func(*costexplorer.Options),
) (*costexplorer.GetCostAndUsageOutput, error) {
	creds, err := a.creds.Retrieve(ctx)
	if err != nil {
		return nil, err
	}

	account := strings.TrimPrefix(creds.AccessKeyID, "AKID")
	c := a.stub

	c.mu.Lock()
	c.calls = append(c.calls, account)
	hold, fail, b := c.hold, c.fails[account], c.bills[account]
	c.mu.Unlock()

	if hold != nil {
		<-hold
	}

	if fail != nil {
		return nil, fail
	}

	if b == nil {
		b = &bill{}
	}

	exclude := in.Filter != nil && in.Filter.Not != nil && in.Filter.Not.Dimensions != nil &&
		in.Filter.Not.Dimensions.Key == types.DimensionRecordType
	lines, _ := b.page(aws.ToString(in.TimePeriod.Start), aws.ToString(in.TimePeriod.End), "", exclude, 0)

	out := &costexplorer.GetCostAndUsageOutput{}
	for _, l := range lines {
		if n := len(out.ResultsByTime); n == 0 || aws.ToString(out.ResultsByTime[n-1].TimePeriod.Start) != l.day {
			out.ResultsByTime = append(out.ResultsByTime, types.ResultByTime{
				TimePeriod: &types.DateInterval{Start: aws.String(l.day), End: aws.String(nextDay(l.day))},
			})
		}

		r := &out.ResultsByTime[len(out.ResultsByTime)-1]
		r.Groups = append(r.Groups, types.Group{
			Keys: []string{l.service, l.recordType},
			Metrics: map[string]types.MetricValue{"UnblendedCost": {
				Amount: aws.String(strconv.FormatFloat(l.amount, 'f', 10, 64)), Unit: aws.String("USD"),
			}},
		})
	}

	return out, nil
}

func (c *stubClient) setBill(account string, b *bill) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.bills[account] = b
}

// fail makes an account's requests fail with err, or answer again with nil.
func (c *stubClient) fail(account string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.fails[account] = err
}

// holdRequests makes the requests wait until the returned func is called.
func (c *stubClient) holdRequests() (release func()) {
	c.mu.Lock()
	defer c.mu.Unlock()

	hold := make(chan struct{})
	c.hold = hold

	return func() {
		c.mu.Lock()
		c.hold = nil
		c.mu.Unlock()
		close(hold)
	}
}

func (c *stubClient) asked() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.calls)
}

func recorded(t *testing.T, name string) string {
	t.Helper()

	data, err := fs.ReadFile(os.DirFS("testdata"), name)
	require.NoError(t, err)

	return string(data)
}
