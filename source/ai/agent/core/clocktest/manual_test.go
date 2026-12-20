package clocktest_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	agent "go.vipengele.org/ai/agent/core"
	"go.vipengele.org/ai/agent/core/clocktest"
)

// waitLimit bounds every wait in these tests, so that a Sleep that never returns or a Pending
// count that is never reached fails the test instead of hanging it.
const waitLimit = 10 * time.Second

func start() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

// sleepResult runs Sleep in a goroutine and returns the channel its error arrives on.
func sleepResult(ctx context.Context, c agent.Clock, d time.Duration) <-chan error {
	done := make(chan error, 1)
	go func() { done <- c.Sleep(ctx, d) }()
	return done
}

func await(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(waitLimit):
		t.Fatalf("Sleep did not return within %v", waitLimit)
		return nil
	}
}

func awaitPending(t *testing.T, c *clocktest.Manual, n int) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for c.Pending() != n {
		if time.Now().After(deadline) {
			t.Fatalf("Pending() = %d after %v, want %d", c.Pending(), waitLimit, n)
		}
		runtime.Gosched()
	}
}

func assertNotReturned(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("Sleep returned %v before the clock reached its deadline", err)
	default:
	}
}

func TestNowReadsTheStartUntilAdvanced(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	if got := c.Now(); !got.Equal(start()) {
		t.Fatalf("Now() = %v, want %v", got, start())
	}
	c.Advance(90 * time.Second)
	c.Advance(0)
	if got, want := c.Now(), start().Add(90*time.Second); !got.Equal(want) {
		t.Fatalf("Now() after Advance = %v, want %v", got, want)
	}
}

func TestSleepWakesWhenTheClockReachesTheDeadline(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	done := sleepResult(t.Context(), c, time.Minute)
	awaitPending(t, c, 1)

	c.Advance(59 * time.Second)
	assertNotReturned(t, done)
	if c.Pending() != 1 {
		t.Fatalf("Pending() = %d before the deadline, want 1", c.Pending())
	}

	c.Advance(time.Second)
	if err := await(t, done); err != nil {
		t.Fatalf("Sleep = %v, want nil", err)
	}
	if c.Pending() != 0 {
		t.Fatalf("Pending() = %d after waking, want 0", c.Pending())
	}
}

func TestAdvanceWakesOnlyTheSleepsItReaches(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	short := sleepResult(t.Context(), c, time.Second)
	long := sleepResult(t.Context(), c, time.Hour)
	awaitPending(t, c, 2)

	c.Advance(time.Minute)
	if err := await(t, short); err != nil {
		t.Fatalf("short Sleep = %v, want nil", err)
	}
	assertNotReturned(t, long)
	awaitPending(t, c, 1)

	c.Advance(time.Hour)
	if err := await(t, long); err != nil {
		t.Fatalf("long Sleep = %v, want nil", err)
	}
}

func TestSleepReturnsTheContextErrorWhenItEnds(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	ctx, cancel := context.WithCancel(t.Context())
	done := sleepResult(ctx, c, time.Minute)
	awaitPending(t, c, 1)

	cancel()
	if err := await(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep = %v, want context.Canceled", err)
	}
	if c.Pending() != 0 {
		t.Fatalf("Pending() = %d after cancel, want 0", c.Pending())
	}
}

// TestSleepEndedByItsContextBeforeAnAdvanceReturnsTheContextError checks that a Sleep whose context
// ends before an Advance reaches its deadline returns the context's error, whichever of the two the
// sleeping goroutine sees first. It repeats the race so that both orders occur.
func TestSleepEndedByItsContextBeforeAnAdvanceReturnsTheContextError(t *testing.T) {
	t.Parallel()
	for range 200 {
		c := clocktest.NewManual(start())
		ctx, cancel := context.WithCancel(t.Context())
		done := sleepResult(ctx, c, time.Minute)
		awaitPending(t, c, 1)

		cancel()
		c.Advance(time.Minute)
		if err := await(t, done); !errors.Is(err, context.Canceled) {
			t.Fatalf("Sleep = %v, want context.Canceled", err)
		}
	}
}

func TestSleepWithAnEndedContextReturnsAtOnce(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Sleep(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep = %v, want context.Canceled", err)
	}
	if c.Pending() != 0 {
		t.Fatalf("Pending() = %d, want 0", c.Pending())
	}
}

func TestSleepOfZeroOrLessReturnsAtOnce(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	for _, d := range []time.Duration{0, -time.Second} {
		if err := c.Sleep(t.Context(), d); err != nil {
			t.Fatalf("Sleep(%v) = %v, want nil", d, err)
		}
	}
}

func TestAdvanceWithANegativeDurationPanics(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	defer func() {
		if recover() == nil {
			t.Fatal("Advance(-1s) did not panic")
		}
	}()
	c.Advance(-time.Second)
}

func TestConcurrentSleepsAndAdvances(t *testing.T) {
	t.Parallel()
	c := clocktest.NewManual(start())
	const n = 32
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { errs[i] = c.Sleep(t.Context(), time.Duration(i+1)*time.Second) })
	}
	awaitPending(t, c, n)
	for range n {
		wg.Go(func() {
			c.Advance(time.Second)
			_ = c.Now()
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("Sleep %d = %v, want nil", i, err)
		}
	}
	if got, want := c.Now(), start().Add(n*time.Second); !got.Equal(want) {
		t.Errorf("Now() = %v, want %v", got, want)
	}
}
