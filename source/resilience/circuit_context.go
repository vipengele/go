package resilience

import "context"

// circuitPredicateKey is the context key of the call override of a circuit breaker's failure
// predicate. A nil function stored under it means no override.
type circuitPredicateKey struct{}

// WithFailurePredicate returns a context that replaces, for one call, the failure predicate of the
// circuit breaker that runs under it, as if CircuitConfig.FailurePredicate were fn. The breaker
// itself is unchanged. Only the outermost circuit breaker under the context reads it; the
// operation and the policies it calls receive a context without it. A nil fn removes an override
// set earlier. Like the configured predicate, fn never sees a success or the error of a caller's
// ended context, and a refusal it rejects is ignored rather than counted as a success.
func WithFailurePredicate(ctx context.Context, fn func(Attempt) bool) context.Context {
	return context.WithValue(ctx, circuitPredicateKey{}, fn)
}

// circuitOverride returns the failure predicate the call is to use, taking an override from ctx
// over the configured function, and a context for the operation that carries no override.
func circuitOverride(
	ctx context.Context, predicate func(Attempt) bool,
) (context.Context, func(Attempt) bool) {
	fn, ok := ctx.Value(circuitPredicateKey{}).(func(Attempt) bool)
	if !ok {
		return ctx, predicate
	}
	if fn != nil {
		predicate = fn
	}
	return context.WithValue(ctx, circuitPredicateKey{}, (func(Attempt) bool)(nil)), predicate
}
