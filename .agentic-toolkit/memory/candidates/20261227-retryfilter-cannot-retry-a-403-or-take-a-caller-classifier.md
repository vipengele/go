---
about: "RetryFilter cannot be given a custom classification or wait, and never retries a 403 rate limit"
saw:
  - source/httpclient/retry.go
  - source/httpclient/policyfilter.go
  - source/resilience/retry_context.go
---

`retryCall.run` (`retry.go:206-209`) sets `WithRetryPredicate` and `WithRetryDelay` on the context,
replacing the policy's `RetryConfig.Predicate`/`Delay` and any override the caller set. A status is a
failed attempt only for 5xx, 408, 429 (`policyfilter.go:21-25`; `retry.go:333`), so a GitHub 403
rate limit returns a nil error to the policy and is never retried. `resilience.Attempt` carries no
response. Only `Retry-After` is read (`retry.go:424`); no `X-RateLimit-*` in httpclient. Such a rule
needs a Filter of its own or a change to httpclient.
