package resilience

import (
	"context"
	"errors"
	"time"
)

// RetryConfig holds the settings of a retry policy. NewRetry validates it.
type RetryConfig struct {
	// MaxAttempts is the number of calls of the operation, the first included, after which the
	// policy stops. It is at least 1; 1 never retries.
	MaxAttempts int

	// Backoff computes the wait before each retry. It is required.
	Backoff Backoff

	// Predicate says whether a failed attempt that is retryable is retried. A nil Predicate retries
	// every such attempt. It never sees a success or a refusal other than a timeout, which are
	// never retried.
	Predicate func(Attempt) bool

	// Delay can replace the Backoff's delay for one attempt: when it returns true, its duration is
	// the wait, a negative one counting as zero. A nil Delay replaces nothing. It runs only for an
	// attempt the policy is about to retry.
	Delay func(Attempt) (time.Duration, bool)
}

// retry is the Policy NewRetry returns.
type retry struct {
	name string
	cfg  RetryConfig
	opts Options
}

// NewRetry returns a Policy, named name, that calls its operation again after it fails, up to
// cfg.MaxAttempts calls in all, waiting cfg.Backoff between them on the clock of opts. It returns
// a *ConfigError when name is empty, when cfg.MaxAttempts is below 1 or cfg.Backoff is nil, naming
// the field as the option, or when NewOptions rejects opts.
//
// A success is never retried, and neither is an error that is a *RefusalError for any reason but
// ReasonTimeout, so a circuit that is open, a limiter that refuses and a bulkhead that is full
// pass through at once; no predicate and no call override lifts that. A timeout is retried. For
// any other failed attempt cfg.Predicate decides, retrying by default. The predicate and the delay
// hook can be replaced for one call with WithRetryPredicate and WithRetryDelay.
//
// Do checks the caller's context before the first attempt and after each failed attempt that is to
// be retried, and the wait ends as soon as it ends: Do then returns the error of the caller's
// context, ctx.Err(), never the cause. Otherwise Do returns nil on a success, and on a failure
// the last error of op unchanged, whether the predicate declined it, the attempts ran out or the
// error is a refusal.
//
// Do emits EventAttemptStarted and EventAttemptFinished around each call, numbered from 1. After a
// failed attempt that is to be retried it emits EventRetry, carrying the failed attempt, its error
// and the delay, and then waits that long. When the attempts run out while the predicate wanted
// another, it emits EventRetryExhausted with the last attempt. It emits no other events.
func NewRetry(name string, cfg RetryConfig, opts ...Option) (Policy, error) {
	if name == "" {
		return nil, NewConfigError(name, "name", "name is empty")
	}
	if cfg.MaxAttempts < 1 {
		return nil, NewConfigError(name, "MaxAttempts", "max attempts is below 1")
	}
	if cfg.Backoff == nil {
		return nil, NewConfigError(name, "Backoff", "backoff is nil")
	}
	o, err := NewOptions(name, opts...)
	if err != nil {
		return nil, err
	}
	return &retry{name: name, cfg: cfg, opts: o}, nil
}

// Name returns the name the policy was created with.
func (r *retry) Name() string { return r.name }

// Do calls op until it succeeds, fails in a way that is not retried, runs out of attempts or the
// caller's context ends.
func (r *retry) Do(ctx context.Context, op func(context.Context) error) error {
	clk := r.opts.Clock
	opCtx, predicate, delayHook := retryOverrides(ctx, r.cfg.Predicate, r.cfg.Delay)

	for number := 1; ; number++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		started := clk.Now()
		r.opts.Notify(Event{
			Policy:  r.name,
			Kind:    EventAttemptStarted,
			Attempt: Attempt{Number: number},
			Time:    started,
		})

		err := op(opCtx)
		finished := clk.Now()
		attempt := Attempt{Number: number, Err: err, Duration: finished.Sub(started)}
		r.opts.Notify(Event{
			Policy:  r.name,
			Kind:    EventAttemptFinished,
			Attempt: attempt,
			Err:     err,
			Time:    finished,
		})

		if err == nil || !retryable(err) || (predicate != nil && !predicate(attempt)) {
			return err
		}
		if number >= r.cfg.MaxAttempts {
			r.opts.Notify(Event{
				Policy:  r.name,
				Kind:    EventRetryExhausted,
				Attempt: attempt,
				Err:     err,
				Time:    clk.Now(),
			})
			return err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		delay := r.cfg.Backoff.Delay(number)
		if delayHook != nil {
			if d, ok := delayHook(attempt); ok {
				delay = d
			}
		}
		delay = max(delay, 0)

		r.opts.Notify(Event{
			Policy:  r.name,
			Kind:    EventRetry,
			Attempt: attempt,
			Err:     err,
			Delay:   delay,
			Time:    clk.Now(),
		})
		if clk.Sleep(ctx, delay) != nil {
			return ctx.Err()
		}
	}
}

// retryable reports whether err, the error of a failed attempt, may be retried: every error but a
// refusal for a reason other than ReasonTimeout.
func retryable(err error) bool {
	var refusal *RefusalError
	return !errors.As(err, &refusal) || refusal.Reason == ReasonTimeout
}
