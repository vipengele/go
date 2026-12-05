package resilience

import (
	"testing"
	"time"
)

// A timer that fires after its waiter left the queue, which a real clock allows when the stop
// function loses the race, signals nothing and leaves the queue alone.
func TestBulkheadExpireIgnoresAWaiterThatLeft(t *testing.T) {
	t.Parallel()

	bh, err := NewBulkhead("bulkhead", BulkheadConfig{MaxConcurrent: 1, MaxQueue: 1, MaxWait: time.Second})
	if err != nil {
		t.Fatalf("NewBulkhead: %v", err)
	}

	w := &bulkheadWaiter{signal: make(chan bulkheadOutcome, 1)}
	bh.expire(w)

	if len(w.signal) != 0 {
		t.Errorf("a waiter that left was signalled %d times, want 0", len(w.signal))
	}
}
