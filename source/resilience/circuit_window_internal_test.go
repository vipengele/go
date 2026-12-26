package resilience

import (
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
)

func assertCounts(t *testing.T, w window, wantCalls, wantFailures int) {
	t.Helper()

	calls, failures := w.counts()
	if calls != wantCalls || failures != wantFailures {
		t.Errorf("counts = (%d calls, %d failures), want (%d, %d)", calls, failures, wantCalls, wantFailures)
	}
}

func TestCountWindowKeepsTheLastCalls(t *testing.T) {
	t.Parallel()

	w := newCountWindow(3)
	assertCounts(t, w, 0, 0)

	w.record(true)
	w.record(false)
	assertCounts(t, w, 2, 1)

	w.record(false)
	assertCounts(t, w, 3, 1)

	// The failure is the oldest outcome and leaves the window.
	w.record(false)
	assertCounts(t, w, 3, 0)

	w.record(true)
	w.record(true)
	assertCounts(t, w, 3, 2)

	// Wrapping around the ring keeps the counts equal to a recount of the last three outcomes.
	w.record(true)
	w.record(false)
	w.record(false)
	assertCounts(t, w, 3, 1)
}

func TestCountWindowOfOneHoldsTheLastOutcome(t *testing.T) {
	t.Parallel()

	w := newCountWindow(1)
	w.record(true)
	assertCounts(t, w, 1, 1)
	w.record(false)
	assertCounts(t, w, 1, 0)
}

func TestCountWindowResetEmptiesIt(t *testing.T) {
	t.Parallel()

	w := newCountWindow(2)
	w.record(true)
	w.record(true)
	w.reset()
	assertCounts(t, w, 0, 0)

	w.record(false)
	assertCounts(t, w, 1, 0)
}

func TestTimeWindowExpiresBucketsAsTheClockAdvances(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(time.Unix(1000, 0))
	w := newTimeWindow(clk, 10*time.Second) // a bucket covers one second

	w.record(true)
	clk.Advance(time.Second)
	w.record(false)
	clk.Advance(time.Second)
	w.record(true)
	assertCounts(t, w, 3, 2)

	// 7 seconds on, the first outcome is 9 seconds old and still inside the window.
	clk.Advance(7 * time.Second)
	assertCounts(t, w, 3, 2)

	// One more second and its bucket has gone, the others remain.
	clk.Advance(time.Second)
	assertCounts(t, w, 2, 1)

	clk.Advance(time.Second)
	assertCounts(t, w, 1, 1)

	clk.Advance(time.Second)
	assertCounts(t, w, 0, 0)
}

func TestTimeWindowBeforeUnixEpoch(t *testing.T) {
	t.Parallel()

	t.Run("negative slice number", func(t *testing.T) {
		clk := clocktest.New(time.Unix(-2, 0))
		w := newTimeWindow(clk, 10*time.Second)
		w.record(true)
		assertCounts(t, w, 1, 1)
		clk.Advance(10 * time.Second)
		w.record(false)
		assertCounts(t, w, 1, 0)
	})

	t.Run("fractional second before epoch", func(t *testing.T) {
		clk := clocktest.New(time.Unix(-1, int64(999*time.Millisecond)))
		w := newTimeWindow(clk, 10*time.Second)
		w.record(true)
		clk.Advance(9 * time.Second)
		assertCounts(t, w, 1, 1)
		clk.Advance(time.Millisecond)
		assertCounts(t, w, 0, 0)
	})
}

func TestTimeWindowReusesASlotAfterAFullTurn(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(time.Unix(1000, 0))
	w := newTimeWindow(clk, 10*time.Second)

	w.record(true)
	clk.Advance(10 * time.Second) // the same slot, a full turn later
	w.record(false)
	assertCounts(t, w, 1, 0)
}

func TestTimeWindowCountsOutcomesWithinOneBucketTogether(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(time.Unix(1000, 0))
	w := newTimeWindow(clk, 10*time.Second)

	w.record(true)
	clk.Advance(100 * time.Millisecond)
	w.record(true)
	w.record(false)
	assertCounts(t, w, 3, 2)
}

func TestTimeWindowResetEmptiesIt(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(time.Unix(1000, 0))
	w := newTimeWindow(clk, 10*time.Second)
	w.record(true)
	w.reset()
	assertCounts(t, w, 0, 0)
}

func TestTimeWindowOfATinySpanHasABucketWidthOfOneNanosecond(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(time.Unix(1000, 0))
	w := newTimeWindow(clk, time.Nanosecond)
	w.record(true)
	assertCounts(t, w, 1, 1)
	clk.Advance(time.Duration(timeBuckets) * time.Nanosecond)
	assertCounts(t, w, 0, 0)
}
