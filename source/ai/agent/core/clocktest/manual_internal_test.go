package clocktest

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
	"weak"
)

// TestAdvanceReleasesWokenSleepers checks that Advance drops its reference to every sleep it wakes,
// so a clock that lives for a whole test run does not keep each finished sleep reachable.
func TestAdvanceReleasesWokenSleepers(t *testing.T) {
	m := NewManual(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	done := make(chan error, 1)
	go func() { done <- m.Sleep(t.Context(), time.Second) }()
	for m.Pending() == 0 {
		runtime.Gosched()
	}
	m.mu.Lock()
	woken := weak.Make(m.sleepers[0])
	m.mu.Unlock()

	m.Advance(time.Second)
	if err := <-done; err != nil {
		t.Fatalf("Sleep: %v", err)
	}
	runtime.GC()
	if woken.Value() != nil {
		t.Errorf("the woken sleep is still reachable from the clock")
	}
	runtime.KeepAlive(m)
}

// TestCancellationReleasesTheSleeper checks that a Sleep ended by its context leaves no reference
// to it in the clock, so a clock that lives for a whole test run does not keep it reachable.
func TestCancellationReleasesTheSleeper(t *testing.T) {
	m := NewManual(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- m.Sleep(ctx, time.Second) }()
	for m.Pending() == 0 {
		runtime.Gosched()
	}
	m.mu.Lock()
	cancelled := weak.Make(m.sleepers[0])
	m.mu.Unlock()

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep = %v, want context.Canceled", err)
	}
	runtime.GC()
	if cancelled.Value() != nil {
		t.Errorf("the cancelled sleep is still reachable from the clock")
	}
	runtime.KeepAlive(m)
}

// TestPendingLeavesOutASleepWhoseContextHasEnded checks the count while the cancelled sleep is still
// registered. The sleeper has no goroutine, so nothing removes it before Pending reads the list.
func TestPendingLeavesOutASleepWhoseContextHasEnded(t *testing.T) {
	m := NewManual(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	m.sleepers = []*sleeper{{ctx: ctx, at: m.now.Add(time.Second), wake: make(chan struct{})}}
	if got := m.Pending(); got != 1 {
		t.Fatalf("Pending() = %d before the cancellation, want 1", got)
	}

	cancel()
	if got := m.Pending(); got != 0 {
		t.Errorf("Pending() = %d after the cancellation, want 0", got)
	}
}

// TestAdvanceGivesAnEndedSleepItsContextError checks that a sleep whose context has ended before
// Advance wakes it returns the context's error, whichever ready case it takes.
func TestAdvanceGivesAnEndedSleepItsContextError(t *testing.T) {
	m := NewManual(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := &sleeper{ctx: ctx, at: m.now.Add(time.Second), wake: make(chan struct{})}
	m.sleepers = append(m.sleepers, s)

	m.Advance(time.Second)
	// Both of wait's cases are ready, and select picks one at random on each call.
	for range 100 {
		if err := m.wait(s); !errors.Is(err, context.Canceled) {
			t.Fatalf("wait = %v, want context.Canceled", err)
		}
	}
}
