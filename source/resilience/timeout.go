package resilience

import (
	"context"
	"time"

	"go.vipengele.org/commons/clock"
)

// timeout is the Policy NewTimeout returns.
type timeout struct {
	name     string
	duration time.Duration
	opts     Options
}

// NewTimeout returns a Policy, named name, that bounds each call of its operation to duration on
// the clock of opts. It returns a *ConfigError when name is empty, when duration is zero or less,
// naming the option "duration", or when NewOptions rejects opts.
//
// Do calls op once, on the caller's goroutine, under a context derived from ctx that ends when
// duration has passed. That context's cause is then a *RefusalError for ReasonTimeout, which
// matches context.DeadlineExceeded under errors.Is whatever the context's Err says, and Do
// returns that refusal whenever the deadline passed before op returned, whatever op returned.
// Otherwise Do returns op's error unchanged, so a caller's context that ends first comes back as
// op reports it, never as a refusal. Do does not abandon op: it returns once op returns, so an
// operation that ignores its context delays Do past the deadline.
//
// Do emits EventAttemptStarted before op runs and EventAttemptFinished once it returns, both for
// Attempt 1. On a timeout it then emits EventTimeout and EventRefused, in that order, each with
// the refusal as Err. It emits no other events.
func NewTimeout(name string, duration time.Duration, opts ...Option) (Policy, error) {
	if name == "" {
		return nil, NewConfigError(name, "name", "name is empty")
	}
	if duration <= 0 {
		return nil, NewConfigError(name, "duration", "duration "+duration.String()+" is not positive")
	}
	o, err := NewOptions(name, opts...)
	if err != nil {
		return nil, err
	}
	return &timeout{name: name, duration: duration, opts: o}, nil
}

// Name returns the name the policy was created with.
func (t *timeout) Name() string { return t.name }

// Do runs op under the deadline. It ends op's context as soon as op returns, so the cause of that
// context, read afterwards, says which came first: the deadline, which sets the refusal, or the
// return, which sets context.Canceled. A caller's context that ended first passes on its own
// cause, which is never this call's refusal.
func (t *timeout) Do(ctx context.Context, op func(context.Context) error) error {
	clk := t.opts.Clock
	refusal := NewRefusal(t.name, ReasonTimeout)

	opCtx, release := t.deadline(ctx, refusal)
	defer release()

	started := clk.Now()
	t.opts.Notify(Event{
		Policy:  t.name,
		Kind:    EventAttemptStarted,
		Attempt: Attempt{Number: 1},
		Time:    started,
	})

	err := op(opCtx)
	finished := clk.Now()
	release()

	attempt := Attempt{Number: 1, Err: err, Duration: finished.Sub(started)}
	t.opts.Notify(Event{
		Policy:  t.name,
		Kind:    EventAttemptFinished,
		Attempt: attempt,
		Err:     err,
		Time:    finished,
	})

	if context.Cause(opCtx) != error(refusal) {
		return err
	}

	t.opts.Notify(Event{
		Policy:  t.name,
		Kind:    EventTimeout,
		Attempt: attempt,
		Err:     refusal,
		Time:    clk.Now(),
	})
	t.opts.Notify(Event{
		Policy:  t.name,
		Kind:    EventRefused,
		Attempt: attempt,
		Err:     refusal,
		Time:    clk.Now(),
	})
	return refusal
}

// deadline derives from ctx a context that ends with cause refusal once the policy's duration has
// passed on its clock. The returned release ends the context with context.Canceled, unless it has
// ended already, and stops any pending timer; it is safe to call more than once. The system clock
// takes the standard library's timer; any other clock schedules the cancellation through its
// AfterFunc.
func (t *timeout) deadline(ctx context.Context, refusal *RefusalError) (context.Context, func()) {
	if clock.IsSystem(t.opts.Clock) {
		return context.WithTimeoutCause(ctx, t.duration, refusal)
	}

	opCtx, cancel := context.WithCancelCause(ctx)
	stop := t.opts.Clock.AfterFunc(t.duration, func() { cancel(refusal) })
	return opCtx, func() {
		stop()
		cancel(context.Canceled)
	}
}
