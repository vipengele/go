---
about: "resilience policy set: Get[C] is a package function, name-layer validation is eager so Pipeline cannot fail on configuration"
saw:
  - source/resilience/policyset.go
  - source/resilience/config.go
  - source/resilience/circuit.go
---

- `Get[C Config]` is a package function because methods cannot be generic
  (`source/resilience/policyset.go`); the kind comes from the modifier's type via `kindOf[C]()` in
  `source/resilience/config.go`, so a call with no override must write `Get[RetryConfig](s, name)`.
- `NewPolicySet` builds and discards every resolution it can know (built-in plus kind layers under
  the empty name, and each configured name's kinds), so a later `Pipeline` of a configured name
  cannot fail on validation; only an override can, at creation.
- The default circuit failure predicate records a refusal as a call that succeeded, so a breaker's
  `Snapshot().Calls` counts refused pipeline calls while `Failures` does not
  (`source/resilience/circuit.go`).
