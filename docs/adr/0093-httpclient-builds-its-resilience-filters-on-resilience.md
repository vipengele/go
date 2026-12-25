# `httpclient` builds its resilience filters on `resilience`

Status: accepted. It supersedes the rule of ADR-0048 that `httpclient` requires no sibling, and
leaves the rest of that record, and ADR-0041 and ADR-0042, as they stand.

`httpclient` exports a Filter for each resilience policy (retry, circuit breaker, rate limiter,
timeout and bulkhead), and options that add the Filters a policy set holds for a name, or for a name resolved per request.
Each Filter wraps a `resilience` policy: the attempts, backoff, windows, limits and clock are the
policy's, so one configuration, one policy set and one fake clock drive HTTP calls and every other
call alike. `httpclient` therefore requires `go.vipengele.org/resilience` and, for the clock,
`go.vipengele.org/commons`. The tie keeps the direction ADR-0048 gave it: a Filter uses a policy,
and a policy knows nothing of HTTP.

## Why

The five policies are the substance of the Filters. Reimplementing them in `httpclient` would give
the repository two retry loops, two breakers and two limiters that drift apart, and a policy set
that cannot supply the Filters because a set holds `resilience` policies. ADR-0048 refused a
dependency because it "reaches every consumer of the client"; here the dependency is the code the
Filters are made of, and `resilience` requires only `commons`, and `commons` requires nothing, so the dependency is two
sibling projects and no third-party module.

## Considered options

- **Reimplement the policies in `httpclient`.** Keeps the project free of siblings, at the cost
  named above.
- **The Filters in a project of their own.** A project of their own that requires
  both would leave `httpclient` free of siblings, as ADR-0048's rule would have it. Rejected: the
  Feature fixes the Filters as part of `httpclient`'s own surface, a caller who wants retry reaches
  for the client rather than for a second module, and the retry Filter needs the request body,
  attributes and attempt number the client owns, so the two would be released together in step.
- **A package of `resilience` that imports `httpclient`.** Rejected by ADR-0048: a policy knows
  nothing of HTTP.

## Consequences

- `source/httpclient/go.mod` requires `resilience` and `commons` at their tags, and `go.work`
  develops them together (`0053-projects-are-released-by-toleo.md`); the project's depguard rule
  allows `go.vipengele.org/resilience` and `go.vipengele.org/commons/clock` besides the standard
  library.
- A change to `resilience` or `commons` selects `httpclient` in CI.
- A consumer of `httpclient` resolves `resilience` and `commons` whether or not it uses a Filter.
- A bulkhead Filter holds its place, and a timeout Filter its deadline, until the response body is
  closed, because the policies' `Do` ends both when the call returns. `resilience` gains
  `(*Bulkhead).Acquire`, which hands the caller a place to release, and `Deadliner`, a deadline
  started and ended by the caller.
