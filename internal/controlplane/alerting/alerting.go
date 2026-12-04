package alerting

import (
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/alertingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// BaseInterval is the scheduler's tick, Grafana's base interval of 10 s (schedule/jitter_test.go:18); a source's
// Every is a whole number of it.
const BaseInterval = 10 * time.Second

// ResendDelay is how long a firing finding stays untold before it is told again: Alertmanager's
// repeat_interval (dispatch/route.go DefaultRouteOpts, 4 h). Grafana's 30 s ResendDelay (state/manager.go:23) is what
// its state manager resends to an Alertmanager, which then repeats to people every repeat_interval; here the owner
// is told directly.
const ResendDelay = 4 * time.Hour

// Store is what the alerting layer keeps: orchestration/alertingstore's Store.
type Store interface {
	Observe(ctx context.Context, o alertingstore.Observation, state alertingstore.State) (
		alertingstore.Finding, bool, error)
	SetState(ctx context.Context, id string, from, to alertingstore.State) error
	Resolve(ctx context.Context, id string) error
	RecordNotice(ctx context.Context, id string, severity alertingstore.Severity) error
	GetFinding(ctx context.Context, id string) (alertingstore.Finding, error)
	ListOpen(ctx context.Context, source string) ([]alertingstore.Finding, error)
	ListSources(ctx context.Context) ([]alertingstore.Source, error)
	RecordCollected(ctx context.Context, name, connection string, at time.Time) error
	TakeWake(ctx context.Context, name string, every time.Duration) (bool, error)
	GetSource(ctx context.Context, name string) (alertingstore.Source, error)
	UpdateSource(ctx context.Context, name string,
		fn func(current alertingstore.SourceSettings) (alertingstore.SourceSettings, error),
	) (alertingstore.Source, error)
	ListRecent(ctx context.Context, source string, limit int) ([]alertingstore.Finding, error)
}

// Config is what the alerting layer is built from.
type Config struct {
	Store    Store
	Registry *Registry
	// Destinations are told of the findings whose labels they match.
	Destinations []Destination
	// Bots starts the turn of a source's Bot that a new or escalated finding wakes (decision 10 of #1757); nil
	// wakes none.
	Bots Bots
	// Directory checks the Connection and the Bot the owner names for a source; nil refuses every one.
	Directory Directory
	Logger    *slog.Logger
}

// Alerting reads the switched-on sources on their intervals and tells the destinations what fired, escalated and
// resolved.
type Alerting struct {
	store        Store
	registry     *Registry
	destinations []Destination
	bots         Bots
	directory    Directory
	logger       *slog.Logger

	mu sync.Mutex
	// running are the sources whose read has not ended.
	running map[string]bool
	// attempts is each source's last read since the server started, kept in memory as Prometheus keeps a target's
	// last scrape and its error (scrape/target.go) and Grafana a rule's last evaluation and error
	// (state/manager.go StatesToRuleStatus); the store keeps only the last read that succeeded.
	attempts map[string]attempt
	wg       sync.WaitGroup
}

// attempt is a source's last read: when its tick was, the Connection it read, and why it failed, nil when it got
// fresh data.
type attempt struct {
	at         time.Time
	connection string
	err        error
}

// New returns the alerting layer.
func New(cfg Config) *Alerting {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}

	if cfg.Registry == nil {
		cfg.Registry = NewRegistry()
	}

	return &Alerting{
		store: cfg.Store, registry: cfg.Registry, destinations: cfg.Destinations, bots: cfg.Bots,
		directory: cfg.Directory, logger: cfg.Logger, running: map[string]bool{}, attempts: map[string]attempt{},
	}
}

// Run reads the sources until ctx ends, then waits for the reads under way, which see ctx end. With no source
// registered it only waits for ctx.
//
// The ticks are Grafana's (schedule/ticker/ticker.go:48-80): aligned on BaseInterval and each one taken, late ones
// at once. On each, the sources that are registered and switched on in the store are read whose turn it is: a source
// read every N ticks is read on the ticks whose number modulo N is its offset, a hash of its name modulo N, so
// sources with one interval spread over it (Grafana's processTick and jitterOffsetInTicks, schedule/schedule.go:377-379,
// schedule/jitter.go:46-60). A source still being read when its turn comes again skips that turn, as Grafana drops
// an evaluation while one runs (schedule/alert_rule.go:208-226).
func (a *Alerting) Run(ctx context.Context) {
	if len(a.registry.list()) == 0 {
		<-ctx.Done()

		return
	}

	defer a.wg.Wait()

	last := startTick(time.Now())

	for {
		next := last.Add(BaseInterval)

		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case <-timer.C:
		}

		last = next
		a.tick(ctx, next)
	}
}

// startTick is the last tick at or before t (Grafana's ticker.GetStartTick).
func startTick(t time.Time) time.Time {
	nano := t.UnixNano()

	return time.Unix(0, nano-nano%BaseInterval.Nanoseconds())
}

// tick starts the reads whose turn it is.
func (a *Alerting) tick(ctx context.Context, at time.Time) {
	sources, err := a.store.ListSources(ctx)
	if err != nil {
		a.logger.WarnContext(ctx, "the alerting sources were not read", slog.String("event", "alerting.sources_failed"),
			slog.Any("error", err))

		return
	}

	on := map[string]alertingstore.Source{}

	for _, s := range sources {
		if s.Enabled {
			on[s.Name] = s
		}
	}

	number := at.UnixNano() / BaseInterval.Nanoseconds()

	for _, r := range a.registry.list() {
		settings, enabled := on[r.source.Name()]
		if !enabled || !turn(r.source.Name(), r.timing.Every, number) || !a.claim(r.source.Name()) {
			continue
		}

		a.wg.Go(func() {
			defer a.release(r.source.Name())

			a.collect(ctx, r, settings, at)
		})
	}
}

// turn says whether a source read every every is read on tick number.
func turn(name string, every time.Duration, number int64) bool {
	ticks := int64(every / BaseInterval)
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))

	return number%ticks == int64(h.Sum32())%ticks
}

func (a *Alerting) claim(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.running[name] {
		return false
	}

	a.running[name] = true

	return true
}

func (a *Alerting) release(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	delete(a.running, name)
}

// collect reads one source and moves its findings. A read that failed changes nothing, not even its since. A read
// that got no fresh data but returned findings over the last good data (Collected.Failed) moves them, and is not
// recorded as a read that succeeded. What the read covered is recorded only for the Connection it read: after the
// owner switched the source to another one meanwhile, the store records nothing (the store's RecordCollected).
// Every read, whatever its end, is the source's last attempt (attempts).
func (a *Alerting) collect(ctx context.Context, r registered, settings alertingstore.Source, at time.Time) {
	name := r.source.Name()

	read := Read{Connection: settings.Connection}
	if settings.LastCollectedAt != nil {
		read.Since = *settings.LastCollectedAt
	}

	got, err := r.source.Collect(ctx, read)
	if err != nil {
		a.attempted(name, attempt{at: at, connection: settings.Connection, err: err})
		a.logger.WarnContext(ctx, "an alerting source was not read", slog.String("event", "alerting.collect_failed"),
			slog.String("source", name), slog.Any("error", err))

		return
	}

	a.evaluate(ctx, r, settings.Bot, got)
	a.attempted(name, attempt{at: at, connection: settings.Connection, err: got.Failed})

	if got.Failed != nil {
		a.logger.WarnContext(ctx, "an alerting source got no fresh data; its findings were judged over the last good "+
			"data", slog.String("event", "alerting.collect_stale"), slog.String("source", name),
			slog.Any("error", got.Failed))

		return
	}

	if err := a.store.RecordCollected(ctx, name, settings.Connection, at); err != nil {
		a.logger.WarnContext(ctx, "an alerting source's read was not recorded",
			slog.String("event", "alerting.collected_failed"), slog.String("source", name), slog.Any("error", err))
	}
}

func (a *Alerting) attempted(name string, at attempt) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.attempts[name] = at
}

// evaluate moves a source's findings by what it found: Grafana's state machine (state/state.go:348-470) over the
// store's rows.
//
//   - Seen, a finding opens pending when the rule has a For, else firing; pending, it fires once it has been seen
//     for For; recovering, it fires again at once (resultAlerting, state.go:408-470).
//   - Not seen, a pending finding resolves untold; a firing one recovers when the rule has a KeepFiringFor, else
//     resolves; a recovering one resolves once it has recovered for KeepFiringFor (resultNormal, state.go:348-406).
//
// Only the open findings within the read's Scope are judged, and each finding the read returns is given the Scope's
// labels. What is told is decided by tell and resolve; bot is the Bot a firing finding's first notice or escalation
// wakes, empty for none.
func (a *Alerting) evaluate(ctx context.Context, r registered, bot string, got Collected) {
	name := r.source.Name()
	seen := map[Fingerprint]bool{}

	for _, f := range got.Findings {
		f.Source = name
		f.Labels = withScope(f.Labels, got.Scope)
		if f.Status == StatusResolved || seen[f.Fingerprint] {
			continue
		}

		// A finding the store refuses still counts as seen: what a source found is never taken for nothing.
		seen[f.Fingerprint] = true

		a.seen(ctx, r.timing, bot, f)
	}

	open, err := a.store.ListOpen(ctx, name)
	if err != nil {
		a.failed(ctx, "listing the open findings", name, err)

		return
	}

	for _, f := range open {
		if !seen[f.Fingerprint] && matches(got.Scope, f.Labels) {
			a.unseen(ctx, r.timing, f)
		}
	}
}

// withScope is labels with the scope's labels, a new map.
func withScope(labels, scope map[string]string) map[string]string {
	if len(scope) == 0 {
		return labels
	}

	out := make(map[string]string, len(labels)+len(scope))
	maps.Copy(out, labels)
	maps.Copy(out, scope)

	return out
}

func (a *Alerting) seen(ctx context.Context, timing Timing, bot string, f Finding) {
	initial := alertingstore.StateFiring
	if timing.For > 0 {
		initial = alertingstore.StatePending
	}

	row, opened, err := a.store.Observe(ctx, alertingstore.Observation{
		Fingerprint: f.Fingerprint, Title: f.Title, Severity: f.Severity, Labels: f.Labels, Blocks: f.Blocks,
	}, initial)
	if err != nil {
		a.failed(ctx, "observing a finding", f.Source, err)

		return
	}

	if !opened && row.State != alertingstore.StateFiring {
		if row.State == alertingstore.StatePending && time.Since(row.StartsAt) < timing.For {
			return
		}

		if !a.move(ctx, row, alertingstore.StateFiring) {
			return
		}

		row.State = alertingstore.StateFiring
	}

	if row.State == alertingstore.StateFiring {
		a.tell(ctx, timing, bot, row)
	}
}

func (a *Alerting) unseen(ctx context.Context, timing Timing, f alertingstore.Finding) {
	switch f.State {
	case alertingstore.StatePending:
		a.resolve(ctx, f)
	case alertingstore.StateFiring:
		if timing.KeepFiringFor <= 0 {
			a.resolve(ctx, f)

			return
		}

		// A recovering finding wakes no Bot: only a firing one's first notice or escalation does.
		if a.move(ctx, f, alertingstore.StateRecovering) {
			a.tell(ctx, timing, "", f)
		}
	case alertingstore.StateRecovering:
		if time.Since(f.StateChangedAt) >= timing.KeepFiringFor {
			a.resolve(ctx, f)

			return
		}

		a.tell(ctx, timing, "", f)
	case alertingstore.StateResolved:
	}
}

// move moves an open finding to another open state, and says whether it moved.
func (a *Alerting) move(ctx context.Context, row alertingstore.Finding, to alertingstore.State) bool {
	if err := a.store.SetState(ctx, row.ID, row.State, to); err != nil {
		a.failed(ctx, "moving a finding to "+string(to), row.Source, err)

		return false
	}

	return true
}

// NoticeKind is why the owner is told of a finding.
type NoticeKind string

// The notices: Grafana's NeedsSending (state/state.go:621-641) with Versus's escalation (pkg/storage/memory.go,
// RecordDetectionOccurrence: an initial notice, then one when the observed severity rises above the highest handled).
const (
	// NoticeFiring is the first notice of a firing finding.
	NoticeFiring NoticeKind = "firing"
	// NoticeEscalated is a finding whose severity rose above the highest it was told at.
	NoticeEscalated NoticeKind = "escalated"
	// NoticeRepeat is a finding still firing ResendDelay after it was last told.
	NoticeRepeat NoticeKind = "repeat"
	// NoticeResolved is a told finding that resolved; it is sent once.
	NoticeResolved NoticeKind = "resolved"
)

// Notice is what a destination is told.
type Notice struct {
	Kind    NoticeKind
	Finding Finding
}

// tell tells the owner of a firing or recovering finding when it needs telling. Whether it was told is read from the
// severity of its last notice, which the store keeps, never from times: a finding with none was never told (the
// first notice), one whose severity is above it is told again (an escalation, Versus's highest notified severity),
// and only then is the time of the last notice compared with the source's Repeat, ResendDelay by default, unless it
// is NoRepeat. The notice is recorded before it is sent, as Grafana sets LastSentAt and persists it before sending
// (state/manager.go:443-454), so a restart never tells it twice; a stop between the two loses that one notice.
//
// A first notice or an escalation then wakes bot, when one is named, under the source's rate limit (wake); a repeat
// never does, nor does a resolve, and a recovering finding's notice is told with no Bot. The wake-up follows the recorded notice, so a restart never wakes twice either.
func (a *Alerting) tell(ctx context.Context, timing Timing, bot string, f alertingstore.Finding) {
	repeat := timing.Repeat
	if repeat == 0 {
		repeat = ResendDelay
	}

	var kind NoticeKind

	switch {
	case f.NotifiedSeverity == "":
		kind = NoticeFiring
	case rank(f.Severity) > rank(f.NotifiedSeverity):
		kind = NoticeEscalated
	case repeat > 0 && f.NotifiedAt != nil && time.Since(*f.NotifiedAt) >= repeat:
		kind = NoticeRepeat
	default:
		return
	}

	if err := a.store.RecordNotice(ctx, f.ID, highest(f.NotifiedSeverity, f.Severity)); err != nil {
		a.failed(ctx, "recording a notice", f.Source, err)

		return
	}

	n := Notice{Kind: kind, Finding: findingOf(f)}
	a.send(ctx, n)

	if kind == NoticeFiring || kind == NoticeEscalated {
		a.wake(ctx, bot, n)
	}
}

// resolve ends an open finding and tells the owner once when he was told it fired. The resolve is the record: of two
// that race, the one the store refuses as already resolved tells nothing, and a resolved finding is never read
// again, so the resolved notice is sent at most once without comparing times. A finding never told, pending ones
// among them, resolves untold, as Grafana sets ResolvedAt only for a state that was firing (state/state.go:699-710)
// and Beszel sends "up" only after "down" (internal/alerts/alerts_status.go).
func (a *Alerting) resolve(ctx context.Context, f alertingstore.Finding) {
	err := a.store.Resolve(ctx, f.ID)

	switch {
	case errors.Is(err, storeerr.ErrConflict):
		return
	case err != nil:
		a.failed(ctx, "resolving a finding", f.Source, err)

		return
	}

	if f.NotifiedSeverity == "" {
		return
	}

	if err := a.store.RecordNotice(ctx, f.ID, f.NotifiedSeverity); err != nil {
		a.failed(ctx, "recording a resolved notice", f.Source, err)
	}

	if resolved, err := a.store.GetFinding(ctx, f.ID); err == nil {
		f = resolved
	} else {
		a.failed(ctx, "reading a resolved finding", f.Source, err)
		f.State = alertingstore.StateResolved
	}

	a.send(ctx, Notice{Kind: NoticeResolved, Finding: findingOf(f)})
}

// send tells every destination whose match the finding's labels hold.
func (a *Alerting) send(ctx context.Context, n Notice) {
	for _, d := range a.destinations {
		if !matches(d.Match(), n.Finding.Labels) {
			continue
		}

		if err := d.Send(ctx, n); err != nil {
			a.logger.WarnContext(ctx, "a finding was not told", slog.String("event", "alerting.send_failed"),
				slog.String("destination", d.Name()), slog.String("source", n.Finding.Source),
				slog.String("rule", n.Finding.Rule), slog.Any("error", err))
		}
	}
}

func (a *Alerting) failed(ctx context.Context, what, source string, err error) {
	a.logger.WarnContext(ctx, "alerting failed "+what, slog.String("event", "alerting.store_failed"),
		slog.String("source", source), slog.Any("error", err))
}
