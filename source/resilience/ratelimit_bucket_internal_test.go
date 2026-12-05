package resilience

import (
	"math"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
)

func bucketStart() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }

func assertReserve(t *testing.T, b *bucket, n int, maxWait, wantWait time.Duration, want reserveOutcome) {
	t.Helper()

	wait, got := b.reserve(n, maxWait)
	if got != want || wait != wantWait {
		t.Errorf("reserve(%d, %v) = (%v, %v), want (%v, %v)", n, maxWait, wait, got, wantWait, want)
	}
}

func TestBucketStartsFullAndRefillsContinuously(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(bucketStart())
	b := newBucket(clk, 10, time.Second, 0)

	for range 10 {
		assertReserve(t, b, 1, 0, 0, reserved)
	}
	assertReserve(t, b, 1, 0, 100*time.Millisecond, tooLong)

	clk.Advance(100 * time.Millisecond)
	assertReserve(t, b, 1, 0, 0, reserved)
	assertReserve(t, b, 1, 0, 100*time.Millisecond, tooLong)
}

func TestBucketNeverHoldsMoreThanItsCapacity(t *testing.T) {
	t.Parallel()

	clk := clocktest.New(bucketStart())
	b := newBucket(clk, 2, time.Second, 1)

	clk.Advance(time.Hour)
	for range 3 {
		assertReserve(t, b, 1, 0, 0, reserved)
	}
	assertReserve(t, b, 1, 0, 500*time.Millisecond, tooLong)
}

func TestBucketBurstAddsToTheCapacity(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 1, time.Second, 4)

	assertReserve(t, b, 5, 0, 0, reserved)
	assertReserve(t, b, 1, 0, time.Second, tooLong)
}

func TestBucketReservationQueuesLaterCallersBehindIt(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 1, time.Second, 0)

	assertReserve(t, b, 1, time.Minute, 0, reserved)
	assertReserve(t, b, 1, time.Minute, time.Second, reserved)
	assertReserve(t, b, 1, time.Minute, 2*time.Second, reserved)
	assertReserve(t, b, 1, time.Second, 3*time.Second, tooLong)
}

func TestBucketRefusalTakesNothing(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 1, time.Second, 0)

	assertReserve(t, b, 1, 0, 0, reserved)
	assertReserve(t, b, 1, 0, time.Second, tooLong)
	assertReserve(t, b, 1, 0, time.Second, tooLong)
}

func TestBucketRefusesMoreThanTheCapacity(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 2, time.Second, 1)

	assertReserve(t, b, 4, time.Hour, 0, tooLarge)
	assertReserve(t, b, 3, 0, 0, reserved)
}

func TestBucketReleaseGivesPermitsBack(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 1, time.Second, 0)

	assertReserve(t, b, 1, 0, 0, reserved)
	assertReserve(t, b, 1, time.Minute, time.Second, reserved)
	b.release(1)
	assertReserve(t, b, 1, time.Minute, time.Second, reserved)
}

func TestBucketReleaseNeverExceedsTheCapacity(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 1, time.Second, 0)

	assertReserve(t, b, 1, 0, 0, reserved)
	b.release(1)
	b.release(1)
	assertReserve(t, b, 1, 0, 0, reserved)
	assertReserve(t, b, 1, 0, time.Second, tooLong)
}

func TestBucketAdmitsItsPermitsWhenThePeriodDoesNotDivide(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 3, time.Second, 0)

	for range 3 {
		assertReserve(t, b, 1, 0, 0, reserved)
	}
}

func TestBucketArithmeticSaturates(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 1, saturated/2, 0)

	if got := b.cost(math.MaxInt64); got != saturated {
		t.Errorf("cost = %v, want the largest Duration", got)
	}
	assertReserve(t, b, 1, saturated, 0, reserved)
	assertReserve(t, b, 1, saturated, saturated/2, reserved)
	// The debt now saturates, and a wait is still positive rather than zero or negative.
	if wait, got := b.reserve(1, saturated); got != reserved || wait <= saturated/2 {
		t.Errorf("reserve = (%v, %v), want a wait above %v", wait, got, saturated/2)
	}
}

func TestBucketAdditionSaturates(t *testing.T) {
	t.Parallel()

	if got := addSaturating(saturated-1, 2); got != saturated {
		t.Errorf("addSaturating = %v, want the largest Duration", got)
	}
	if got := addSaturating(1, 2); got != 3 {
		t.Errorf("addSaturating = %v, want 3", got)
	}
}

func TestBucketCostIsExactForLargeProducts(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), math.MaxInt32, 1<<40, 0)

	// n*period is above 2^64 / 2^32 only through the 128-bit product; a 64-bit product wraps.
	got := b.cost(1 << 30)
	want := time.Duration((1 << 30) * (1 << 40) / math.MaxInt32)
	if want <= 0 {
		t.Fatal("test arithmetic overflowed")
	}
	if got != want {
		t.Errorf("cost = %v, want %v", got, want)
	}
}

func TestBucketCostSaturatesExactlyAtTheLargestDuration(t *testing.T) {
	t.Parallel()

	b := newBucket(clocktest.New(bucketStart()), 1, 1<<62, 0)

	if got := b.cost(1); got != 1<<62 {
		t.Errorf("cost(1) = %v, want %v", got, time.Duration(1<<62))
	}
	if got := b.cost(2); got != saturated {
		t.Errorf("cost(2) = %v, want the largest Duration", got)
	}
	if got := b.cost(4); got != saturated {
		t.Errorf("cost(4) = %v, want the largest Duration", got)
	}
}
