package resilience_test

import (
	"testing"
	"time"

	"go.vipengele.org/resilience"
)

func TestEventKindsAreDistinct(t *testing.T) {
	t.Parallel()

	kinds := []resilience.EventKind{
		resilience.EventAttemptStarted,
		resilience.EventAttemptFinished,
		resilience.EventRefused,
		resilience.EventTimeout,
		resilience.EventRetry,
		resilience.EventRetryExhausted,
	}
	seen := make(map[resilience.EventKind]bool, len(kinds))
	for _, k := range kinds {
		if k == "" || seen[k] {
			t.Errorf("event kind %q is empty or repeated", k)
		}
		seen[k] = true
	}
}

func TestEventDelayIsZeroUnlessSet(t *testing.T) {
	t.Parallel()

	var e resilience.Event
	if e.Delay != 0 {
		t.Errorf("zero Event Delay = %v, want 0", e.Delay)
	}
	e = resilience.Event{Kind: resilience.EventRetry, Delay: time.Second}
	if e.Delay != time.Second {
		t.Errorf("Event Delay = %v, want 1s", e.Delay)
	}
}
