---
about: "RetryFilter by its own rule never retries a 403 rate limit; only WithRetryClassifier changes that, since the Filter overrides any predicate or delay the caller sets"
saw:
  - source/httpclient/retry.go
  - source/httpclient/policyfilter.go
  - source/resilience/retry_context.go
---

`retryCall.run` (`retry.go`) sets `WithRetryPredicate` and `WithRetryDelay` on the context, replacing
the policy's `RetryConfig.Predicate`/`Delay` and any override the caller set. By its own rule a status
is a failed attempt only for 5xx, 408 and 429 (`failedStatus`, `policyfilter.go`), and only
`Retry-After` is read, so a GitHub 403 rate limit is final. `WithRetryClassifier` decides such an
answer and its wait. A `PolicySet` builds the retry Filter with no options, so it carries no
classifier: a caller adds the Filter itself under the set's name.
