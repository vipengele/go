---
about: "The circuit breaker owns no timer: open to half-open is evaluated from the clock inside Do, State and Snapshot, and a generation counter discards outcomes of calls admitted before an open, close, reset or force"
saw:
  - source/resilience/circuit.go
  - source/resilience/circuit_window.go
  - source/resilience/circuit_test.go
---

- `CircuitBreaker.advance` (`source/resilience/circuit.go`) moves open to half-open when
  `openedAt+OpenFor` has passed, and only `Do`, `State` and `Snapshot` call it, so a state read can emit
  `EventCircuitState` and `clocktest.Manual.Pending()` stays 0 (the tests assert it).
- `enter` bumps `generation` on every entry to open, closed or forced-open; `record` drops an outcome
  whose admitted generation differs, which is why a trial slot counter is never decremented for a
  stale call. Listeners run after the mutex is released (`emit`), so they may read the breaker.
- The default failure predicate reuses `retryable` from `retry.go`: a `*RefusalError` other than
  `ReasonTimeout` is not a failure.
