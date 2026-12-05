package resilience_test

import (
	"context"
	"errors"
	"fmt"
	"time"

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
