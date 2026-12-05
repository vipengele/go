package resilience

import (
	"math"
	"math/bits"
	"sync"
	"time"

	"go.vipengele.org/commons/clock"
)

// saturated is the value every duration of the bucket stops at instead of overflowing.
const saturated = time.Duration(math.MaxInt64)

// reserveOutcome says what bucket.reserve did.
type reserveOutcome int

const (
	// reserved means the permits were taken, now or after the returned wait.
	reserved reserveOutcome = iota

	// tooLarge means more permits were asked for than the bucket can ever hold.
	tooLarge

	// tooLong means the permits would not be available within the longest wait allowed.
	tooLong
)

// bucket is a token bucket that starts full and refills continuously. It keeps no timer and no
// goroutine: the level is computed from the clock when it is read.
//
// The level is a time debt. Every permit costs period/permits of time, and theoretical is the
// instant at which every permit taken so far has been paid back, so the bucket is full once the
// clock reaches it. The permits available at an instant are the capacity less the debt measured in
// permits, and a reservation that exceeds them adds to the debt and waits for the excess. All
// durations are saturating, so no combination of settings overflows.
type bucket struct {
	clock    clock.Clock
	permits  uint64        // permits per period
	capacity int64         // permits the bucket holds when full
	period   time.Duration // the refresh period
	limit    time.Duration // the debt of a full bucket, the cost of capacity permits

	mu          sync.Mutex
	theoretical time.Time
}

// newBucket returns a full bucket of permits+burst permits that refills permits per period on c.
// permits and period are positive and burst is not negative.
func newBucket(c clock.Clock, permits int, period time.Duration, burst int) *bucket {
	b := &bucket{
		clock:    c,
		permits:  uint64(permits),
		capacity: int64(permits) + int64(burst),
		period:   period,
	}
	b.limit = b.cost(b.capacity)
	return b
}

// cost returns the time n permits take to refill, rounded down to a nanosecond and saturating at
// the largest Duration. Rounding down means a bucket of permits per period always admits permits
// calls of one permit in a period.
func (b *bucket) cost(n int64) time.Duration {
	hi, lo := bits.Mul64(uint64(n), uint64(b.period))
	if hi >= b.permits {
		return saturated
	}
	q, _ := bits.Div64(hi, lo, b.permits)
	if q > math.MaxInt64 {
		return saturated
	}
	return time.Duration(q)
}

// reserve takes n permits. It returns tooLarge when n exceeds the capacity, with nothing taken and
// a zero wait. Otherwise it computes the wait until n permits are available: when that is above
// maxWait it returns tooLong and the wait, with nothing taken; when it is not it takes the permits
// at once, so that a later caller queues behind them, and returns reserved and the wait, zero when
// the permits were available.
func (b *bucket) reserve(n int, maxWait time.Duration) (time.Duration, reserveOutcome) {
	if int64(n) > b.capacity {
		return 0, tooLarge
	}
	cost := b.cost(int64(n))

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock.Now()
	debt := b.theoretical.Sub(now)
	if debt < 0 {
		debt = 0
	}
	total := addSaturating(debt, cost)
	var wait time.Duration
	if total > b.limit {
		wait = total - b.limit
	}
	if wait > maxWait {
		return wait, tooLong
	}
	b.theoretical = now.Add(total)
	return wait, reserved
}

// release gives n permits back, as when a caller stops waiting for permits it reserved. The bucket
// never holds more than its capacity. Callers already queued behind the reservation keep the waits
// they were given.
func (b *bucket) release(n int) {
	cost := b.cost(int64(n))

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock.Now()
	debt := b.theoretical.Sub(now) - cost
	if debt < 0 {
		debt = 0
	}
	b.theoretical = now.Add(debt)
}

// addSaturating returns a+b for non-negative a and b, saturating at the largest Duration.
func addSaturating(a, b time.Duration) time.Duration {
	if a > saturated-b {
		return saturated
	}
	return a + b
}
