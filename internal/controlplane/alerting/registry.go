package alerting

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Source looks at one system and reports what is wrong there (Versus's core.SignalSource,
// pkg/core/agent_signal.go:45).
type Source interface {
	// Name names the source; it is the Source of its findings' fingerprints and its row in the store, so it stays
	// the same across restarts.
	Name() string
	// Collect returns every condition that holds now. A fingerprint of the source that it leaves out, or returns
	// resolved, no longer holds, as a series missing from a Grafana evaluation. since is the start of its last read
	// that succeeded, zero before the first, for a source that reads only what is new. An error leaves every finding
	// of the source as it is: missing data is never "nothing is wrong" (decision 8 of #1757).
	Collect(ctx context.Context, since time.Time) ([]Finding, error)
}

// Timing is when a source is read and how its findings move, Grafana's rule interval, For and KeepFiringFor
// (pkg/services/ngalert/models/alert_rule.go; state/state.go:348-470).
type Timing struct {
	// Every is how often the source is read: a whole number of BaseInterval, at least one.
	Every time.Duration
	// For is how long a condition must hold before its finding fires; until then it is pending and nobody is told.
	// Zero fires at once.
	For time.Duration
	// KeepFiringFor is how long a finding keeps firing after its condition stopped holding, recovering, before it
	// resolves; seen again meanwhile, it fires on without a new notice. Zero resolves at once.
	KeepFiringFor time.Duration
	// Repeat is how long a firing finding stays untold before it is told again, Alertmanager's repeat_interval set
	// per route (dispatch/route.go RouteOpts.RepeatInterval). Zero is ResendDelay; NoRepeat tells a finding once
	// per episode, on firing, escalation and resolve only (Versus's "once per increase",
	// src/in-development/aws-finops-agent.md:76-78).
	Repeat time.Duration
}

// NoRepeat is the Repeat of a source whose findings are never told again while they fire on.
const NoRepeat time.Duration = -1

// Registry holds the sources the scheduler may read, each once by its name (Versus's signalsources.Register,
// pkg/signalsources/registry.go:65-78, which refuses an empty name and a second registration). Whether a source is
// read is the owner's switch in the store; a source that is registered and switched off is never read.
type Registry struct {
	mu      sync.Mutex
	sources map[string]registered
}

type registered struct {
	source Source
	timing Timing
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{sources: map[string]registered{}}
}

// Register adds a source with its timing.
func (r *Registry) Register(s Source, t Timing) error {
	if s == nil || s.Name() == "" {
		return errors.New("alerting: a source needs a name")
	}

	if t.Every < BaseInterval || t.Every%BaseInterval != 0 || t.For < 0 || t.KeepFiringFor < 0 ||
		(t.Repeat < 0 && t.Repeat != NoRepeat) {
		return fmt.Errorf("alerting: source %s is read every whole multiple of %s, and waits no negative time",
			s.Name(), BaseInterval)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, dup := r.sources[s.Name()]; dup {
		return fmt.Errorf("alerting: source %s is registered twice", s.Name())
	}

	r.sources[s.Name()] = registered{source: s, timing: t}

	return nil
}

// list returns the registered sources by name.
func (r *Registry) list() []registered {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]registered, 0, len(r.sources))
	for _, s := range r.sources {
		out = append(out, s)
	}

	slices.SortFunc(out, func(a, b registered) int { return strings.Compare(a.source.Name(), b.source.Name()) })

	return out
}
