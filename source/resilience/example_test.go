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
