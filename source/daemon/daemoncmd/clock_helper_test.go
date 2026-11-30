package daemoncmd_test

import (
	"context"
	"fmt"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
)

// awaitTimers polls c every millisecond until at least n timers are pending on it, and returns
// nil. It returns an error naming the count pending when ctx ends first. The code under test
// never sleeps on the clock, so Pending counts only the timers armed by AfterFunc and neither
// fired nor stopped.
func awaitTimers(ctx context.Context, c *clocktest.Manual, n int) error {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for c.Pending() < n {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d timers pending, want %d: %w", c.Pending(), n, ctx.Err())
		case <-tick.C:
		}
	}
	return nil
}
