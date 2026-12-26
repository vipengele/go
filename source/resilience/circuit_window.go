package resilience

import (
	"time"

	"go.vipengele.org/commons/clock"
)

// timeBuckets is the number of equal buckets a time window divides its span into.
const timeBuckets = 10

// window records the outcomes of the calls a circuit breaker has seen and reports how many calls
// and how many failures it still holds. It is not safe for concurrent use: the breaker guards it.
type window interface {
	// record adds the outcome of one call.
	record(failure bool)

	// counts returns the calls and the failures the window holds.
	counts() (calls, failures int)

	// reset empties the window.
	reset()
}

// countWindow holds the outcomes of the last len(outcomes) calls. Once full, each new outcome
// replaces the oldest.
type countWindow struct {
	outcomes []bool // true marks a failure
	next     int    // the slot the next outcome takes
	calls    int
	failures int
}

// newCountWindow returns a countWindow of the last size calls, size being at least 1.
func newCountWindow(size int) *countWindow {
	return &countWindow{outcomes: make([]bool, size)}
}

func (w *countWindow) record(failure bool) {
	if w.calls == len(w.outcomes) && w.outcomes[w.next] {
		w.failures--
	}
	if w.calls < len(w.outcomes) {
		w.calls++
	}
	w.outcomes[w.next] = failure
	if failure {
		w.failures++
	}
	w.next = (w.next + 1) % len(w.outcomes)
}

func (w *countWindow) counts() (int, int) { return w.calls, w.failures }

// reset leaves the old outcomes in the ring: a slot is written before the window counts it again.
func (w *countWindow) reset() {
	w.next, w.calls, w.failures = 0, 0, 0
}

// timeBucket counts the calls that fell in one slice of time. Index identifies the slice, the
// number of widths of time since the clock's zero time, so a slot reused after a full turn of the
// ring is told from the one it held before.
type timeBucket struct {
	index    int64
	calls    int
	failures int
}

// timeWindow holds the outcomes of the calls of the last span, as timeBuckets buckets of equal
// width. A bucket stops counting once timeBuckets widths have passed since its slice began, so the
// window covers between span minus one width and span.
type timeWindow struct {
	clk     clock.Clock
	width   int64 // nanoseconds a bucket covers, at least 1
	buckets [timeBuckets]timeBucket
}

// newTimeWindow returns a timeWindow over span, read from clk.
func newTimeWindow(clk clock.Clock, span time.Duration) *timeWindow {
	return &timeWindow{clk: clk, width: max(int64(span)/timeBuckets, 1)}
}

// index returns the slice of time the clock is in now.
func (w *timeWindow) index() int64 {
	now := w.clk.Now().UnixNano()
	slice := now / w.width
	if now%w.width < 0 {
		slice-- // round down so the bucket before the Unix epoch has the same width
	}
	return slice
}

func (w *timeWindow) record(failure bool) {
	idx := w.index()
	slot := idx % timeBuckets
	if slot < 0 {
		slot += timeBuckets
	}
	b := &w.buckets[slot]
	if b.index != idx {
		*b = timeBucket{index: idx}
	}
	b.calls++
	if failure {
		b.failures++
	}
}

func (w *timeWindow) counts() (calls, failures int) {
	idx := w.index()
	for _, b := range w.buckets {
		if idx-b.index < timeBuckets {
			calls += b.calls
			failures += b.failures
		}
	}
	return calls, failures
}

func (w *timeWindow) reset() {
	w.buckets = [timeBuckets]timeBucket{}
}
