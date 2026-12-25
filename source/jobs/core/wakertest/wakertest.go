// Package wakertest is a core.Waker test double. It shares a test's manual clock, holds its
// Wake-ups in memory and delivers them by HTTP only when the test calls Advance, so a test decides
// exactly when every delivery happens and never sleeps.
package wakertest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/jobs/core"
)

const (
	// DefaultDeadline is how long a delivery whose Wakeup has no Deadline may take to be answered.
	DefaultDeadline = 10 * time.Second
	// DefaultInitialBackoff is how long after a failed delivery the first redelivery is due.
	DefaultInitialBackoff = time.Second
	// DefaultMaxBackoff caps the wait between two deliveries of one Wake-up.
	DefaultMaxBackoff = time.Minute
)

var _ core.Waker = (*Waker)(nil)

// Waker is a core.Waker for tests. Its methods are safe to call from any goroutine. A delivery's
// handler may call any of them but Advance, such as Register and Cancel: the lock guarding the
// Waker's state is not held while a delivery is posted. A handler that calls Advance blocks until
// the Advance that posted its delivery returns: after that delivery times out, and after every
// redelivery due by the instant it advances to.
//
// A delivery that fails, by a transport error, a timeout or an answer outside 2xx, is redelivered
// after a backoff measured on the manual clock: the initial backoff after the first failure,
// doubling after each further failure up to the maximum. The HTTP call itself is bounded by the
// Wakeup's Deadline in real time, since the manual clock cannot time out a request.
type Waker struct {
	clock          *clocktest.Manual
	client         *http.Client
	initialBackoff time.Duration
	maxBackoff     time.Duration

	// advancing serialises Advance, so deliveries run one at a time and in due order.
	advancing sync.Mutex

	mu        sync.Mutex
	entries   []*entry // in registration order
	byHandle  map[core.Handle]*entry
	maxAhead  time.Duration
	failWith  error
	generated int
}

// entry is one accepted Wake-up and its delivery state.
type entry struct {
	reg   Registration
	dueAt time.Time // when the next delivery is due: At, then each redelivery
}

// Registration is a Wake-up a Register accepted and what has happened to it since.
type Registration struct {
	Handle core.Handle
	Wakeup core.Wakeup
	// Attempts is the number of deliveries posted, successful or not.
	Attempts int
	// Delivered is set once a delivery is answered with a 2xx status.
	Delivered bool
	// Cancelled is set by a Cancel of the handle before the Wake-up was delivered.
	Cancelled bool
	// Lost is set by Lose: the Wake-up is never delivered.
	Lost bool
}

// pending reports whether the Wake-up is still to be delivered.
func (r Registration) pending() bool {
	return !r.Delivered && !r.Cancelled && !r.Lost
}

// Option configures a Waker.
type Option func(*Waker)

// WithHTTPClient makes the Waker post deliveries with c instead of http.DefaultClient.
func WithHTTPClient(c *http.Client) Option {
	return func(w *Waker) { w.client = c }
}

// WithRedeliveryBackoff sets the backoff after the first failed delivery and its cap, replacing
// DefaultInitialBackoff and DefaultMaxBackoff. It panics when initial is not positive or maxBackoff
// is below initial: a zero backoff makes a failed delivery due again at the current reading, so
// Advance would never return.
func WithRedeliveryBackoff(initial, maxBackoff time.Duration) Option {
	if initial <= 0 || maxBackoff < initial {
		panic(fmt.Sprintf("wakertest: WithRedeliveryBackoff(%v, %v): initial must be positive and maxBackoff at least initial", initial, maxBackoff))
	}
	return func(w *Waker) {
		w.initialBackoff = initial
		w.maxBackoff = maxBackoff
	}
}

// New returns a Waker with no Wake-ups and no MaxAhead that reads and moves clock.
func New(clock *clocktest.Manual, opts ...Option) *Waker {
	w := &Waker{
		clock:          clock,
		client:         http.DefaultClient,
		initialBackoff: DefaultInitialBackoff,
		maxBackoff:     DefaultMaxBackoff,
		byHandle:       map[core.Handle]*entry{},
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// Register implements core.Waker. It fails with the error FailRegister set, and refuses an At
// beyond now+MaxAhead with an error wrapping core.ErrInvalid.
func (w *Waker) Register(_ context.Context, wu core.Wakeup) (core.Handle, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failWith != nil {
		return "", w.failWith
	}
	if w.maxAhead > 0 {
		if horizon := w.clock.Now().Add(w.maxAhead); wu.At.After(horizon) {
			return "", fmt.Errorf("%w: wake-up at %s is beyond the horizon %s", core.ErrInvalid,
				wu.At.Format(time.RFC3339Nano), horizon.Format(time.RFC3339Nano))
		}
	}

	w.generated++
	h := core.Handle("wakeup-" + strconv.Itoa(w.generated))
	wu.Body = bytes.Clone(wu.Body)
	e := &entry{reg: Registration{Handle: h, Wakeup: wu}, dueAt: wu.At}
	w.entries = append(w.entries, e)
	w.byHandle[h] = e
	return h, nil
}

// Cancel implements core.Waker. A Wake-up that has been delivered, cancelled or lost, and a
// handle the Waker never returned, are a success.
func (w *Waker) Cancel(_ context.Context, h core.Handle) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e, ok := w.byHandle[h]; ok && e.reg.pending() {
		e.reg.Cancelled = true
	}
	return nil
}

// MaxAhead implements core.Waker.
func (w *Waker) MaxAhead() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.maxAhead
}

// SetMaxAhead sets how far ahead of the clock Register accepts an At; 0 means unlimited.
func (w *Waker) SetMaxAhead(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.maxAhead = d
}

// FailRegister makes every Register fail with err, registering nothing, until a FailRegister
// with nil clears it.
func (w *Waker) FailRegister(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.failWith = err
}

// Lose drops the Wake-up with the handle as a queue losing it would: it is never delivered, and
// a Cancel of it still succeeds. A handle that is unknown or no longer pending is ignored.
func (w *Waker) Lose(h core.Handle) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e, ok := w.byHandle[h]; ok && e.reg.pending() {
		e.reg.Lost = true
	}
}

// Registrations returns every Wake-up Register accepted, in registration order.
func (w *Waker) Registrations() []Registration {
	return w.collect(func(Registration) bool { return true })
}

// Pending returns the accepted Wake-ups not yet delivered with success, cancelled or lost, in
// registration order.
func (w *Waker) Pending() []Registration {
	return w.collect(Registration.pending)
}

func (w *Waker) collect(keep func(Registration) bool) []Registration {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Registration
	for _, e := range w.entries {
		if keep(e.reg) {
			r := e.reg
			r.Wakeup.Body = bytes.Clone(r.Wakeup.Body)
			out = append(out, r)
		}
	}
	return out
}

// Advance moves the clock forward by d and delivers every Wake-up falling due by the new time,
// earliest first and, for equal times, in registration order. The clock reads each delivery's due
// time while it is posted. A Wake-up that a delivery registers, and a redelivery, falling due
// within the window are delivered in the same call, so when Advance returns nothing due remains.
// Concurrent calls run one after the other, so a delivery's handler must not call Advance.
func (w *Waker) Advance(d time.Duration) {
	w.advancing.Lock()
	defer w.advancing.Unlock()

	end := w.clock.Now().Add(d)
	for {
		e, due := w.next(end)
		if e == nil {
			break
		}
		if now := w.clock.Now(); due.After(now) {
			w.clock.Advance(due.Sub(now))
		}
		w.settle(e, w.deliver(e))
	}
	if now := w.clock.Now(); end.After(now) {
		w.clock.Advance(end.Sub(now))
	}
}

// next returns the pending entry due first by end, and its due time, or nil when none is due.
func (w *Waker) next(end time.Time) (*entry, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var first *entry
	for _, e := range w.entries {
		if !e.reg.pending() || e.dueAt.After(end) {
			continue
		}
		if first == nil || e.dueAt.Before(first.dueAt) {
			first = e
		}
	}
	if first == nil {
		return nil, time.Time{}
	}
	return first, first.dueAt
}

// deliver posts the Wake-up of e and reports whether it was answered with a 2xx status. It does not
// hold mu while it posts, so the handler may call back into the Waker, but never into Advance, which
// holds advancing.
func (w *Waker) deliver(e *entry) bool {
	w.mu.Lock()
	wu := e.reg.Wakeup
	e.reg.Attempts++
	w.mu.Unlock()

	deadline := wu.Deadline
	if deadline <= 0 {
		deadline = DefaultDeadline
	}
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wu.Target, bytes.NewReader(wu.Body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// settle records the outcome of a delivery of e. A failed delivery of a Wake-up still pending is
// due again after the backoff of its attempt count.
func (w *Waker) settle(e *entry, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !e.reg.pending() {
		return
	}
	if ok {
		e.reg.Delivered = true
		return
	}
	e.dueAt = w.clock.Now().Add(w.backoff(e.reg.Attempts))
}

// backoff is the wait after the given number of failed deliveries: the initial backoff doubled
// once per failure after the first, capped at the maximum. It saturates at the maximum before a
// doubling that would pass it, so a maximum past half the range of time.Duration never overflows
// into a negative backoff.
func (w *Waker) backoff(failures int) time.Duration {
	b := w.initialBackoff
	for range failures - 1 {
		if b > w.maxBackoff/2 {
			return w.maxBackoff
		}
		b *= 2
	}
	return min(b, w.maxBackoff)
}
