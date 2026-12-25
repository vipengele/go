# Resilience is its own project

Status: accepted. It relates to `docs/adr/0040-the-shared-clock-lives-in-commons.md`, which keeps
`commons` to the building blocks every project may require, and to
`docs/adr/0004-projects-nest-and-take-vanity-module-paths.md`, which lets a project sit wherever its
purpose puts it.

The platform needs the same few behaviours around an operation that can be slow or fail: a timeout,
a retry, a circuit breaker, a rate limiter and a bulkhead. They share one shape, a named **Policy**
that runs an operation under a `context.Context`, and they compose, so one place has to own that
shape and the policies built on it.

## The rule

- **`source/resilience`** is a project of its own, with the module path `go.vipengele.org/resilience`
  (ADR-0001, ADR-0004). It holds the shared contract and every policy: `Policy` and `Execute`, the
  attempt, the refusal and configuration errors, the events, and constructors such as `NewTimeout`.
- **It depends only on the standard library and `commons`.** The project's `depguard` configuration
  refuses any other import, so a policy reads the time through the `Clock` of `commons/clock`
  (ADR-0040) and brings in no third-party library.
- **Nothing in it depends on `cli/core`.** A command-line tool may use a policy, and a policy never
  knows there is a command line.
- **`commons` does not require `resilience`.** `daemon` and every other project that requires
  `commons` read the time without requiring the policies.

## Considered options

- **A `commons/resilience` package.** The policies carry their own configuration, emit their own
  events and change at their own pace, and `commons` holds only small generic building blocks that
  every project may require (ADR-0040). Every project that required `commons` for the clock would
  then take the policies with it, and a change to a policy would release `commons`. Rejected.
- **One project per policy.** The policies share one contract (`Policy`, `Execute`, the attempt, the
  refusal and configuration errors, the events) and compose, so a project per policy would version
  the contract apart from the policies that use it, and a consumer composing two of them would
  match two versions of it. Rejected.
- **The policies inside each project that uses them.** Each consumer would carry its own copy of the
  same behaviour, with its own bugs and its own events, and a fix would have to be made in each.
  Rejected.

## Consequences

- **A project that wants a policy requires `resilience`** and nothing else of the platform beyond
  `commons`, which `resilience` already requires.
- **The contract and its policies are released together,** by one tag `source/resilience/vX.Y.Z`,
  so the versions of a policy and of the contract it implements never differ.
- **`commons` stays small.** It gains nothing from this decision, and the policies' release
  cadence does not move it.
