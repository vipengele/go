package resilience_test

import (
	"testing"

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
		resilience.EventCircuitState,
	}
	seen := make(map[resilience.EventKind]bool, len(kinds))
	for _, k := range kinds {
		if k == "" || seen[k] {
			t.Errorf("event kind %q is empty or repeated", k)
		}
		seen[k] = true
	}
}
