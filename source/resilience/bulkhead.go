package resilience

import (
	"container/list"
	"context"
	"sync"
	"time"
)

// BulkheadConfig holds the settings of a bulkhead. NewBulkhead validates it.
type BulkheadConfig struct {
	// MaxConcurrent is the number of operations that may run at once. It is at least 1.
	MaxConcurrent int

	// MaxQueue is the number of callers that may wait for a place while all are taken. Zero
	// refuses a call that finds no place. It is not negative.
	MaxQueue int

	// MaxWait is the longest a queued caller waits for a place. It is above 0 when MaxQueue is
	// above 0 and ignored otherwise.
	MaxWait time.Duration
}

// Bulkhead is the Policy NewBulkhead returns. Its methods are safe for concurrent use.
type Bulkhead struct {
	name string
	cfg  BulkheadConfig
	opts Options

	mu     sync.Mutex
	inUse  int
	queued list.List // of *bulkheadWaiter, first in first out
}

// bulkheadWaiter is a caller waiting for a place. Its fields other than signal are guarded by the
// bulkhead's mutex.
type bulkheadWaiter struct {
	// signal receives the outcome of the wait exactly once, sent while the waiter leaves the
	// queue, so a send never blocks.
	signal chan bulkheadOutcome

	elem *list.Element
	stop func() bool
}

type bulkheadOutcome int

const (
	// bulkheadGranted means a place was handed to the waiter.
	bulkheadGranted bulkheadOutcome = iota + 1

	// bulkheadExpired means MaxWait elapsed before a place was handed over.
	bulkheadExpired
)

// NewBulkhead returns a *Bulkhead, named name, that lets cfg.MaxConcurrent operations run at once
// and queues up to cfg.MaxQueue further callers, each for up to cfg.MaxWait. It returns a
// *ConfigError when name is empty, when a field of cfg is outside the range its documentation
// gives, naming the field as the option, or when NewOptions rejects opts.
//
// Do takes a place, waits for one in the queue when none is free and there is room, and holds the
// place until op returns, also when op returns an error or panics. Queued callers are served in
// the order they arrived. A call that finds no place and no room in the queue is refused with a
// *RefusalError for ReasonBulkheadFull; a queued call that waits MaxWait without a place is
// refused with one for ReasonBulkheadWait. Both carry MaxConcurrent as Permits. A queued caller
// whose context ends leaves the queue and gets the error of its context. Each queued caller owns
// one timer on the clock, so the clock's Pending counts the waiting callers. Every refusal is
// emitted as EventRefused with the refusal as Err, and no listener is called while the bulkhead
// holds its lock. No other events are emitted. Acquire takes a place the same way and holds it
// until the caller releases it.
func NewBulkhead(name string, cfg BulkheadConfig, opts ...Option) (*Bulkhead, error) {
	if name == "" {
		return nil, NewConfigError(name, "name", "name is empty")
	}
	if err := validateBulkheadConfig(name, cfg); err != nil {
		return nil, err
	}
	o, err := NewOptions(name, opts...)
	if err != nil {
		return nil, err
	}
	return &Bulkhead{name: name, cfg: cfg, opts: o}, nil
}

// validateBulkheadConfig returns a *ConfigError for the first field of cfg out of range.
func validateBulkheadConfig(name string, cfg BulkheadConfig) error {
	switch {
	case cfg.MaxConcurrent < 1:
		return NewConfigError(name, "MaxConcurrent", "max concurrent is below 1")
	case cfg.MaxQueue < 0:
		return NewConfigError(name, "MaxQueue", "max queue is negative")
	case cfg.MaxQueue > 0 && cfg.MaxWait <= 0:
		return NewConfigError(name, "MaxWait", "max wait is not positive while the queue is not empty")
	}
	return nil
}

// Name returns the name the bulkhead was created with.
func (b *Bulkhead) Name() string { return b.name }

// Available returns the number of places that are free now.
func (b *Bulkhead) Available() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cfg.MaxConcurrent - b.inUse
}

// Do takes a place as NewBulkhead describes and then calls op with ctx, releasing the place when
// op returns. It returns the refusal or the error of ctx when no place was taken, and otherwise
// the error of op unchanged. A ctx that has ended before Do starts takes no place.
func (b *Bulkhead) Do(ctx context.Context, op func(context.Context) error) error {
	if err := b.acquire(ctx); err != nil {
		return err
	}
	defer b.release()
	return op(ctx)
}

// Acquire takes a place as Do does, for an operation the caller runs itself, and returns release,
// which gives the place back or hands it to the first queued caller. It returns the refusal or the
// error of ctx when no place was taken, with a nil release, and emits the events Do emits. A ctx
// that has ended before Acquire starts takes no place. release takes effect on its first call and
// does nothing after; a place whose release is never called stays taken.
func (b *Bulkhead) Acquire(ctx context.Context) (release func(), err error) {
	if err := b.acquire(ctx); err != nil {
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(b.release) }, nil
}

// acquire takes a place, waiting in the queue when there is room for it.
func (b *Bulkhead) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	b.mu.Lock()
	if b.inUse < b.cfg.MaxConcurrent {
		b.inUse++
		b.mu.Unlock()
		return nil
	}
	if b.queued.Len() >= b.cfg.MaxQueue {
		b.mu.Unlock()
		return b.refuse(ReasonBulkheadFull)
	}
	w := &bulkheadWaiter{signal: make(chan bulkheadOutcome, 1)}
	w.elem = b.queued.PushBack(w)
	w.stop = b.opts.Clock.AfterFunc(b.cfg.MaxWait, func() { b.expire(w) })
	b.mu.Unlock()

	select {
	case outcome := <-w.signal:
		return b.settle(outcome, nil)
	case <-ctx.Done():
	}

	b.mu.Lock()
	if w.elem != nil {
		b.leave(w)
		b.mu.Unlock()
		return ctx.Err()
	}
	b.mu.Unlock()
	// The waiter left the queue before ctx ended, so its outcome has been sent.
	return b.settle(<-w.signal, ctx.Err())
}

// settle turns the outcome of a wait into the result of acquire. A place granted to a caller
// whose context ended, ctxErr, is given back.
func (b *Bulkhead) settle(outcome bulkheadOutcome, ctxErr error) error {
	if outcome == bulkheadExpired {
		return b.refuse(ReasonBulkheadWait)
	}
	if ctxErr != nil {
		b.release()
		return ctxErr
	}
	return nil
}

// expire removes w from the queue when its wait has run out and tells it so. It does nothing when
// w has already left. It runs on the clock's timer and never blocks.
func (b *Bulkhead) expire(w *bulkheadWaiter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if w.elem == nil {
		return
	}
	b.leave(w)
	w.signal <- bulkheadExpired
}

// leave removes w from the queue and stops its timer. The caller holds the lock.
func (b *Bulkhead) leave(w *bulkheadWaiter) {
	b.queued.Remove(w.elem)
	w.elem = nil
	w.stop()
}

// release gives a place back, or hands it to the first queued caller.
func (b *Bulkhead) release() {
	b.mu.Lock()
	defer b.mu.Unlock()
	front := b.queued.Front()
	if front == nil {
		b.inUse--
		return
	}
	w := front.Value.(*bulkheadWaiter)
	b.leave(w)
	w.signal <- bulkheadGranted
}

// refuse returns the refusal for reason, after emitting its event.
func (b *Bulkhead) refuse(reason Reason) error {
	refusal := NewRefusal(b.name, reason)
	refusal.Permits = b.cfg.MaxConcurrent
	b.opts.Notify(Event{
		Policy: b.name,
		Kind:   EventRefused,
		Err:    refusal,
		Time:   b.opts.Clock.Now(),
	})
	return refusal
}
