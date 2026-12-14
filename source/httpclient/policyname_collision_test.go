package httpclient

import (
	"testing"
	"time"

	"go.vipengele.org/httpclient/httpclienttest"
	"go.vipengele.org/resilience"
)

// A chain keeps one Filter per name, and a direct constructor names its Filter after its policy and
// kind. Policies of different kinds that share a name are each kept or refused when the Client is
// built: a Client built without error holds every Filter it was given, so none of its policies is
// dropped unseen.
func TestSamePolicyNameOnDifferentKindsIsNotSilentlyDropped(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		pair func(t *testing.T) (Filter, Filter)
	}{
		{name: "retry and circuit breaker", pair: retryAndBreaker},
		{name: "timeout and bulkhead", pair: timeoutAndBulkhead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			first, second := tc.pair(t)

			c, err := New(WithEngine(httpclienttest.New(t)), WithFilter(first), WithFilter(second))
			if err != nil {
				return
			}

			if got := len(c.cfg.chain.filters); got != 2 {
				t.Errorf("New built a Client with %d Filter(s) from two policies of different kinds both named %q; want an error or both Filters",
					got, "payments")
			}
		})
	}
}

func retryAndBreaker(t *testing.T) (Filter, Filter) {
	t.Helper()

	b, err := resilience.FixedBackoff(time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	retry, err := resilience.NewRetry("payments", resilience.RetryConfig{MaxAttempts: 2, Backoff: b})
	if err != nil {
		t.Fatal(err)
	}

	breaker, err := resilience.NewCircuitBreaker("payments", breakerConfig())
	if err != nil {
		t.Fatal(err)
	}

	retryFilter, err := RetryFilter(retry)
	if err != nil {
		t.Fatal(err)
	}

	breakerFilter, err := CircuitBreakerFilter(breaker)
	if err != nil {
		t.Fatal(err)
	}

	return retryFilter, breakerFilter
}

func timeoutAndBulkhead(t *testing.T) (Filter, Filter) {
	t.Helper()

	timeout, err := resilience.NewTimeout("payments", time.Second)
	if err != nil {
		t.Fatal(err)
	}

	bulkhead, err := resilience.NewBulkhead("payments", resilience.BulkheadConfig{MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}

	timeoutFilter, err := TimeoutFilter(timeout)
	if err != nil {
		t.Fatal(err)
	}

	bulkheadFilter, err := BulkheadFilter(bulkhead)
	if err != nil {
		t.Fatal(err)
	}

	return timeoutFilter, bulkheadFilter
}
