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

// Acquire takes a place, or fails at once when too many wait. The returned func releases it, once.
func (m *Manager) Acquire(ctx context.Context) (func(), error) {
	m.mu.Lock()
	if m.waiters >= m.maxWait {
		m.mu.Unlock()

		return nil, ErrBusy
	}

	m.waiters++
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.waiters--
		m.mu.Unlock()
	}()

	timer := time.NewTimer(m.waitTime)
	defer timer.Stop()

	select {
	case m.sem <- struct{}{}:
		return sync.OnceFunc(func() { <-m.sem }), nil
	case <-timer.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
