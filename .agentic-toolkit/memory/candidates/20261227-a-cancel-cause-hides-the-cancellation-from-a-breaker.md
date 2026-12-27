---
about: "net/http fails a send with context.Cause alone, so a circuit breaker counts a caller's cancellation with a cause unless ctx.Err() is added to the error"
saw:
  - source/httpclient/policyfilter.go
  - source/httpclient/retry.go
  - source/httpclient/circuitbreaker.go
  - source/resilience/circuit.go
---

`CircuitBreaker.Do` (`resilience/circuit.go`) ignores an outcome only when the error matches
`ctx.Err()`. `withContextError` (`httpclient/policyfilter.go`) adds it for a send, except when the
context's cause is an `*attemptEnd`, the mark `retryCall.attempt` sets when the retry Filter's own
policy ended the attempt. The error alone cannot tell the two apart: a caller's cancellation can carry
a sibling request's timeout refusal, which must not count against this host. Matching `context.Cause`
in the breaker itself would also ignore a timeout composed into the retry policy, which must count.
