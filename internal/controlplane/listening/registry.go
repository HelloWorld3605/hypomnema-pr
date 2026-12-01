package listening

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
)

// Backend is one way of reading a source: Agent-Reach's (backend label, method) of an Action
// (channels/base.py:30-50), last30days' BackendSpec (lib/backends.py:118-132).
type Backend struct {
	Name string
	// Host is the site or account its calls go to. One call at a time goes to a host (pace.go), and a refusal, a
	// rate limit, a spent quota or a sign-in wall stops the backends of the same host for this search, as
	// Agent-Reach's final codes stop a channel's other backends (runtime/result.py:33), while a backend on another
	// host is still asked, as last30days asks Reddit's other paths after one is blocked (reddit_keyless.py:34-39).
	Host string
	// OptIn: never asked unless the plan pins the source to it (last30days opt_in, lib/backends.py:122-124).
	OptIn bool
	// Probe says, without a call and without a side effect, why the backend cannot be asked now; nil when it can
	// (last30days: "probe must be side-effect-free", lib/backends.py:118-125).
	Probe func(r Request) *SourceError
	// Search reads one subquery; an error is reported by its code (AsFailure).
	Search func(ctx context.Context, r Request) (Result, error)
	// Key is the owner's API key it reads with, kept in the vault; nil: it needs none. Without its key it is not
	// asked, as the web search's keyed provider without a key is not usable (websearch chain.go Link.Usable).
	Key *APIKey
}

// APIKey is an API key a backend reads with: the vault secret it is kept in, where the owner gets one and what it
// adds, as last30days' setup wizard names each key's page and what it unlocks (issue #1293's design table).
type APIKey struct {
	Secret string
	Get    string
	Adds   string
}

// Result is what a backend read: the items, and a note on how (which provider answered, which step failed).
type Result struct {
	Items []Item
	// Unverified are items a model said it found that their links did not bear out (Answer.Unverified).
	Unverified  []Item
	Detail      string
	provider    string
	windowBasis websearch.WindowBasis
	dropped     Drops
	// Failed is a failure beside the items read: a part of the read that could not be done (a page, an order, a
	// thread). With items the stream is partial, without it is not read: a failure is never a clean zero
	// (last30days doctor.audit_state, lib/doctor.py:128-161, a partial read is unverified).
	Failed *SourceError
	// Then is what the backend reads for this stream after every stream of the search had its first pass, its
	// items joining the stream's; nil: nothing. last30days runs its supplemental lanes after the main collection,
	// under the run's own cutoff (pipeline.py:6880-6916): Muse's extra questions (muse.go).
	Then func(ctx context.Context) Result
}

// Platform is a source and its backends, in the order they are tried (Agent-Reach Action.backends).
type Platform struct {
	Name     string
	Backends []Backend
	// LiveQuery is what the source's live test searches, one a day (Agent-Reach Action.live_test, channels/base.py;
	// last30days doctor's probes): a topic it has data on.
	LiveQuery string
	// Read reads one of its items in full, the post and its top comments, for the semantic pass's full read
	// (Agent-Reach's read action beside search, channels/base.py:30-50; last30days reads a kept thread's comments
	// after ranking, reddit_hydrate.py); nil: its items are not read.
	Read func(ctx context.Context, r Request, it Item) (Document, error)
	// Adds says what the source brings when it is on, as last30days' nudge says what each missing source would add
	// (quality_nudge.py:458-462, "video transcripts with key moments").
	Adds string
	// Page is the page of Settings where its accounts are, for a source that has them; its card links there.
	Page string
	// Signed makes it a source read as one of the owner's accounts (accounts.go, issue #1291): off until he agrees to
	// its consent card; nil: read without one.
	Signed *Signed
}

// Document is an item read in full: its text, and when its page says it was published, nil when it says none. Its text
// is empty unless the post or the page itself was read: a search's snippet is never a Document's text.
type Document struct {
	Text string
	// Title is the post's own title, when the read gave one other than the search's; it is in Text too.
	Title     string
	Published *time.Time
	// Evidence is the item's label once its text is this read's (issue #1610): direct_post for a page read in full,
	// archive_record for a Reddit thread read from Arctic Shift's copy; empty keeps the item's label, as for a Reddit
	// post the source gave whose comments alone were read.
	Evidence string
}

func (p Platform) backendNames() []string {
	out := make([]string, 0, len(p.Backends))
	for _, b := range p.Backends {
		out = append(out, b.Name)
	}

	return out
}

// Request is what a backend is asked.
type Request struct {
	Query string
	// Topic is what every item should name: the plan's topic, else its first subquery (Plan.topic).
	Topic string
	Limit int
	// Depth is the plan's depth, quick, standard or deep: how many pages a source that reads by pages reads.
	Depth string
	// From and To are the window: an item dated outside it is dropped.
	From, To time.Time
	// Web asks the web search chain, Fetch reads a page; nil: it cannot be asked.
	Web   WebSearch
	Fetch WebFetch
	// Pace waits for the backend's turn at a host, at least gap after the last call there, and gives the function
	// that ends its turn.
	Pace func(ctx context.Context, host string, gap time.Duration) (func(), error)
	// Resting is the rest an HTTP path is in, nil when it may be asked; Rest records a path's failure and gives until
	// when it rests. A path is one endpoint of a site, which rests on its own as last30days' Reddit paths do
	// (reddit_health.py:1-33, record and skip_reason), and is checked again once the call has its turn at the host,
	// as Agent-Reach checks a cooldown again inside its slot (runtime/dispatch.py:247-257).
	Resting func(path string) *SourceError
	Rest    func(path string, f *SourceError) time.Time
	// Now is the clock: a source's wait (Retry-After) counts from when its answer arrived, as last30days'
	// retry_delay_from_headers is read when the 429 comes back (lib/http.py:77-119); nil: the wall clock.
	Now func() time.Time
	// Run is the search this request is part of, shared by its streams; nil outside a search.
	Run *Run
	// Read waits for a signed-in account's turn at its site at its cadence (Pacer.Read); Session is the source's
	// account, nil for a source read without one (accounts.go).
	Read    func(ctx context.Context, host string, c Cadence) (func(), error)
	Session *Session
	// Wait waits in a read, between two looks at a page; nil: a timer.
	Wait func(ctx context.Context, d time.Duration) error
	// Key opens the owner's API key kept in the vault under a secret's name, at the moment of the call, so the key
	// is never part of what a Request prints; nil: no key can be read.
	Key func(ctx context.Context, secret string) (string, error)
}

func (r Request) wait(ctx context.Context, d time.Duration) error {
	if r.Wait == nil {
		return timerSleep(ctx, d)
	}

	return r.Wait(ctx, d)
}

func (r Request) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}

	return r.Now()
}

// Attempt is one backend tried for a stream, as Agent-Reach's meta.attempts (runtime/dispatch.py:255-290): its
// result, "ok" or a failure code (its own call's failure when it served in part, SourceError.own), what happened, and
// until when it rests.
type Attempt struct {
	Backend     string                `json:"backend"`
	Result      string                `json:"result"`
	Detail      string                `json:"detail,omitempty"`
	Provider    string                `json:"provider,omitempty"`
	WindowBasis websearch.WindowBasis `json:"window_basis,omitempty"`
	// Until is when it may be asked again, after a refusal or a rate limit.
	Until string `json:"until,omitempty"`
	// Skipped: not asked this time, because it rests, its probe failed or its site already refused.
	Skipped bool `json:"skipped,omitempty"`
	// transient: one of its providers failed in a way that comes back by itself (SourceError.transient).
	transient bool
	// failure is the backend's own failure beside the items it served (SourceError.own): kept as its error, not its
	// success (record).
	failure *SourceError
	// account: its failure is the account's state, shared with a backend that reads without it (SourceError.account).
	account bool
	// unset: its failure is a setup never done, no account ever signed in (SourceError.unset): it makes no stream
	// that only search cards serve partial (cardsOnly).
	unset bool
}

const resultOK = "ok"

// stream is one (subquery, source) stream: what it reported, and its items in the backend's order.
type stream struct {
	report   Stream
	subquery Subquery
	source   string
	items    []Item
	// off: the owner switched the source off while it ran; no backend was asked after.
	off bool
	// unverified are what a model said it found that its links did not bear out (Answer.Unverified).
	unverified []Item
	// req is what the stream's backends were asked; then and thenBackend, what a backend reads after the first pass.
	req         Request
	then        func(ctx context.Context) Result
	thenBackend string
}

// stopsHost are the codes after which the other backends of the same host are not asked in this search: Agent-Reach
// FINAL_CODES (runtime/result.py:33) less not_found and bad input, which are about the question, not the site.
func stopsHost(c Code) bool {
	return c == CodeNeedLogin || c == CodeRefused || c == CodeRateLimited || c == CodeLimitReached
}

// runStream reads one subquery from one source: its backends in order, the first that reads it serving
// (collect-then-pick, last30days _resolve_alternative, lib/backends.py:835-855; Agent-Reach run_action,
// dispatch.py:276-322). A backend that reads nothing in the window is not an answer: the next is asked, as the web
// search asks the next provider (websearch.search) and last30days backfills a thin Reddit (pipeline.py).
func (s *Service) runStream(ctx context.Context, p Platform, pin string, sq Subquery, req Request) stream {
	st := stream{subquery: sq, source: p.Name, report: Stream{Subquery: sq.Label}, req: req}

	var (
		stopped = map[string]*SourceError{}
		clean   bool
		failed  []Code
	)

	for _, b := range p.Backends {
		if pin != "" && b.Name != pin || pin == "" && b.OptIn {
			continue
		}

		id := p.Name + "/" + b.Name
		skip := func(f *SourceError) {
			a := Attempt{
				Backend: b.Name, Result: string(f.Code), Detail: f.Detail, Skipped: true, transient: f.transient,
				account: f.account, unset: f.unset,
			}
			if !f.Until.IsZero() {
				a.Until = f.Until.UTC().Format(time.RFC3339)
			}

			st.report.Tried = append(st.report.Tried, a)
			failed = append(failed, f.Code)
		}

		if stop, ok := stopped[b.Host]; ok {
			skip(&SourceError{Code: stop.Code, Detail: "its site refused this search a moment ago", unset: stop.unset})

			continue
		}

		// A backend without its key is not asked, nor reported, as the web search leaves a keyed provider without
		// a key out of its chain (websearch chain.go Link.Usable); one the plan pins says why it was not asked.
		if b.Key != nil && !s.hasKey(ctx, b.Key) {
			if pin != "" {
				skip(Fail(CodeBroken, "its API key is not in the vault: add it on the Social listening page"))
			}

			continue
		}

		if rest := s.restOf(id); rest != nil {
			skip(rest)

			continue
		}

		if b.Probe != nil {
			if f := b.Probe(req); f != nil {
				skip(f)

				continue
			}
		}

		// The owner's switch is read again before each read starts: once saved Off, no new read begins.
		if s.switchedOff(ctx, p.Name) {
			st.off = true

			return st
		}

		// The key it is asked with: a failure met with a key replaced meanwhile rests nothing (keys.go keyed).
		key := s.keyGeneration(id)
		res, err := b.Search(ctx, req)

		// And again once it answered, before the stream is settled and the read kept: a source switched off during its
		// last request answers nothing (review round 2 of PR #1322).
		if s.switchedOff(ctx, p.Name) {
			st.off = true

			return st
		}

		st.report.dropped.add(res.dropped)
		attempt := Attempt{Backend: b.Name, Detail: res.Detail, Provider: res.provider, WindowBasis: res.windowBasis}
		if err != nil {
			f := AsFailure(err)

			// The search itself was stopped: the backend did not fail on its own, so nothing rests on it, and no
			// further backend is asked with a context already done, as the web search chain neither rests a route
			// nor asks the next once its caller's context ends (websearch.go search; issue #1366).
			if ctx.Err() != nil {
				if !f.resting {
					f = &SourceError{
						Code: CodeTimeout, Detail: "the search was stopped before this source answered", transient: true,
					}
				}

				skip(f)

				break
			}

			if f.resting {
				skip(f)

				if stopsHost(f.Code) {
					stopped[b.Host] = f
				}

				continue
			}

			// A path's failure rests that path only (Request.Rest): the archive's 429 leaves web_arctic's web
			// discovery to the next stream, whose threads stay as the search showed them (last30days
			// reddit_hydrate.py:467-492).
			until := f.Until
			if !f.pathRest {
				until = s.restKeyed(id, key, f)
			}

			attempt.Result, attempt.Detail, attempt.transient, attempt.unset = string(f.Code), f.Detail, f.transient, f.unset
			if !until.IsZero() {
				attempt.Until = until.UTC().Format(time.RFC3339)
			}

			st.report.Tried = append(st.report.Tried, attempt)
			failed = append(failed, f.Code)

			s.logger.WarnContext(ctx, "a listening backend failed", slog.String("event", "listening.backend_failed"),
				slog.String("backend", id), slog.String("code", string(f.Code)), slog.String("detail", f.Detail))

			if stopsHost(f.Code) {
				stopped[b.Host] = f
			}

			if f.Code == CodeNotFound {
				break
			}

			continue
		}

		if res.Then != nil {
			st.then, st.thenBackend = res.Then, b.Name
		}

		st.unverified = append(st.unverified, s.stampUnverified(res.Unverified, p.Name, b.Name, sq.Label, req)...)
		st.report.Unverified = len(st.unverified)

		items := s.inWindow(res, p.Name, b.Name, sq.Label, req, &st.report.dropped)
		if f := res.Failed; f != nil && len(items) == 0 {
			if f.resting {
				skip(f)

				continue
			}

			// Nothing left beside the failure: it is the stream's, rested as the failure path above rests one, so
			// a block met after some output still keeps the next search away (review round 4 of PR #1321).
			until := f.Until
			if !f.pathRest {
				until = s.restKeyed(id, key, f)
			}

			attempt.Result, attempt.Detail, attempt.unset = string(f.Code), joinDetail(res.Detail, f.Detail), f.unset
			if !until.IsZero() {
				attempt.Until = until.UTC().Format(time.RFC3339)
			}

			st.report.Tried = append(st.report.Tried, attempt)
			failed = append(failed, f.Code)

			if stopsHost(f.Code) {
				stopped[b.Host] = f
			}

			continue
		}

		if len(items) == 0 {
			clean = true

			attempt.Result = string(CodeNoResults)
			st.report.Tried = append(st.report.Tried, attempt)

			continue
		}

		attempt.Result = resultOK
		if f := res.Failed; f != nil {
			// Read in part: the stream keeps the failure's code, so its source is partial.
			st.report.Code = f.Code
			attempt.Detail = joinDetail(res.Detail, "part not read: "+f.Error())
			attempt.account = f.account

			// The backend's own call failing is its attempt's result, in the search's answer as on its settings
			// line (issue #1395), its items still serving the stream.
			if f.own {
				attempt.Result, attempt.failure = string(f.Code), f
			}

			until := f.Until
			if f.restBackend {
				until = s.restKeyed(id, key, f)
			}

			if !until.IsZero() {
				attempt.Until = until.UTC().Format(time.RFC3339)
			}
		}

		st.report.Tried = append(st.report.Tried, attempt)
		st.report.ServedBy = b.Name
		st.report.Items = len(items)
		st.items = items
		st.cardsOnly()

		return st
	}

	// Nothing served: a clean zero when one backend read the window and found nothing, the most actionable
	// failure otherwise (last30days every_path_failed and failure_outcome, reddit_health.py:373-393).
	switch {
	case clean:
		st.report.Code = CodeNoResults
	case len(failed) > 0:
		st.report.Code = slices.MinFunc(failed, func(a, b Code) int { return specificity(a) - specificity(b) })
	default:
		detail := "no backend of this source can be asked"
		if pin == "" && slices.ContainsFunc(p.Backends, func(b Backend) bool { return b.OptIn }) {
			detail = "off by default: pin one of its backends (" + strings.Join(p.backendNames(), ", ") +
				") in `backends` to ask it"
		}

		st.report.Code = CodeBroken
		st.report.Tried = append(st.report.Tried, Attempt{
			Backend: "", Result: string(CodeBroken), Detail: detail, Skipped: true,
		})
	}

	return st
}

// inWindow keeps items dated inside the UTC calendar window. Undated web items require server bounds, unless the
// request has no window at all (no start: the live test's, as Agent-Reach's name none, channels/reddit.py:50): this
// departs from last30days, which keeps an undated keyless web item (date_window_basis keyless_current,
// web_search_keyless.py:480, normalize.py:56-64), and follows OpinionLens,
// which drops and counts an undated one (app/sidecar/report_dataset.py:233-237). A careers page's roles are kept
// whatever their date: a board is a snapshot of the roles open now, and an open role is current evidence however
// long ago it was posted (last30days normalize.py:142-148, "26 open roles filtered to 3 by a 30-day window"); the
// ranking still weighs its date.
func (s *Service) inWindow(res Result, source, backend, label string, req Request, dropped *Drops) []Item {
	now := s.now().UTC()

	var out []Item

	for _, it := range res.Items {
		// No window, the live test's (no start), drops nothing by date: a provider's date after today is still a
		// read (issue #1350), as the live tests of Agent-Reach name no window (channels/reddit.py:50).
		if source != SourceCareers && !req.From.IsZero() && !inDays(it.PublishedAt, req.From, req.To) {
			dropped.OutsideWindow++

			continue
		}

		if it.PublishedAt == nil && source == SourceWeb && !req.From.IsZero() &&
			res.windowBasis != websearch.WindowServerBounds {
			dropped.MissingDate++

			continue
		}

		if len(out) == req.Limit {
			continue
		}

		it.Source = source
		it.Backend = backend
		it.Subqueries = []string{label}
		it.FetchedAt = now
		it.ID = itemID(source, it.NativeID)

		it.DateConfidence = "low"
		if it.PublishedAt != nil {
			it.DateConfidence = "high"
		}

		it.body = it.Text
		it.Text = clip(it.Text, maxTextRunes)
		it.Title = strings.Join(strings.Fields(it.Title), " ")
		out = append(out, it)
	}

	return out
}

// runThen reads what a stream's backend reads after the first pass (Result.Then) and joins it to the stream: its items
// up to the stream's limit, its unverified items, its detail on the backend's attempt; a stream that had found
// nothing is served by it once it finds something.
func (s *Service) runThen(ctx context.Context, st *stream) {
	if st.then == nil {
		return
	}

	// A Then read is a read: the switch is read again before it starts and once it answered, as around each search
	// request (runStream), so a source switched off meanwhile answers nothing (issue #1530).
	if s.switchedOff(ctx, st.source) {
		st.off = true

		return
	}

	res := st.then(ctx)

	if s.switchedOff(ctx, st.source) {
		st.off = true

		return
	}

	st.unverified = append(st.unverified,
		s.stampUnverified(res.Unverified, st.source, st.thenBackend, st.subquery.Label, st.req)...)
	st.report.Unverified = len(st.unverified)

	if room := st.req; len(st.items) < room.Limit {
		room.Limit -= len(st.items)
		st.items = append(st.items,
			s.inWindow(res, st.source, st.thenBackend, st.subquery.Label, room, &st.report.dropped)...)
	}

	st.report.Items = len(st.items)

	for i := len(st.report.Tried) - 1; i >= 0; i-- {
		a := &st.report.Tried[i]
		if a.Backend != st.thenBackend || a.Skipped {
			continue
		}

		if res.Detail != "" {
			a.Detail = strings.TrimPrefix(a.Detail+"; then "+res.Detail, "; ")
		}

		if len(st.items) > 0 && st.report.ServedBy == "" {
			a.Result = resultOK
			st.report.ServedBy, st.report.Code = st.thenBackend, ""
		}

		break
	}

	// The items it joined count as the backend's own: the stream is weighed again (cardsOnly).
	if st.report.ServedBy != "" {
		st.cardsOnly()
	}
}

// cardsOnly makes a served stream partial when every item serving it is a search card (EvidenceSearchCard), counted
// after the window and before duplicates are merged, and a backend tried before the one serving it failed: asked and
// failed, or skipped for a rest, an earlier failure or the account's stop. Its code is the most specific of those
// failures (specificity), the failure of a setup never done (Attempt.unset) left out, and a clean zero is no failure.
// The source's posts were not read, so the coverage must not say they were (issue #1611). A stream that already
// failed in part (Result.Failed) keeps its own code; one with a single item that is not a card, an archive copy or a
// post read, stays as read. The state follows the items when they change (runThen), never a later full read (the
// semantic pass), the search having still missed part of the source. From: trend-opportunity-radar keeps a partial
// run's results and records its gap (sampling-contract.md:58, collection-pacing-contract.md:12); last30days marks a
// failure beside items partial (lib/schema.py record_failure and add_items) and keeps a setup not done apart
// (skipped-unconfigured); Agent-Reach keeps the failed attempts beside the public web results that serve
// (runtime/dispatch.py, public_web.py:79-85). The exact condition is inference, approved by the owner (2026-11-30).
func (st *stream) cardsOnly() {
	if st.report.Code != "" && !st.report.cards {
		return
	}

	st.report.Code, st.report.cards = "", false

	serving := -1

	for i, a := range st.report.Tried {
		if a.Backend == st.report.ServedBy && !a.Skipped {
			serving = i
		}
	}

	if len(st.items) == 0 || serving < 0 ||
		slices.ContainsFunc(st.items, func(it Item) bool { return it.Evidence != EvidenceSearchCard }) {
		return
	}

	var failed []Code

	for _, a := range st.report.Tried[:serving] {
		if a.unset || a.Result == resultOK || a.Result == string(CodeNoResults) {
			continue
		}

		failed = append(failed, Code(a.Result))
	}

	if len(failed) > 0 {
		st.report.Code = slices.MinFunc(failed, func(a, b Code) int { return specificity(a) - specificity(b) })
		st.report.cards = true
	}
}

// stampUnverified marks a model's unverified items as inWindow marks items, at most the request's limit, whatever
// their date: a date outside the window may be why one failed, and its date is a model's, so low.
func (s *Service) stampUnverified(items []Item, source, backend, label string, req Request) []Item {
	now := s.now().UTC()
	out := make([]Item, 0, min(len(items), req.Limit))

	for _, it := range items[:min(len(items), req.Limit)] {
		it.Source = source
		it.Backend = backend
		it.Subqueries = []string{label}
		it.FetchedAt = now
		it.ID = itemID(source, it.NativeID)
		it.DateConfidence = "low"
		it.Text = clip(it.Text, maxTextRunes)
		out = append(out, it)
	}

	return out
}

// inDays says an item's date is inside the window, by day as last30days compares them (normalize.py:66): from's day
// to to's day, both in; an undated item is.
func inDays(published *time.Time, from, to time.Time) bool {
	if published == nil {
		return true
	}

	day := published.UTC().Format(time.DateOnly)

	return day >= from.UTC().Format(time.DateOnly) && day <= to.UTC().Format(time.DateOnly)
}

// joinDetail joins two details, either of which may be empty.
func joinDetail(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "; " + b
	}
}

// worse is the more actionable of two failures, the first on a tie (Codes' order); nil is no failure.
func worse(a, b *SourceError) *SourceError {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case specificity(b.Code) < specificity(a.Code):
		return b
	default:
		return a
	}
}
