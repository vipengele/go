package health

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/commons/clock/clocktest"
)

// ctxKey is the key of the value the withDeadline tests put on a parent context.
type ctxKey struct{}

// newManualClock returns a clocktest.Manual reading a fixed time.
func newManualClock() *clocktest.Manual {
	return clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
}

// checkDone fails the test unless ctx has ended with want.
func checkDone(t *testing.T, ctx context.Context, want error) {
	t.Helper()
	if !isClosed(ctx.Done()) {
		t.Fatalf("context not done, want it ended with %v", want)
	}
	if err := ctx.Err(); !errors.Is(err, want) {
		t.Errorf("Err() = %v, want %v", err, want)
	}
}

// checkLive fails the test when ctx has ended.
func checkLive(t *testing.T, ctx context.Context) {
	t.Helper()
	if isClosed(ctx.Done()) {
		t.Fatalf("context done with %v, want it live", ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		t.Errorf("Err() = %v, want nil", err)
	}
}

// checkDeadline fails the test unless ctx has the deadline want.
func checkDeadline(t *testing.T, ctx context.Context, want time.Time) {
	t.Helper()
	if got, ok := ctx.Deadline(); !ok || !got.Equal(want) {
		t.Errorf("Deadline() = %v, %t, want %v", got, ok, want)
	}
}

// settle yields until no more goroutines run than baseline, and fails the test when a bounded
// number of yields does not get it there.
func settle(t *testing.T, baseline int) {
	t.Helper()
	for range 1_000_000 {
		if runtime.NumGoroutine() <= baseline {
			return
		}
		runtime.Gosched()
	}
	t.Errorf("%d goroutines remain, want at most %d", runtime.NumGoroutine(), baseline)
}

func TestWithDeadlineOnTheSystemClockIsAContextWithTimeout(t *testing.T) {
	ctx, cancel := withDeadline(clock.System(), context.Background(), time.Minute)
	defer cancel()
	if _, custom := ctx.(*clockContext); custom {
		t.Fatal("withDeadline on the system clock returned its own context")
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > time.Minute {
		t.Errorf("Deadline() = %v, %t, want at most a minute away", deadline, ok)
	}
}

func TestWithDeadlineOnAManualClockIsItsOwnContext(t *testing.T) {
	manual := newManualClock()
	ctx, cancel := withDeadline(manual, context.Background(), time.Minute)
	defer cancel()
	if _, custom := ctx.(*clockContext); !custom {
		t.Fatalf("withDeadline on a clocktest.Manual returned %T, want *clockContext", ctx)
	}
	checkDeadline(t, ctx, manual.Now().Add(time.Minute))
	checkLive(t, ctx)
}

func TestWithDeadlineTakesTheParentsEarlierDeadline(t *testing.T) {
	clock := newManualClock()
	parent, cancelParent := withDeadline(clock, context.Background(), time.Second)
	defer cancelParent()
	ctx, cancel := withDeadline(clock, parent, time.Hour)
	defer cancel()

	want, _ := parent.Deadline()
	checkDeadline(t, ctx, want)
	clock.Advance(time.Second)
	<-ctx.Done()
	if err := ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Err() = %v, want context.DeadlineExceeded from the parent", err)
	}
}

func TestWithDeadlineKeepsItsOwnEarlierDeadline(t *testing.T) {
	clock := newManualClock()
	parent, cancelParent := withDeadline(clock, context.Background(), time.Hour)
	defer cancelParent()
	ctx, cancel := withDeadline(clock, parent, time.Second)
	defer cancel()

	checkDeadline(t, ctx, clock.Now().Add(time.Second))
}

func TestWithDeadlineExpiresWhenTheClockReachesTheDeadline(t *testing.T) {
	clock := newManualClock()
	ctx, cancel := withDeadline(clock, context.Background(), time.Minute)
	defer cancel()

	clock.Advance(time.Minute - time.Nanosecond)
	checkLive(t, ctx)
	clock.Advance(time.Nanosecond)
	checkDone(t, ctx, context.DeadlineExceeded)
	if n := clock.Pending(); n != 0 {
		t.Errorf("%d timers pending after the deadline, want none", n)
	}
}

func TestWithDeadlineEndsWithTheParentAndCarriesItsCause(t *testing.T) {
	clock := newManualClock()
	cause := errors.New("parent cause")
	parent, cancelParent := context.WithCancelCause(context.Background())
	ctx, cancel := withDeadline(clock, parent, time.Minute)
	defer cancel()

	cancelParent(cause)
	<-ctx.Done()
	checkDone(t, ctx, context.Canceled)
	if got := context.Cause(ctx); !errors.Is(got, cause) {
		t.Errorf("Cause() = %v, want the parent's cause %v", got, cause)
	}
	// The timer is stopped once the parent has ended the context, and its firing changes nothing.
	awaitNoTimers(t, clock)
	clock.Advance(time.Minute)
	checkDone(t, ctx, context.Canceled)
}

func TestWithDeadlineOfAnEndedParentHasEndedWithItsCause(t *testing.T) {
	clock := newManualClock()
	cause := errors.New("parent cause")
	parent, cancelParent := context.WithCancelCause(context.Background())
	cancelParent(cause)
	ctx, cancel := withDeadline(clock, parent, time.Minute)
	defer cancel()

	checkDone(t, ctx, context.Canceled)
	if got := context.Cause(ctx); !errors.Is(got, cause) {
		t.Errorf("Cause() = %v, want the parent's cause %v", got, cause)
	}
	if n := clock.Pending(); n != 0 {
		t.Errorf("%d timers armed for an ended parent, want none", n)
	}
}

func TestWithDeadlineOfNoTimeHasExpired(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		clock := newManualClock()
		ctx, cancel := withDeadline(clock, context.Background(), d)
		checkDone(t, ctx, context.DeadlineExceeded)
		checkDeadline(t, ctx, clock.Now().Add(d))
		if n := clock.Pending(); n != 0 {
			t.Errorf("d=%v: %d timers armed, want none", d, n)
		}
		cancel()
		checkDone(t, ctx, context.DeadlineExceeded)
	}
}

func TestWithDeadlineFirstEndWins(t *testing.T) {
	clock := newManualClock()
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancel := withDeadline(clock, parent, time.Minute)

	clock.Advance(time.Minute)
	checkDone(t, ctx, context.DeadlineExceeded)
	cancelParent()
	cancel()
	checkDone(t, ctx, context.DeadlineExceeded)
}

// stopRecordingClock is a clocktest.Manual that records what each stop of a timer reports.
type stopRecordingClock struct {
	*clocktest.Manual
	stops *[]bool
}

func (c *stopRecordingClock) AfterFunc(d time.Duration, f func()) func() bool {
	stop := c.Manual.AfterFunc(d, f)
	return func() bool {
		stopped := stop()
		*c.stops = append(*c.stops, stopped)
		return stopped
	}
}

func TestWithDeadlineCancelStopsBothWatchers(t *testing.T) {
	baseline := runtime.NumGoroutine()
	clock := newManualClock()
	var stops []bool
	stopping := &stopRecordingClock{Manual: clock, stops: &stops}
	parent := &stopCountingContext{Context: context.Background(), done: make(chan struct{})}
	ctx, cancel := withDeadline(stopping, parent, time.Minute)

	cancel()
	checkDone(t, ctx, context.Canceled)
	if !slices.Equal(stops, []bool{true}) {
		t.Errorf("timer stops reported %v, want [true]", stops)
	}
	if parent.stops != 1 {
		t.Errorf("parent watcher stopped %d times after cancel, want once", parent.stops)
	}
	if n := clock.Pending(); n != 0 {
		t.Errorf("%d timers pending after cancel, want none", n)
	}
	clock.Advance(time.Minute)
	cancel()
	checkDone(t, ctx, context.Canceled)
	if parent.stops != 1 {
		t.Errorf("parent watcher stopped %d times after a second cancel, want once", parent.stops)
	}
	settle(t, baseline)
}

func TestWithDeadlineDelegatesValuesToTheParent(t *testing.T) {
	parent := context.WithValue(context.Background(), ctxKey{}, "run")
	ctx, cancel := withDeadline(newManualClock(), parent, time.Minute)
	defer cancel()
	if got := ctx.Value(ctxKey{}); got != "run" {
		t.Errorf("Value() = %v, want the parent's value", got)
	}
}

func TestWithDeadlineIsSafeForEveryOrderOfTimerParentAndCancel(t *testing.T) {
	baseline := runtime.NumGoroutine()
	for i := range 300 {
		clock := newManualClock()
		parent, cancelParent := context.WithCancel(context.Background())
		ctx, cancel := withDeadline(clock, parent, time.Second)

		ends := []func(){
			cancel,
			cancelParent,
			func() { clock.Advance(time.Second) },
			func() { _, _ = ctx.Err(), ctx.Value(ctxKey{}) },
		}
		k := i % len(ends)
		ends = append(ends[k:], ends[:k]...)
		var wg sync.WaitGroup
		for _, end := range ends {
			wg.Go(end)
		}
		wg.Wait()

		<-ctx.Done()
		if err := ctx.Err(); !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("run %d: Err() = %v, want context.Canceled or context.DeadlineExceeded", i, err)
		}
		awaitNoTimers(t, clock)
	}
	settle(t, baseline)
}

// firingClock is a clock.Clock whose AfterFunc runs f before it returns, so a deadline ends its
// context before withDeadline has recorded the stop functions. It counts the calls of each stop.
type firingClock struct {
	*clocktest.Manual
	stops int
}

func (c *firingClock) AfterFunc(_ time.Duration, f func()) func() bool {
	f()
	return func() bool {
		c.stops++
		return false
	}
}

// stopCountingContext is a live context whose AfterFunc, which context.AfterFunc calls, counts
// the calls of the stop it returns. Its Done is a channel of its own, so that context.AfterFunc
// takes it for a custom context rather than one of the standard library.
type stopCountingContext struct {
	context.Context
	done  chan struct{}
	stops int
}

func (c *stopCountingContext) Done() <-chan struct{} { return c.done }

func (c *stopCountingContext) AfterFunc(func()) func() bool {
	return func() bool {
		c.stops++
		return true
	}
}

func TestWithDeadlineEndedBeforeItsWatchersAreRecordedStopsThem(t *testing.T) {
	clock := &firingClock{Manual: newManualClock()}
	parent := &stopCountingContext{Context: context.Background(), done: make(chan struct{})}
	ctx, cancel := withDeadline(clock, parent, time.Minute)
	defer cancel()

	checkDone(t, ctx, context.DeadlineExceeded)
	if parent.stops != 1 || clock.stops != 1 {
		t.Errorf("parent watcher stopped %d times and timer %d times, want each once", parent.stops, clock.stops)
	}
	cancel()
	checkDone(t, ctx, context.DeadlineExceeded)
	if parent.stops != 1 || clock.stops != 1 {
		t.Errorf("after cancel: parent watcher stopped %d times and timer %d times, want each once",
			parent.stops, clock.stops)
	}
}
