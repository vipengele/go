package resilience

import (
	"context"
	"math"
	"time"
)

// RateLimitConfig holds the settings of a rate limiter. NewRateLimiter validates it.
type RateLimitConfig struct {
	// Permits is the number of permits the limiter refreshes every Period. It is at least 1.
	Permits int

	// Period is the time over which Permits permits are refreshed. It is above 0.
	Period time.Duration

	// Burst is the number of permits the limiter holds above Permits, so that a caller that was
	// idle may take Permits+Burst permits at once. It is not negative.
	Burst int

	// MaxWait is the longest a call may wait for permits. A call that would wait longer is refused
	// instead. Zero admits only calls that need no wait. It is not negative.
	MaxWait time.Duration
}

// RateLimiter is the Policy NewRateLimiter returns. Its methods are safe for concurrent use.
type RateLimiter struct {
	name   string
	cfg    RateLimitConfig
	opts   Options
	bucket *bucket
}

// NewRateLimiter returns a *RateLimiter, named name, that lets cfg.Permits permits through every
// cfg.Period, with cfg.Burst permits of headroom above that. It returns a *ConfigError when name
// is empty, when a field of cfg is outside the range its documentation gives, naming the field as
// the option, when Period and Burst make a full bucket take longer to refill than the largest
// Duration, or when NewOptions rejects opts.
//
// The limiter is a token bucket of cfg.Permits+cfg.Burst permits that starts full and refills
// continuously, cfg.Permits permits per cfg.Period, at a resolution of one nanosecond per refill
// of a permit. Its level is computed from the clock when it is read, so it owns no timer and no
// goroutine.
//
// Acquire and Do take permits and wait for them, up to cfg.MaxWait; TryAcquire takes them without
// waiting. A call that cannot be served within the wait is refused with a *RefusalError for
// ReasonRateLimit, whose Permits is the number asked for and whose RetryAfter is how long until
// they are available, zero when no wait would ever suffice. Do and Acquire emit
// EventRateLimitWaited, with the wait as Delay, when a call waited, and every method emits
// EventRefused, with the refusal as Err, on every refusal. No other events are emitted.
func NewRateLimiter(name string, cfg RateLimitConfig, opts ...Option) (*RateLimiter, error) {
	if name == "" {
		return nil, NewConfigError(name, "name", "name is empty")
	}
	if err := validateRateLimitConfig(name, cfg); err != nil {
		return nil, err
	}
	o, err := NewOptions(name, opts...)
	if err != nil {
		return nil, err
	}

	b := newBucket(o.Clock, cfg.Permits, cfg.Period, cfg.Burst)
	if b.limit == saturated {
		return nil, NewConfigError(name, "Period", "period and burst make the time to refill a full bucket overflow")
	}

	return &RateLimiter{name: name, cfg: cfg, opts: o, bucket: b}, nil
}

// validateRateLimitConfig returns a *ConfigError for the first field of cfg out of range.
func validateRateLimitConfig(name string, cfg RateLimitConfig) error {
	switch {
	case cfg.Permits < 1:
		return NewConfigError(name, "Permits", "permits is below 1")
	case cfg.Period <= 0:
		return NewConfigError(name, "Period", "period is not positive")
	case cfg.Burst < 0:
		return NewConfigError(name, "Burst", "burst is negative")
	case cfg.Burst > math.MaxInt-cfg.Permits:
		return NewConfigError(name, "Burst", "permits and burst together overflow")
	case cfg.MaxWait < 0:
		return NewConfigError(name, "MaxWait", "max wait is negative")
	}
	return nil
}

// Name returns the name the limiter was created with.
func (l *RateLimiter) Name() string { return l.name }

// Acquire takes n permits, waiting for them for up to the configured MaxWait. It returns nil once
// they are taken. It returns a *ConfigError when n is below 1, and a *RefusalError for
// ReasonRateLimit, taking nothing, when n is above the most the limiter can hold, with a
// RetryAfter of zero, or when the wait would exceed MaxWait, with the wait as RetryAfter.
//
// For a valid n, if ctx has already ended, Acquire returns its error without taking any permits.
// A call that has to wait reserves its permits first, so that calls arriving later queue behind
// it. When ctx ends during the wait the reserved permits are given back and Acquire returns the
// error of ctx; calls already queued behind keep the waits they were given, and only calls
// arriving later benefit from the permits returned.
func (l *RateLimiter) Acquire(ctx context.Context, n int) error {
	if n < 1 {
		return NewConfigError(l.name, "n", "permits asked for is below 1")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	wait, outcome := l.bucket.reserve(n, l.cfg.MaxWait)
	switch outcome {
	case tooLarge:
		return l.refuse(n, 0)
	case tooLong:
		return l.refuse(n, wait)
	}
	if wait == 0 {
		return nil
	}

	if err := l.opts.Clock.Sleep(ctx, wait); err != nil {
		l.bucket.release(n)
		return err
	}
	l.opts.Notify(Event{
		Policy: l.name,
		Kind:   EventRateLimitWaited,
		Delay:  wait,
		Time:   l.opts.Clock.Now(),
	})
	return nil
}

// TryAcquire takes n permits without waiting. It returns nil once they are taken, a *ConfigError
// when n is below 1, and a *RefusalError for ReasonRateLimit, taking nothing, when they are not
// available now, with the time until they are as RetryAfter, or when n is above the most the
// limiter can hold, with a RetryAfter of zero.
func (l *RateLimiter) TryAcquire(n int) error {
	if n < 1 {
		return NewConfigError(l.name, "n", "permits asked for is below 1")
	}
	wait, outcome := l.bucket.reserve(n, 0)
	switch outcome {
	case tooLarge:
		return l.refuse(n, 0)
	case tooLong:
		return l.refuse(n, wait)
	}
	return nil
}

// Do takes one permit as Acquire does and then calls op with ctx. It returns what Acquire returns
// when that is an error, and otherwise the error of op unchanged. If ctx has already ended,
// Do takes no permit and does not call op.
func (l *RateLimiter) Do(ctx context.Context, op func(context.Context) error) error {
	if err := l.Acquire(ctx, 1); err != nil {
		return err
	}
	return op(ctx)
}

// refuse returns the refusal for n permits, after emitting its event.
func (l *RateLimiter) refuse(n int, retryAfter time.Duration) error {
	refusal := NewRefusal(l.name, ReasonRateLimit)
	refusal.Permits = n
	refusal.RetryAfter = retryAfter
	l.opts.Notify(Event{
		Policy: l.name,
		Kind:   EventRefused,
		Err:    refusal,
		Time:   l.opts.Clock.Now(),
	})
	return refusal
}
