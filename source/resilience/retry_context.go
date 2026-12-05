package resilience

import (
	"context"
	"time"
)

// retryPredicateKey and retryDelayKey are the context keys of the call overrides of a retry
// policy. A nil function stored under a key means no override.
type (
	retryPredicateKey struct{}
	retryDelayKey     struct{}
)

// WithRetryPredicate returns a context that replaces, for one call, the predicate of the retry
// policy that runs under it, as if RetryConfig.Predicate were fn. The policy itself is unchanged.
// Only the outermost retry policy under the context reads it; the operation and the policies it
// calls receive a context without it. A nil fn removes an override set earlier. Like the
// configured predicate, fn runs only for a failed attempt that is retryable: a refusal other than
// a timeout is never retried, whatever fn says.
func WithRetryPredicate(ctx context.Context, fn func(Attempt) bool) context.Context {
	return context.WithValue(ctx, retryPredicateKey{}, fn)
}

// WithRetryDelay returns a context that replaces, for one call, the delay hook of the retry
// policy that runs under it, as if RetryConfig.Delay were fn. The policy itself is unchanged. Only
// the outermost retry policy under the context reads it; the operation and the policies it calls
// receive a context without it. A nil fn removes an override set earlier.
func WithRetryDelay(ctx context.Context, fn func(Attempt) (time.Duration, bool)) context.Context {
	return context.WithValue(ctx, retryDelayKey{}, fn)
}

// retryOverrides returns the predicate and the delay hook the call is to use, taking an override
// from ctx over the configured function, and a context for the operation that carries neither
// override.
func retryOverrides(
	ctx context.Context,
	predicate func(Attempt) bool,
	delay func(Attempt) (time.Duration, bool),
) (context.Context, func(Attempt) bool, func(Attempt) (time.Duration, bool)) {
	opCtx := ctx
	if fn, ok := ctx.Value(retryPredicateKey{}).(func(Attempt) bool); ok {
		if fn != nil {
			predicate = fn
		}
		opCtx = context.WithValue(opCtx, retryPredicateKey{}, (func(Attempt) bool)(nil))
	}
	if fn, ok := ctx.Value(retryDelayKey{}).(func(Attempt) (time.Duration, bool)); ok {
		if fn != nil {
			delay = fn
		}
		opCtx = context.WithValue(opCtx, retryDelayKey{}, (func(Attempt) (time.Duration, bool))(nil))
	}
	return opCtx, predicate, delay
}
