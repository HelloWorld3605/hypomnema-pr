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

// holding is a context whose attempt holds acc_other's place until its breaker outcome is noted (slotsAfterOutcome).
func holding(t *testing.T, a *antigravityState) context.Context {
	t.Helper()

	if r := a.acquire(context.Background(), "acc_other"); r != antigravityEntered {
		t.Fatalf("acc_other: %v", r)
	}

	ctx := context.WithValue(context.Background(), slotsHeldKey{}, &slotsHeld{})
	slotsAfterOutcome(ctx, func() { a.leave("acc_other") })

	return ctx
}

func held(a *antigravityState, account string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.slots[account] != nil
}

// Waiters on one account take its place in the order they came.
func TestAntigravityWaitersTakeThePlaceInOrder(t *testing.T) {
	a, clock := queueState()
	a.enter(context.Background(), "acc", "m", clock)

	order := make(chan int, 3)

	for i := range 3 {
		go func() {
			if _, r := a.enter(context.Background(), "acc", "m", clock); r != antigravityEntered {
				t.Errorf("waiter %d: %v", i, r)
			}

			order <- i
		}()

		waitQueued(t, a, i+1)
	}

	for want := range 3 {
		a.leave("acc")

		if got := <-order; got != want {
			t.Fatalf("waiter %d took the place before waiter %d", got, want)
		}
	}
}

// Review of PR #1978 (P1): a request that must wait for an account's place first frees the place it holds of another
// account, so two requests moving on to each other's account never wait for each other.
func TestAntigravityWaiterFreesThePlaceItHoldsOfAnotherAccount(t *testing.T) {
	a, clock := queueState()
	a.enter(context.Background(), "acc", "m", clock)

	ctx := holding(t, a)
	second := enterAsync(a, ctx, clock)
	waitQueued(t, a, 1)

	deadline := time.Now().Add(5 * time.Second)
	for held(a, "acc_other") {
		if time.Now().After(deadline) {
			t.Fatal("the waiter still holds acc_other's place")
		}

		time.Sleep(time.Millisecond)
	}

	a.leave("acc")

	if r := <-second; r != antigravityEntered {
		t.Fatalf("second: %v", r)
	}
}

// A request that finds the account free goes at once and keeps the place it holds of another account until its
// breaker outcome is noted (slotsAfterOutcome).
func TestAntigravityRequestFindingThePlaceFreeKeepsTheOneItHolds(t *testing.T) {
	a, clock := queueState()

	ctx := holding(t, a)
	if _, r := a.enter(ctx, "acc", "m", clock); r != antigravityEntered {
		t.Fatalf("enter: %v", r)
	}

	if !held(a, "acc_other") {
		t.Fatal("acc_other's place was freed before the breaker outcome")
	}

	ctx.Value(slotsHeldKey{}).(*slotsHeld).flush() //nolint:forcetypeassert // holding's own value

	if held(a, "acc_other") {
		t.Fatal("acc_other's place was not freed by the outcome")
	}
}

// A waiter that frees the place it held still gives up after its wait when the account's place does not come.
func TestAntigravityWaiterHoldingAnotherPlaceStillTimesOut(t *testing.T) {
	a, clock := queueState()
	a.queueWait = 10 * time.Millisecond
	a.enter(context.Background(), "acc", "m", clock)

	if _, r := a.enter(holding(t, a), "acc", "m", clock); r != antigravityTimedOut {
		t.Fatalf("timed out: %v", r)
	}

	if held(a, "acc_other") {
		t.Fatal("the waiter kept acc_other's place")
	}
}
