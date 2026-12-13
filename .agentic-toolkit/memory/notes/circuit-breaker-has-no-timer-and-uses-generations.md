---
name: circuit-breaker-has-no-timer-and-uses-generations
kind: invariant
description: The circuit breaker owns no timer, open to half-open is evaluated lazily from the clock, and a generation counter discards outcomes of calls admitted before a state entry.
anchors:
  - path: source/resilience/circuit.go
    blob: 1d96cce0f62d
confidence: verified
---

- `CircuitBreaker.advance` (`source/resilience/circuit.go:346`) moves open to half-open once
  `openedAt+OpenFor` has passed; per the explorer only `Do`, `State` and `Snapshot` call it, so a state read can emit
  `EventCircuitState` and `clocktest.Manual.Pending()` stays 0.
- Every entry to open, closed or forced-open bumps `generation` (`circuit.go:364`, `:367`); `record`
  (`:305`) discards an outcome whose admitted generation differs (`:309`), which is why a trial-slot counter is
  never decremented for a stale call.
- Listeners run after the mutex is released, so they may read the breaker.
- The default failure predicate `defaultFailure` (`circuit.go:158`) reuses `retryable` (`retry.go:148`): a
  `*RefusalError` other than `ReasonTimeout` is not a failure.
