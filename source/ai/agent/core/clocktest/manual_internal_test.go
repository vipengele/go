package clocktest

import (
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
