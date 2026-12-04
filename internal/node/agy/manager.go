package agy

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Ported from 9router-go's internal/acp/agy/manager.go (MIT): every knob an explicit cap.

const (
	// managerMaxWorkers is how many turns run at once on a node.
	managerMaxWorkers = 4
	// managerMaxWaiters is how many turns may wait for a place; more are refused at once.
	managerMaxWaiters = 32
	// managerWait is how long a turn waits for a place.
	managerWait = 30 * time.Second
)

// ErrBusy says every place is taken and the wait ran out, or too many wait already.
var ErrBusy = errors.New("every agy worker of the node is busy")

// Manager bounds the turns that run at once.
type Manager struct {
	mu       sync.Mutex
	sem      chan struct{}
	waiters  int
	maxWait  int
	waitTime time.Duration
}

// NewManager is a Manager with 9router-go's defaults for the zero values.
func NewManager(workers, waiters int, wait time.Duration) *Manager {
	if workers <= 0 {
		workers = managerMaxWorkers
	}

	if waiters <= 0 {
		waiters = managerMaxWaiters
	}

	if wait <= 0 {
		wait = managerWait
	}

	return &Manager{sem: make(chan struct{}, workers), maxWait: waiters, waitTime: wait}
}

// Admit counts the turn as a waiter, or fails at once when too many wait, and bounds everything the turn waits for
// (its account's worker and then a place) by one wait. The returned context ends at that deadline; done frees the
// waiter and the deadline, once.
func (m *Manager) Admit(ctx context.Context) (context.Context, func(), error) {
	m.mu.Lock()
	if m.waiters >= m.maxWait {
		m.mu.Unlock()

		return nil, nil, ErrBusy
	}

	m.waiters++
	m.mu.Unlock()

	wctx, cancel := context.WithTimeout(ctx, m.waitTime)

	return wctx, sync.OnceFunc(func() {
		cancel()
		m.mu.Lock()
		m.waiters--
		m.mu.Unlock()
	}), nil
}

// take waits for a place within ctx, which Admit bounded.
func (m *Manager) take(ctx context.Context) (func(), error) {
	select {
	case m.sem <- struct{}{}:
		return sync.OnceFunc(func() { <-m.sem }), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Acquire takes a place, or fails at once when too many wait. The returned func releases it, once.
func (m *Manager) Acquire(ctx context.Context) (func(), error) {
	wctx, done, err := m.Admit(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	release, err := m.take(wctx)

	return release, busyOnDeadline(ctx, err)
}

// busyOnDeadline turns the end of Admit's deadline, while the caller's own context lives, into ErrBusy.
func busyOnDeadline(parent context.Context, err error) error {
	if err != nil && parent.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return ErrBusy
	}

	return err
}
