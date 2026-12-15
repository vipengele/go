package resilience_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"go.vipengele.org/commons/logging"
	"go.vipengele.org/resilience"
)

// A call that returns within the timeout hands back its value and its own error.
func ExampleNewTimeout() {
	p, err := resilience.NewTimeout("lookup", time.Minute)
	if err != nil {
		fmt.Println(err)
		return
	}

	v, err := resilience.Execute(context.Background(), p, func(context.Context) (string, error) {
		return "found", nil
	})
	fmt.Println(v, err)
	// Output: found <nil>
}

// A call still running when the deadline passes is refused; the refusal names the policy and the
// reason, and matches context.DeadlineExceeded.
func ExampleNewTimeout_refusal() {
	p, err := resilience.NewTimeout("lookup", time.Millisecond)
	if err != nil {
		fmt.Println(err)
		return
	}

	err = p.Do(context.Background(), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})

	var re *resilience.RefusalError
	if errors.As(err, &re) {
		fmt.Println(re.Policy, re.Reason)
	}
	fmt.Println(errors.Is(err, context.DeadlineExceeded))
	// Output:
	// lookup timeout
	// true
}

// A call is retried with the delays of its backoff until it succeeds or the attempts run out.
func ExampleNewRetry() {
	backoff, err := resilience.ExponentialBackoff(time.Millisecond, 2, 10*time.Millisecond)
	if err != nil {
		fmt.Println(err)
		return
	}
	p, err := resilience.NewRetry("fetch", resilience.RetryConfig{MaxAttempts: 3, Backoff: backoff})
	if err != nil {
		fmt.Println(err)
		return
	}

	calls := 0
	v, err := resilience.Execute(context.Background(), p, func(context.Context) (string, error) {
		calls++
		if calls < 3 {
			return "", errors.New("unavailable")
		}
		return "fetched", nil
	})
	fmt.Println(v, err, calls)
	// Output: fetched <nil> 3
}

// A call override replaces the retry predicate for one call, here to keep an error of the
// caller's own from being retried.
func ExampleWithRetryPredicate() {
	backoff, err := resilience.FixedBackoff(time.Millisecond)
	if err != nil {
		fmt.Println(err)
		return
	}
	p, err := resilience.NewRetry("fetch", resilience.RetryConfig{MaxAttempts: 5, Backoff: backoff})
	if err != nil {
		fmt.Println(err)
		return
	}

	errNotFound := errors.New("not found")
	ctx := resilience.WithRetryPredicate(context.Background(), func(a resilience.Attempt) bool {
		return !errors.Is(a.Err, errNotFound)
	})

	calls := 0
	err = p.Do(ctx, func(context.Context) error {
		calls++
		return errNotFound
	})
	fmt.Println(err, calls)
	// Output: not found 1
}

// A breaker opens once enough of the calls in its window have failed, and then refuses calls
// without running them.
func ExampleNewCircuitBreaker() {
	cb, err := resilience.NewCircuitBreaker("payments", resilience.CircuitConfig{
		FailureRate:   0.5,
		WindowCalls:   10,
		MinCalls:      2,
		OpenFor:       time.Minute,
		HalfOpenCalls: 1,
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	for range 2 {
		_ = cb.Do(context.Background(), func(context.Context) error { return errors.New("unavailable") })
	}
	fmt.Println(cb.State())

	err = cb.Do(context.Background(), func(context.Context) error { return nil })
	var re *resilience.RefusalError
	if errors.As(err, &re) {
		fmt.Println(re.Policy, re.Reason)
	}
	// Output:
	// open
	// payments circuit open
}

// A call override changes what counts as a failure for one call, here to keep a caller's own error
// from opening the circuit.
func ExampleWithFailurePredicate() {
	cb, err := resilience.NewCircuitBreaker("lookup", resilience.CircuitConfig{
		FailureRate:   1,
		WindowCalls:   1,
		MinCalls:      1,
		OpenFor:       time.Minute,
		HalfOpenCalls: 1,
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	errNotFound := errors.New("not found")
	ctx := resilience.WithFailurePredicate(context.Background(), func(a resilience.Attempt) bool {
		return !errors.Is(a.Err, errNotFound)
	})
	_ = cb.Do(ctx, func(context.Context) error { return errNotFound })
	fmt.Println(cb.State())
	// Output: closed
}

// A rate limiter lets a number of calls through per period and refuses a call that would wait
// longer than its limit, saying how long until permits are available.
func ExampleNewRateLimiter() {
	rl, err := resilience.NewRateLimiter("search", resilience.RateLimitConfig{
		Permits: 2,
		Period:  time.Second,
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	fmt.Println(rl.TryAcquire(1), rl.TryAcquire(1))

	err = rl.TryAcquire(1)
	var re *resilience.RefusalError
	if errors.As(err, &re) {
		fmt.Println(re.Policy, re.Reason, re.Permits, re.RetryAfter > 0)
	}
	// Output:
	// <nil> <nil>
	// search rate limit 1 true
}

// A bulkhead limits how many operations run at once and refuses a call that finds no place and no
// room in its queue.
func ExampleNewBulkhead() {
	bh, err := resilience.NewBulkhead("export", resilience.BulkheadConfig{MaxConcurrent: 1})
	if err != nil {
		fmt.Println(err)
		return
	}

	err = bh.Do(context.Background(), func(ctx context.Context) error {
		fmt.Println("free places inside:", bh.Available())

		// A second call while the place is held finds no queue and is refused.
		inner := bh.Do(ctx, func(context.Context) error { return nil })
		var re *resilience.RefusalError
		if errors.As(inner, &re) {
			fmt.Println(re.Policy, re.Reason)
		}
		return nil
	})
	fmt.Println(err, bh.Available())
	// Output:
	// free places inside: 0
	// export bulkhead full
	// <nil> 1
}

// A policy set layers configuration and builds a pipeline from the kinds configured under a name.
func ExamplePolicySet_Pipeline() {
	set, err := resilience.NewPolicySet(
		resilience.WithKindDefaults(func(c *resilience.TimeoutConfig) { c.Duration = 2 * time.Second }),
		resilience.WithNameConfig("payments", func(c *resilience.RetryConfig) { c.MaxAttempts = 2 }),
		resilience.WithNameConfig("payments", func(c *resilience.BulkheadConfig) { c.MaxConcurrent = 4 }),
	)
	if err != nil {
		fmt.Println(err)
		return
	}

	// The kind is inferred from a modifier; a call without one names it.
	if _, err := resilience.Get[resilience.TimeoutConfig](set, "payments"); err != nil {
		fmt.Println(err)
		return
	}

	p, err := set.Pipeline("payments")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(set.Kinds("payments"))
	fmt.Println(p.Name())
	// Output:
	// [retry timeout bulkhead]
	// payments/retry>payments/timeout>payments/bulkhead
}

// Compose runs a call through its members, the first outermost.
func ExampleCompose() {
	timeout, _ := resilience.NewTimeout("lookup", time.Minute)
	bulkhead, _ := resilience.NewBulkhead("lookup", resilience.BulkheadConfig{MaxConcurrent: 2})

	p, err := resilience.Compose(bulkhead, timeout)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Name(), p.Do(context.Background(), func(context.Context) error { return nil }))
	// Output: lookup>lookup <nil>
}

// SlogListener writes the events of a policy to a logger, at a level that follows the kind.
func ExampleSlogListener() {
	logger := logging.Wrap(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}), logging.HandlerOptions{})

	backoff, err := resilience.FixedBackoff(time.Millisecond)
	if err != nil {
		fmt.Println(err)
		return
	}
	p, err := resilience.NewRetry("fetch", resilience.RetryConfig{MaxAttempts: 2, Backoff: backoff},
		resilience.WithListener(resilience.SlogListener(logger)))
	if err != nil {
		fmt.Println(err)
		return
	}

	err = p.Do(context.Background(), func(context.Context) error { return errors.New("unavailable") })
	fmt.Println(err)
	// Output:
	// level=WARN msg=retry policy=fetch attempt=1 err=unavailable delay=1ms
	// level=ERROR msg="retry exhausted" policy=fetch attempt=2 err=unavailable
	// unavailable
}
