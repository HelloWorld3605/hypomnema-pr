package subscription

import (
	"context"
	"log/slog"
	"slices"
	"time"
)

const (
	limitHistoryQueue   = 128
	limitHistoryTimeout = time.Second
	limitHistoryLogGap  = time.Minute
)

type limitReading struct {
	accountID string
	windows   []Window
	omitted   []string
	readAt    time.Time
}

// LimitReadingWriter persists a single parsed window from an account's limits.
type LimitReadingWriter func(ctx context.Context, accountID, windowName string, usedPercent float64,
	resetsAt, readAt time.Time) error

type limitHistory struct {
	readings chan limitReading
	dropped  chan struct{}
}

// StartLimitHistory starts the best-effort recorder. Call it once before serving requests.
// The returned channel closes when the recorder stops.
func (s *Service) StartLimitHistory(ctx context.Context, write LimitReadingWriter) <-chan struct{} {
	history := &limitHistory{
		readings: make(chan limitReading, limitHistoryQueue),
		dropped:  make(chan struct{}, 1),
	}
	s.limitHistory = history

	done := make(chan struct{})
	go func() {
		defer close(done)
		history.run(ctx, s.logger, write)
	}()

	return done
}

func (s *Service) noteLimitReading(accountID string, windows []Window, omitted []string, readAt time.Time) {
	history := s.limitHistory
	if history == nil || (len(windows) == 0 && len(omitted) == 0) {
		return
	}

	// The limits response can still be used by callers after this returns.
	reading := limitReading{
		accountID: accountID, windows: slices.Clone(windows), omitted: slices.Clone(omitted), readAt: readAt,
	}
	select {
	case history.readings <- reading:
	default:
		select {
		case history.dropped <- struct{}{}:
		default:
		}
	}
}

// LimitReading is one window of an account as the history last stored it.
type LimitReading struct {
	AccountID   string
	WindowName  string
	UsedPercent float64
	ResetsAt    time.Time
	ReadAt      time.Time
}

// LimitReadingLoader reads the last stored limit windows for every account.
type LimitReadingLoader func(ctx context.Context) ([]LimitReading, error)

// LoadLimitHistory reads what the history last stored of the accounts' windows before the service serves its first
// request, so a restarted control plane still keeps a used-up window's account out until its reset (issue #1826).
// A read error is logged and ignored so a transient failure does not prevent startup.
func (s *Service) LoadLimitHistory(ctx context.Context, load LimitReadingLoader) {
	readings, err := load(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "the subscription limit history was not read back",
			slog.String("error", err.Error()))

		return
	}

	s.RestoreLimitReadings(readings)
}

// RestoreLimitReadings keeps what the history last stored of each account's windows before the service serves its
// first request, so a used-up window still keeps its account out after a restart (issue #1826). A window is kept
// as the answer's headers would have kept it: what the vendor said, when it said it.
func (s *Service) RestoreLimitReadings(readings []LimitReading) {
	at := make(map[string]time.Time, len(readings))
	windows := make(map[string][]Window, len(readings))

	for _, r := range readings {
		if r.UsedPercent < 0 {
			continue
		}

		resetsAt := r.ResetsAt
		if !resetsAt.After(time.Unix(0, 0)) {
			resetsAt = time.Time{}
		}

		windows[r.AccountID] = append(windows[r.AccountID],
			Window{Name: r.WindowName, UsedPercent: r.UsedPercent, ResetsAt: resetsAt})

		if r.ReadAt.After(at[r.AccountID]) {
			at[r.AccountID] = r.ReadAt
		}
	}

	for id, ws := range windows {
		heard := Limits{Windows: ws, ReadAt: at[id]}
		s.changeLimits(id, func(e *limitsEntry) { e.heard = heard })
	}
}

func (h *limitHistory) run(ctx context.Context, logger *slog.Logger, write LimitReadingWriter) {
	var nextFailureLog, nextDropLog time.Time

	// A reading already dequeued or still queued when the recorder stops finishes writing under its own per-window
	// deadline, instead of failing with context.Canceled mid-shutdown (issues #1826, #1838).
	writeBase := context.WithoutCancel(ctx)
	store := func(reading limitReading) {
		for _, w := range reading.windows {
			// Each window has its own deadline, so a slow write does not skip the others.
			writeCtx, cancel := context.WithTimeout(writeBase, limitHistoryTimeout)
			err := write(writeCtx, reading.accountID, w.Name, w.UsedPercent, w.ResetsAt, reading.readAt)
			cancel()
			if now := time.Now(); err != nil && !now.Before(nextFailureLog) {
				logger.WarnContext(writeBase, "subscription limit history write failed",
					slog.String("event", "subscription.limit_history_write_failed"),
					slog.String("account", reading.accountID), slog.String("error", err.Error()))
				nextFailureLog = now.Add(limitHistoryLogGap)
			}
		}

		for _, name := range reading.omitted {
			writeCtx, cancel := context.WithTimeout(writeBase, limitHistoryTimeout)
			err := write(writeCtx, reading.accountID, name, -1, time.Time{}, reading.readAt)
			cancel()
			if now := time.Now(); err != nil && !now.Before(nextFailureLog) {
				logger.WarnContext(writeBase, "subscription limit history write failed",
					slog.String("event", "subscription.limit_history_write_failed"),
					slog.String("account", reading.accountID), slog.String("error", err.Error()))
				nextFailureLog = now.Add(limitHistoryLogGap)
			}
		}
	}

	// Readings already queued when the recorder stops are written first: the last one before a restart is what the
	// restarted control plane keeps of a used-up window (issue #1826). Each write keeps its own deadline.
	defer func() {
		for {
			select {
			case reading := <-h.readings:
				store(reading)
			default:
				return
			}
		}
	}()

	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case reading := <-h.readings:
			store(reading)
		case <-h.dropped:
			if now := time.Now(); !now.Before(nextDropLog) {
				logger.WarnContext(ctx, "subscription limit history queue full, readings dropped",
					slog.String("event", "subscription.limit_history_queue_full"))
				nextDropLog = now.Add(limitHistoryLogGap)
			}
		}
	}
}
