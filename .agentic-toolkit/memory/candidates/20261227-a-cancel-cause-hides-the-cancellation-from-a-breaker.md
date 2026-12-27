---
about: "net/http fails a send with context.Cause alone, so a circuit breaker counts a caller's cancellation with a cause unless ctx.Err() is added to the error"
saw:
  - source/httpclient/policyfilter.go
  - source/httpclient/circuitbreaker.go
  - source/resilience/circuit.go
---

`CircuitBreaker.Do` (`resilience/circuit.go`) ignores an outcome only when the error matches
`ctx.Err()`. `withContextError` (`httpclient/policyfilter.go`) adds it for a send, except on a
timeout's refusal. Matching `context.Cause` in the breaker instead would also ignore an outer
timeout's refusal, which it counts today when `ctx.Err()` is `context.Canceled`.
