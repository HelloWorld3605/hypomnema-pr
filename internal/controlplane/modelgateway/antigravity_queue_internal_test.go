package modelgateway

import (
	"context"
	"testing"
	"time"
)

func queueState() (*antigravityState, func() time.Time) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	return newAntigravityState("", clock), clock
}

func enterAsync(a *antigravityState, ctx context.Context, clock func() time.Time) chan antigravityEntry {
	out := make(chan antigravityEntry, 1)

	go func() {
		_, r := a.enter(ctx, "acc", "m", clock)
		out <- r
	}()

	return out
}

func waitQueued(t *testing.T, a *antigravityState, n int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		got := 0
		if s := a.slots["acc"]; s != nil {
			got = len(s.queue)
		}
		a.mu.Unlock()

		if got == n {
			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatalf("queue never reached %d", n)
}

func TestAntigravitySecondRequestWaitsItsTurn(t *testing.T) {
	a, clock := queueState()
	if _, r := a.enter(context.Background(), "acc", "m", clock); r != antigravityEntered {
		t.Fatalf("first: %v", r)
	}

	second := enterAsync(a, context.Background(), clock)
	waitQueued(t, a, 1)

	select {
	case r := <-second:
		t.Fatalf("second ran with the first in flight: %v", r)
	default:
	}

	a.leave("acc")

	if r := <-second; r != antigravityEntered {
		t.Fatalf("second: %v", r)
	}
}

func TestAntigravityTenthRequestIsQueueFull(t *testing.T) {
	a, clock := queueState()
	a.enter(context.Background(), "acc", "m", clock)

	// The waiters leave when the test ends: none stays parked for the whole wait.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	for range antigravityQueueDepth {
		enterAsync(a, ctx, clock)
	}

	waitQueued(t, a, antigravityQueueDepth)

	if _, r := a.enter(context.Background(), "acc", "m", clock); r != antigravityQueueFull {
		t.Fatalf("10th: %v", r)
	}
}

func TestAntigravityCancelledWaiterFreesItsPlace(t *testing.T) {
	a, clock := queueState()
	a.enter(context.Background(), "acc", "m", clock)

	ctx, cancel := context.WithCancel(context.Background())
	gone := enterAsync(a, ctx, clock)
	waitQueued(t, a, 1)
	cancel()

	if r := <-gone; r != antigravityGone {
		t.Fatalf("canceled: %v", r)
	}

	waitQueued(t, a, 0)
}

func TestAntigravityWaiterGivesUpAfterTheWait(t *testing.T) {
	a, clock := queueState()
	a.queueWait = 10 * time.Millisecond
	a.enter(context.Background(), "acc", "m", clock)

	if _, r := a.enter(context.Background(), "acc", "m", clock); r != antigravityTimedOut {
		t.Fatalf("timed out: %v", r)
	}
}

func TestAntigravityWaiterFindingModelCoolingMovesOn(t *testing.T) {
	a, clock := queueState()
	a.enter(context.Background(), "acc", "m", clock)

	second := enterAsync(a, context.Background(), clock)
	waitQueued(t, a, 1)
	a.wait("acc", "m", Rest{Until: clock().Add(time.Minute)})
	a.leave("acc")

	if r := <-second; r != antigravityCooling {
		t.Fatalf("second: %v", r)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if len(a.slots) != 0 {
		t.Fatalf("slot not freed: %v", a.slots)
	}
}
