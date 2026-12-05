# A call override travels in the context

Status: accepted. It relates to `docs/adr/0042-resilience-is-its-own-project.md`, whose shared
contract, `Policy.Do(ctx, op)`, it leaves unchanged.

Some behaviour of a **Policy** has to be replaceable for one call: the predicate that decides whether
a retry's outcome is retried, the hook that replaces the delay before the next attempt, and the
predicate that decides what the circuit breaker counts as a failure. A caller knows, for one call,
what the generic policy cannot: an HTTP response that carries a `Retry-After`, or an error that is the
caller's own and not a fault of the dependency. Policies compose into a pipeline that holds its
members only as `Policy`, so the override has to reach a member through `Do`.

## The rule

- **A call override is a value in the `context.Context`** handed to `Do`. Each policy that accepts
  one exports a function returning a derived context, such as `WithRetryPredicate(ctx, fn)`,
  `WithRetryDelay(ctx, fn)` and `WithFailurePredicate(ctx, fn)`. The context key is unexported, and
  the functions are typed, so a caller never builds a key or asserts a type.
- **`Policy` does not change.** `Do` takes no options and there is no second method.
- **An override applies to the outermost policy of its kind that runs under that context,** so one
  passed through a pipeline reaches the retry or the breaker in it, and only those. A policy of the
  same kind further in receives the context without it.
- **An override replaces the configured function for that call only.** The policy's own
  configuration is never modified, and a call without an override behaves as configured.
- **A call override never changes a policy's name, its events or its refusals.** It supplies a
  decision, not a different policy.

## Considered options

- **A `DoWith(ctx, op, ...CallOption)` method on the concrete types.** Explicit and typed, but a
  pipeline or a policy set holds `Policy`, so an override cannot reach a member exactly where
  policies are composed. Rejected.
- **`Do(ctx, op, ...CallOption)` on `Policy`.** Explicit and it survives composition, but it changes
  the contract that every policy and `Execute` build on, and every policy would receive options
  meant for another and have to ignore them. Rejected.
- **A new policy per call, built with the override.** The circuit breaker holds state, so a policy
  per call is a different breaker, and a retry per call discards its listeners. Rejected.

## Consequences

- **The override is invisible in the signature of a call.** The documentation of each function says
  which policy kind reads it, and a pipeline's name does not say which members will.
- **A policy hands its operation a context without its own kind's override,** so a retry the
  operation itself calls is not driven by the caller's override of the outer one. Overrides of other
  kinds pass through.
- **A kind that takes no override ignores one,** so a context carrying a retry override passes
  through a timeout, a limiter and a bulkhead untouched.
- **A predicate and a delay hook run only for a failed attempt.** A caller that retries on an HTTP
  status makes its operation return an error for that status and keeps the response in the
  operation's closure, where its predicate and delay hook read it, with no change to `Policy`.
