package resilience

import (
	"context"
	"sync"

	"go.vipengele.org/commons/clock"
)

// Policy wraps a call of an operation with one resilience behaviour. Every policy shares this
// contract, so one policy's Do can be the operation of another and policies compose in any order.
type Policy interface {
	// Name returns the name the policy gives itself in the errors it returns and the Events it
	// emits.
	Name() string

	// Do calls op zero or more times under the policy and returns the outcome. It returns one of
	// three things: nil, or the error of op unchanged when that error is the outcome; a
	// *RefusalError, when the policy refuses the call before op runs or while it runs; or the
	// error of ctx, when the caller's context ends and the policy stops on that account. Do passes
	// op a context derived from ctx.
	Do(ctx context.Context, op func(context.Context) error) error
}

// Execute runs op through p and returns a value alongside the error of p.Do. The value is the one
// the most recent call of op to return produced before p.Do returned, whatever that call's error;
// it is the zero T when no call of op returned, as when p refused the call before op ran or
// abandoned the only call. A call of op that returns after p.Do has returned does not change the
// value.
func Execute[T any](ctx context.Context, p Policy, op func(context.Context) (T, error)) (T, error) {
	var (
		mu    sync.Mutex
		value T
		done  bool
	)

	err := p.Do(ctx, func(ctx context.Context) error {
		v, err := op(ctx)
		mu.Lock()
		defer mu.Unlock()
		if !done {
			value = v
		}
		return err
	})

	mu.Lock()
	defer mu.Unlock()
	done = true
	return value, err
}

// Options are the settings every policy shares. A policy constructor takes ...Option alongside
// its own settings and resolves them with NewOptions.
type Options struct {
	// Clock is the clock the policy reads time from and waits on.
	Clock clock.Clock

	// Listeners receive the policy's Events, in order.
	Listeners []Listener
}

// Option sets one of the Options. NewOptions applies it and validates the result.
type Option func(*Options)

// WithClock sets the clock a policy reads time from and waits on. The default is clock.System().
// A nil clock makes NewOptions return a *ConfigError.
func WithClock(c clock.Clock) Option {
	return func(o *Options) {
		o.Clock = c
	}
}

// WithListener adds l to the Listeners of a policy, after any added before it. A nil Listener
// makes NewOptions return a *ConfigError.
func WithListener(l Listener) Option {
	return func(o *Options) {
		o.Listeners = append(o.Listeners, l)
	}
}

// NewOptions applies opts, in order, over the defaults and validates the result for the named
// policy. It returns a *ConfigError naming policy and the rejected option when a value is
// invalid.
func NewOptions(policy string, opts ...Option) (Options, error) {
	o := Options{Clock: clock.System()}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	if o.Clock == nil {
		return Options{}, NewConfigError(policy, "WithClock", "clock is nil")
	}
	for _, l := range o.Listeners {
		if l == nil {
			return Options{}, NewConfigError(policy, "WithListener", "listener is nil")
		}
	}
	return o, nil
}

// Notify sends e to the Listeners in o, in order.
func (o Options) Notify(e Event) {
	Notify(o.Listeners, e)
}
