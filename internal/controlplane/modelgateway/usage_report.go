package modelgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
)

// What the Usage page reads (issue #199, step 4): the requests of a period,
// counted in total, a day or an hour at a time, by model, by key and by the
// account that served them, as 9router, T3 Code and Omnara show usage; and the
// requests themselves, newest first, as LiteLLM's and 9router's logs.

// served is the account that took a request's last attempt, filled by
// underAccounts on the request's context, as 9router-go's tracker takes the
// connection that served (usagetracker/tracker.go). refusal is what the
// backend of that attempt said when it refused inside a stream it had answered
// 200 to, before any output (issue #1135). untokened says the attempt was run
// by agy on a node, which until its turn reports tokens (issue #1996) has none: the request is recorded without
// token counts (issue #1867), not with the gateway's estimate from the bytes. agy is what that turn reported, its
// zeros too: the record's tokens once the handler received them, never estimated (issue #2106).
type served struct {
	id, refusal string
	untokened   bool
	agy         *agyReport
}

// agyReport holds the tokens an agy turn reported. The translation's goroutine stores them while the handler may be
// filling its record, and a served is copied as a reply's snapshot, so the tokens sit behind a pointer, atomically.
type agyReport struct{ tokens atomic.Pointer[Tokens] }

type servedKey struct{}

// withServed gives a request a place to note the account that serves it.
func withServed(r *http.Request) (*http.Request, *served) {
	s := &served{}

	return r.WithContext(context.WithValue(r.Context(), servedKey{}, s)), s
}

// noteServed notes the account of an attempt; "" for a target that is not a
// subscription, so an earlier target's account is not kept.
func noteServed(ctx context.Context, id string) {
	if s, ok := ctx.Value(servedKey{}).(*served); ok {
		s.id, s.refusal, s.untokened, s.agy = id, "", false, nil
	}
}

// noteUntokened notes that the attempt's backend reports no tokens: agy on a
// node (issue #1867).
func noteUntokened(ctx context.Context) {
	if s, ok := ctx.Value(servedKey{}).(*served); ok {
		s.untokened, s.agy = true, &agyReport{}
	}
}

// agyReportOf is where the agy attempt on ctx notes the tokens its turn reported; nil outside a request's record.
// A count agy reports as 0 is a reported 0, kept as it is and never replaced by the estimate from the bytes, as
// Hermes takes a turn's usage as reported once it holds any count (acp_adapter/server.py:1072) and 9router-go keeps a
// reported 0 as reported (internal/handlers/chat/usage_trailing.go:172-187). Only agy's: another provider's usage of
// zeros is estimated as before, LocalAI sending one for a stream with tools (mudler/LocalAI#9927; review of PR #2136,
// 2026-12-05).
func agyReportOf(ctx context.Context) *agyReport {
	if s, ok := ctx.Value(servedKey{}).(*served); ok {
		return s.agy
	}

	return nil
}

// noteTokened notes that the handler synchronously received reported tokens from the attempt's backend, such as an
// agy turn's usage (issue #1996).
func noteTokened(ctx context.Context) {
	if s, ok := ctx.Value(servedKey{}).(*served); ok {
		s.untokened = false
	}
}

// fill puts the last attempt's account on the record, and drops the token
// counts, estimated or not, of a request whose backend reports none, so that
// no cost is priced from them. An agy turn's reported tokens are the record's,
// in place of what the route read and estimated, once the handler has received
// them (noteTokened; a client gone before the usage frame keeps none, issue
// #2001's review) (issue #2106).
func (s *served) fill(record *Usage) {
	record.AccountID = s.id

	if s.agy != nil && !s.untokened {
		if reported := s.agy.tokens.Load(); reported != nil {
			record.Tokens = *reported

			return
		}
	}

	if s.untokened {
		record.Tokens = Tokens{}
	}
}

// noteStreamRefusal notes that the attempt's backend refused inside its
// stream before any output: the request reached it, so the row counts the
// input, and says what the refusal said (issue #1135).
func noteStreamRefusal(ctx context.Context, text string) {
	if s, ok := ctx.Value(servedKey{}).(*served); ok {
		s.refusal = clip(text, maxErrorText)
	}
}

// recordRefusal fills the record of a request answered with an error: the
// error body's message, or, when the last attempt was refused inside its
// stream, what that refusal said, with the input counted and no output, the
// output being the frames of a refusal (issue #1135, #1052's estimate).
func recordRefusal(ctx context.Context, record *Usage, body []byte, asked int) {
	if refusedForPolicy(body) {
		record.Refusal = RefusalPolicy
	}

	s, ok := ctx.Value(servedKey{}).(*served)
	if !ok || s.refusal == "" {
		record.Error = errorText(body)

		return
	}

	record.Error = s.refusal
	record.Tokens.estimate(asked, 0)
}

// maxErrorText is how much of a provider's error message a usage row keeps.
const maxErrorText = 500

// errorText is the message of a provider's error body: OpenAI's and
// Anthropic's error.message, a bare error string or message, else the body.
func errorText(body []byte) string {
	var shape struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}

	text := strings.TrimSpace(string(body))

	if json.Unmarshal(body, &shape) == nil {
		var nested struct {
			Message string `json:"message"`
		}

		var plain string

		switch {
		case json.Unmarshal(shape.Error, &nested) == nil && nested.Message != "":
			text = nested.Message
		case json.Unmarshal(shape.Error, &plain) == nil && plain != "":
			text = plain
		case shape.Message != "":
			text = shape.Message
		}
	}

	return clip(text, maxErrorText)
}

func clip(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}

	return string([]rune(text)[:limit]) + "…"
}

// defaultError is what a failed row says when the provider said nothing.
func defaultError(o Outcome) string {
	switch o {
	case OutcomeTransportError:
		return "no provider of the model could be reached"
	case OutcomeTruncated:
		return "the answer ended before its end"
	case OutcomeUpstreamError:
		return "the provider answered with an error"
	default:
		return ""
	}
}

// UsageCounts are the counts of a set of requests.
type UsageCounts struct {
	Requests, Failed                                   int64
	Prompt, Cached, Completion, Reasoning              int64
	EstimatedRequests, EstimatedPrompt, MeasuredPrompt int64
	// CostMicros is the cost of the requests the price book prices, in
	// micro-dollars; Unpriced counts those with tokens it has no price for
	// (Coder's has_unpriced_usage).
	CostMicros, Unpriced int64
	// WebSearches, Audio, Characters and Images are the units counted beside
	// the tokens (issue #723): searches, seconds heard, characters spoken and
	// images made.
	WebSearches, Characters, Images int64
	Audio                           time.Duration
}

// UsageGroup is the counts of the requests of one model, key or account.
type UsageGroup struct {
	// ID is the key's or the account's id; for a model, its name.
	ID   string
	Name string
	// Base and Effort are a model's base name and the effort its requests asked for (issue #2174): an Antigravity
	// variant such as gemini-4-neon-high has the base gemini-4-neon and the effort high; any other model is its own
	// base. Effort is empty when the requests gave none. ID stays the full upstream id the filters use.
	Base, Effort string
	UsageCounts
}

// UsageBucket is the counts of an hour or a day.
type UsageBucket struct {
	Start time.Time
	UsageCounts
}

// UsageReport is what the gateway served in a period.
type UsageReport struct {
	Since, Until time.Time
	Bucket       time.Duration
	Totals       UsageCounts
	Buckets      []UsageBucket
	ByModel      []UsageGroup
	ByKey        []UsageGroup
	ByAccount    []UsageGroup
	// ByProvider and SpeedByAccount compare the text models' speed and
	// reliability (issue #856): by provider and the model it served, and by
	// subscription account.
	ByProvider     []PerformanceGroup
	SpeedByAccount []PerformanceGroup
	// Ledger says the period was read from the daily ledger, which outlives
	// the request rows: its days are UTC days, and it has no percentiles.
	Ledger bool
}

// UsagePeriod is a period the page offers: how long, the size of a bar, and
// whether it is read from the daily ledger. Monthly bars are calendar months.
type UsagePeriod struct {
	Span, Bucket time.Duration
	Ledger       bool
	Monthly      bool
}

// UsagePeriods are the periods the page offers, with the size of a bar: an
// hour for a day, a day for a week or a month (T3 Code usageShortcuts.ts), and
// for the periods longer than the requests are kept (issue #856), a day for
// 90 days and a month for 12 months, from the daily ledger.
var UsagePeriods = map[string]UsagePeriod{
	"24h": {Span: 24 * time.Hour, Bucket: time.Hour},
	"7d":  {Span: 7 * 24 * time.Hour, Bucket: 24 * time.Hour},
	"30d": {Span: 30 * 24 * time.Hour, Bucket: 24 * time.Hour},
	"90d": {Span: 90 * 24 * time.Hour, Bucket: 24 * time.Hour, Ledger: true},
	"12m": {Span: 365 * 24 * time.Hour, Bucket: 30 * 24 * time.Hour, Ledger: true, Monthly: true},
}

const periodsText = "the period is 24h, 7d, 30d, 90d or 12m"

// Usage reports a period ending now. offset is the viewer's distance from
// UTC, so that a day's bar starts at the viewer's midnight; a period read from
// the ledger has UTC days.
func (s *Service) Usage(ctx context.Context, period string, offset time.Duration) (UsageReport, error) {
	p, ok := UsagePeriods[period]
	if !ok {
		return UsageReport{}, fmt.Errorf("%w: %s", ErrInvalid, periodsText)
	}

	if p.Ledger {
		return s.ledgerUsage(ctx, p)
	}

	now := s.clock.Now()
	count := int(p.Span / p.Bucket)
	// The last bar holds now; the first starts count-1 bars before it.
	last := now.Add(offset).Truncate(p.Bucket).Add(-offset)
	origin := last.Add(-time.Duration(count-1) * p.Bucket)

	q := s.read()
	report := UsageReport{Since: origin, Until: now, Bucket: p.Bucket}

	totals, err := q.UsageTotals(ctx, origin.UnixMilli())
	if err != nil {
		return UsageReport{}, fmt.Errorf("reading usage totals: %w", err)
	}

	report.Totals = UsageCounts{
		Requests: totals.Requests, Failed: totals.Failed, Prompt: totals.PromptTokens, Cached: totals.CachedTokens,
		EstimatedRequests: totals.EstimatedRequests, EstimatedPrompt: totals.EstimatedPromptTokens,
		MeasuredPrompt: totals.MeasuredPromptTokens,
		Completion:     totals.CompletionTokens, Reasoning: totals.ReasoningTokens,
		CostMicros: totals.CostMicros, Unpriced: totals.Unpriced,
		WebSearches: totals.WebSearches, Audio: time.Duration(totals.AudioMs) * time.Millisecond,
		Characters: totals.Characters, Images: totals.Images,
	}

	buckets, err := q.UsageBuckets(ctx, store.UsageBucketsParams{
		Origin: origin.UnixMilli(), BucketMs: p.Bucket.Milliseconds(),
	})
	if err != nil {
		return UsageReport{}, fmt.Errorf("reading usage a %s: %w", p.Bucket, err)
	}

	byBucket := make(map[int64]store.UsageBucketsRow, len(buckets))
	for _, b := range buckets {
		byBucket[b.Bucket] = b
	}

	report.Buckets = make([]UsageBucket, count)
	for i := range report.Buckets {
		b := byBucket[int64(i)]
		report.Buckets[i] = UsageBucket{
			Start: origin.Add(time.Duration(i) * p.Bucket).UTC(),
			UsageCounts: UsageCounts{
				Requests: b.Requests, Failed: b.Failed, Prompt: b.PromptTokens, Cached: b.CachedTokens,
				EstimatedRequests: b.EstimatedRequests, EstimatedPrompt: b.EstimatedPromptTokens,
				MeasuredPrompt: b.MeasuredPromptTokens,
				Completion:     b.CompletionTokens, Reasoning: b.ReasoningTokens, CostMicros: b.CostMicros, Unpriced: b.Unpriced,
				WebSearches: b.WebSearches, Audio: time.Duration(b.AudioMs) * time.Millisecond,
				Characters: b.Characters, Images: b.Images,
			},
		}
	}

	if report.ByModel, err = s.usageByModel(ctx, q, origin); err != nil {
		return UsageReport{}, err
	}

	if report.ByKey, err = s.usageByKey(ctx, q, origin); err != nil {
		return UsageReport{}, err
	}

	if report.ByAccount, err = s.usageByAccount(ctx, q, origin); err != nil {
		return UsageReport{}, err
	}

	if report.ByProvider, report.SpeedByAccount, err = s.performance(ctx, q, origin); err != nil {
		return UsageReport{}, err
	}

	return report, nil
}

// performance compares the text models' requests since a moment, each
// request counted, by provider and model and by account.
func (s *Service) performance(
	ctx context.Context, q *store.Queries, since time.Time,
) ([]PerformanceGroup, []PerformanceGroup, error) {
	rows, err := q.ListPerformanceSamples(ctx, since.UnixMilli())
	if err != nil {
		return nil, nil, fmt.Errorf("reading the requests' speed: %w", err)
	}

	byProvider, byAccount := newPerformanceGroups(), newPerformanceGroups()

	for _, r := range rows {
		sample := performanceSample{
			provider: r.Provider, model: r.UpstreamModel, account: r.AccountID, outcome: Outcome(r.Outcome),
			duration: time.Duration(r.DurationMs) * time.Millisecond, ttft: ttftOf(r.TtftMs),
			completion: r.CompletionTokens, estimated: r.Estimated == 1, costMicros: r.CostMicros.Int64,
		}

		byProvider.get(r.Provider+"\x00"+r.UpstreamModel, func() PerformanceGroup {
			return PerformanceGroup{Provider: r.Provider, Model: r.UpstreamModel}
		}).add(sample)

		if r.AccountID != "" {
			byAccount.get(r.AccountID, func() PerformanceGroup {
				return PerformanceGroup{Provider: r.Provider, AccountID: r.AccountID}
			}).add(sample)
		}
	}

	return byProvider.list(true), byAccount.list(true), nil
}

func (s *Service) usageByModel(ctx context.Context, q *store.Queries, since time.Time) ([]UsageGroup, error) {
	rows, err := q.UsageByModel(ctx, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("reading usage by model: %w", err)
	}

	groups := newUsageGroups()
	kinds := map[string]string{}

	for _, r := range rows {
		kind := s.providerKindFor(ctx, kinds, r.Provider, r.Name)
		groups.getModel(kind, r.Name, r.Effort).add(UsageCounts{
			Requests: r.Requests, Failed: r.Failed, Prompt: r.PromptTokens, Cached: r.CachedTokens,
			EstimatedRequests: r.EstimatedRequests, EstimatedPrompt: r.EstimatedPromptTokens,
			MeasuredPrompt: r.MeasuredPromptTokens,
			Completion:     r.CompletionTokens, Reasoning: r.ReasoningTokens, CostMicros: r.CostMicros, Unpriced: r.Unpriced,
			WebSearches: r.WebSearches, Audio: time.Duration(r.AudioMs) * time.Millisecond,
			Characters: r.Characters, Images: r.Images,
		})
	}

	return groups.list(), nil
}

func (s *Service) usageByKey(ctx context.Context, q *store.Queries, since time.Time) ([]UsageGroup, error) {
	rows, err := q.UsageByKey(ctx, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("reading usage by key: %w", err)
	}

	out := make([]UsageGroup, 0, len(rows))
	for _, r := range rows {
		out = append(out, UsageGroup{ID: r.ID, Name: r.Name, UsageCounts: UsageCounts{
			Requests: r.Requests, Failed: r.Failed, Prompt: r.PromptTokens, Cached: r.CachedTokens,
			EstimatedRequests: r.EstimatedRequests, EstimatedPrompt: r.EstimatedPromptTokens,
			MeasuredPrompt: r.MeasuredPromptTokens,
			Completion:     r.CompletionTokens, Reasoning: r.ReasoningTokens, CostMicros: r.CostMicros, Unpriced: r.Unpriced,
			WebSearches: r.WebSearches, Audio: time.Duration(r.AudioMs) * time.Millisecond,
			Characters: r.Characters, Images: r.Images,
		}})
	}

	return out, nil
}

// usageByAccount leaves the name empty: the accounts are the control plane's,
// which names them.
func (s *Service) usageByAccount(ctx context.Context, q *store.Queries, since time.Time) ([]UsageGroup, error) {
	rows, err := q.UsageByAccount(ctx, since.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("reading usage by account: %w", err)
	}

	out := make([]UsageGroup, 0, len(rows))
	for _, r := range rows {
		out = append(out, UsageGroup{ID: r.ID, UsageCounts: UsageCounts{
			Requests: r.Requests, Failed: r.Failed, Prompt: r.PromptTokens, Cached: r.CachedTokens,
			EstimatedRequests: r.EstimatedRequests, EstimatedPrompt: r.EstimatedPromptTokens,
			MeasuredPrompt: r.MeasuredPromptTokens,
			Completion:     r.CompletionTokens, Reasoning: r.ReasoningTokens, CostMicros: r.CostMicros, Unpriced: r.Unpriced,
			WebSearches: r.WebSearches, Audio: time.Duration(r.AudioMs) * time.Millisecond,
			Characters: r.Characters, Images: r.Images,
		}})
	}

	return out, nil
}

// UsageRequestsFilter narrows a page of gateway requests (learned from OmniRoute RequestLoggerV2.tsx).
type UsageRequestsFilter struct {
	FailedOnly bool
	Status     string
	Provider   string
	Model      string
	KeyID      string
	AccountID  string
	Search     string
	// Source is UsageSourceGateway or UsageSourceWorker; empty for both (issue #2118).
	Source UsageSource
}

// UsageRequests returns a page of a period's requests, newest first, and
// whether older ones follow (LiteLLM's has_more).
func (s *Service) UsageRequests(
	ctx context.Context, period string, filter UsageRequestsFilter, limit, offset int,
) ([]Usage, bool, error) {
	p, ok := UsagePeriods[period]
	if !ok {
		return nil, false, fmt.Errorf("%w: %s", ErrInvalid, periodsText)
	}

	if p.Ledger {
		return nil, false, fmt.Errorf("%w: the requests are kept 31 days; the period is 24h, 7d or 30d", ErrInvalid)
	}

	switch filter.Status {
	case "", "all", "ok", "failed", "retried":
	default:
		return nil, false, fmt.Errorf("%w: status must be all, ok, failed or retried", ErrInvalid)
	}

	switch filter.Source {
	case "", UsageSourceGateway, UsageSourceWorker:
	default:
		return nil, false, fmt.Errorf("%w: source must be gateway or worker", ErrInvalid)
	}

	if limit <= 0 || limit > 200 {
		limit = 50
	}

	rows, err := s.read().ListUsageRequests(ctx, store.ListUsageRequestsParams{
		Since:      s.clock.Now().Add(-p.Span).UnixMilli(),
		FailedOnly: flag(filter.FailedOnly),
		Status:     filter.Status,
		Provider:   strings.TrimSpace(filter.Provider),
		Model:      strings.TrimSpace(filter.Model),
		KeyID:      strings.TrimSpace(filter.KeyID),
		AccountID:  strings.TrimSpace(filter.AccountID),
		Search:     strings.TrimSpace(filter.Search),
		Source:     string(filter.Source),
		RowLimit:   int64(limit + 1),
		RowOffset:  int64(max(offset, 0)),
	})
	if err != nil {
		return nil, false, fmt.Errorf("listing usage: %w", err)
	}

	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}

	out := make([]Usage, 0, len(rows))
	kinds := map[string]string{}
	for _, r := range rows {
		kind := s.providerKindFor(ctx, kinds, r.Provider, r.Model)
		out = append(out, usageOf(store.ListGatewayUsageRow(r), kind))
	}

	return out, more, nil
}

// UsageByTaskFilter narrows a page of per-Dispatch and per-chat usage rows (issue #2168).
type UsageByTaskFilter struct {
	Model     string
	AccountID string
}

// TaskUsageKind distinguishes a worker Dispatch row from a Bot chat row in the By Task view (issue #2168).
type TaskUsageKind string

// Task usage kinds.
const (
	TaskUsageDispatch TaskUsageKind = "dispatch"
	TaskUsageChat     TaskUsageKind = "chat"
)

// TaskUsage is one row of the Usage page's By Task view (issue #2168): one Dispatch or one Bot chat with its
// aggregated tokens, cost, timing, and activity across both gateway requests and worker-reported turns (#2125),
// after Orca's ClaudeUsageSessionRow (src/shared/agent-usage/analytics/claude-usage-types.ts:53-65).
type TaskUsage struct {
	ID               string
	Kind             TaskUsageKind
	DispatchID       string
	TaskID           string
	TaskTitle        string
	Repository       string
	ChatID           string
	ChatTitle        string
	BotID            string
	BotName          string
	Runtime          string
	Model            string
	ModelCount       int64
	Provider         string
	AccountID        string
	AccountCount     int64
	StartedAt        time.Time
	LastActiveAt     time.Time
	Duration         time.Duration
	Requests         int64
	GatewayRequests  int64
	WorkerTurns      int64
	Failed           int64
	PromptTokens     int64
	CachedTokens     int64
	CacheWriteTokens int64
	CompletionTokens int64
	ReasoningTokens  int64
	CostMicros       int64
	Unpriced         int64
	Running          bool
}

// UsageByTask returns a page of a period's usage grouped by Dispatch or Bot chat, newest last-active first,
// and whether older rows follow (LiteLLM's has_more, Orca's recent sessions order).
func (s *Service) UsageByTask(
	ctx context.Context, period string, filter UsageByTaskFilter, limit, offset int,
) ([]TaskUsage, bool, error) {
	p, ok := UsagePeriods[period]
	if !ok {
		return nil, false, fmt.Errorf("%w: %s", ErrInvalid, periodsText)
	}

	if p.Ledger {
		return nil, false, fmt.Errorf("%w: the requests are kept 31 days; the period is 24h, 7d or 30d", ErrInvalid)
	}

	if limit <= 0 || limit > 200 {
		limit = 50
	}

	rows, err := s.read().ListUsageByTask(ctx, store.ListUsageByTaskParams{
		Since:     s.clock.Now().Add(-p.Span).UnixMilli(),
		Model:     strings.TrimSpace(filter.Model),
		AccountID: strings.TrimSpace(filter.AccountID),
		RowLimit:  int64(limit + 1),
		RowOffset: int64(max(offset, 0)),
	})
	if err != nil {
		return nil, false, fmt.Errorf("listing usage by task: %w", err)
	}

	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}

	out := make([]TaskUsage, 0, len(rows))
	for _, r := range rows {
		kind := TaskUsageKind(r.Kind)
		started := time.UnixMilli(r.StartedAt).UTC()
		lastActive := time.UnixMilli(r.LastActiveAt).UTC()
		dur := max(lastActive.Sub(started), 0)
		runtime := r.Runtime
		if kind == TaskUsageChat && runtime == "" {
			runtime = "pi"
		}

		out = append(out, TaskUsage{
			ID:               r.Kind + ":" + r.GroupID,
			Kind:             kind,
			DispatchID:       r.DispatchID,
			TaskID:           r.TaskID,
			TaskTitle:        firstLine(r.TaskSpec),
			Repository:       r.Repo,
			ChatID:           r.ChatID,
			ChatTitle:        strings.TrimSpace(r.ChatTitle),
			BotID:            r.BotID,
			BotName:          r.BotName,
			Runtime:          runtime,
			Model:            r.Model,
			ModelCount:       r.ModelCount,
			Provider:         r.Provider,
			AccountID:        r.AccountID,
			AccountCount:     r.AccountCount,
			StartedAt:        started,
			LastActiveAt:     lastActive,
			Duration:         dur,
			Requests:         r.Requests,
			GatewayRequests:  r.GatewayRequests,
			WorkerTurns:      r.WorkerTurns,
			Failed:           r.Failed,
			PromptTokens:     r.PromptTokens,
			CachedTokens:     r.CachedTokens,
			CacheWriteTokens: r.CacheWriteTokens,
			CompletionTokens: r.CompletionTokens,
			ReasoningTokens:  r.ReasoningTokens,
			CostMicros:       r.CostMicros,
			Unpriced:         r.Unpriced,
			Running:          kind == TaskUsageDispatch && isRunningDispatch(r.DispatchStatus),
		})
	}

	return out, more, nil
}

func isRunningDispatch(status string) bool {
	switch status {
	case "queued", "starting", "running", "stopping":
		return true
	default:
		return false
	}
}

func firstLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}

	return ""
}
