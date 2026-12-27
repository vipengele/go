// Package resilience holds the resilience policies of the vipengele platform: a timeout, and the
// retry, circuit breaker, rate limiter and bulkhead, each wrapping a call and sharing one
// contract so that policies compose in any order. Time comes from the commons clock, so a test
// drives a policy with manual time and never sleeps.
//
// # The contract
//
// A Policy has a Name and a Do, which calls an operation under the policy. One policy's Do can be
// another's operation, which is how policies compose. Execute runs an operation that returns a
// value through a Policy and hands the value back with Do's error.
//
// Do returns one of three kinds of error. The operation's own error passes through unchanged. When
// the policy itself stops the call, before the operation runs or while it runs, Do returns a
// *RefusalError naming the policy and a Reason. When the caller's context ends and the policy
// stops on that account, for example a retry policy waiting out a delay, Do returns the error of
// that context. A constructor that rejects an option returns a
// *ConfigError naming the policy and the option, and never panics. Callers tell them apart with
// errors.As, never by message. A refusal for ReasonTimeout also matches context.DeadlineExceeded
// under errors.Is.
//
// The Policy NewTimeout returns is also a Deadliner, whose Deadline holds the deadline around an
// operation the caller runs itself and returns the done function that ends it.
//
// # The circuit breaker
//
// NewCircuitBreaker returns a *CircuitBreaker, a Policy that stops calling an operation while it
// fails too often. It is closed, open, half-open or forced-open (State). Closed, it records each
// outcome in a sliding window and opens once the window's failure rate reaches the threshold; open,
// it refuses calls with a *RefusalError for ReasonCircuitOpen whose RetryAfter is the time left;
// half-open, it admits a few trial calls that close it or open it again. It owns no timer: the move
// from open to half-open is read from the clock on the next call or state read. A caller's context
// that ended is not a failure. A refusal of a policy inside the breaker, a timeout apart, counts as
// neither a failure nor a success unless the failure predicate counts it as a failure.
// WithFailurePredicate replaces the predicate for one call.
//
// # The rate limiter
//
// NewRateLimiter returns a *RateLimiter, a Policy that lets a number of permits through per refresh
// period, with an optional burst above it. Acquire takes permits and waits for them up to a
// maximum, TryAcquire takes them without waiting, and Do takes one before it calls the operation. A
// call that would wait longer than the maximum is refused with a *RefusalError for ReasonRateLimit
// naming the permits asked for and, in RetryAfter, how long until they are available. A caller
// whose context ends while it waits gives its reserved permits back. The limiter is a token bucket
// computed lazily from the clock, so it owns no timer and no goroutine.
//
// # The bulkhead
//
// NewBulkhead returns a *Bulkhead, a Policy that limits how many operations run at once. A call
// takes a place and holds it until the operation returns, also when it fails or panics. When no
// place is free the call waits in a bounded queue, first in first out, for up to a maximum time;
// with no room in the queue it is refused with a *RefusalError for ReasonBulkheadFull, and when
// the wait runs out with one for ReasonBulkheadWait. A queued caller whose context ends leaves
// the queue. Acquire takes a place the same way for an operation the caller runs itself and
// returns the function that gives it back. Available reports the free places.
//
// # Composition and the policy set
//
// Compose returns one Policy from several, the first outermost, named after its members joined with
// ">". A PolicySet creates policies by kind and name and holds them. Get returns the policy of the
// kind a Config type names under a name, creating it on first use; its configuration is layered:
// the built-in defaults of the project, then WithKindDefaults, then WithNameConfig, then the
// override given to the Get that creates it, each a modifier of a configuration struct, so a zero
// a layer sets replaces a value below it. An override for a policy that exists is a *ConfigError.
// Pipeline composes the kinds configured under a name, or already created, in the fixed order
// retry, circuit breaker, rate limiter, timeout, bulkhead, and Kinds reports them. A set
// forwards the events of every policy it created to its own listeners, and a policy created for a
// name and kind is named "<name>/<kind>". There is no process-wide set.
//
// # Options and events
//
// Every policy constructor takes the shared ...Option, resolved by NewOptions: WithClock sets the
// clock, clock.System() by default, and WithListener adds a Listener. A policy reports what it
// does as Events to its Listeners, synchronously and in order; an Event carries the Attempt it
// concerns, the error it reports and the time on the policy's clock. No policy logs on its own;
// SlogListener returns a Listener that writes events to a *logging.Logger, the message the kind of the
// event, the level following the kind and the policy, attempt, error, delay and states as
// attributes.
package resilience
