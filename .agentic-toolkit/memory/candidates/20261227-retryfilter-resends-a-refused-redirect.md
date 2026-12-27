---
about: "RetryFilter treats a RedirectPolicy refusal as a transport error and sends the request again"
saw:
  - source/httpclient/retry.go
  - source/httpclient/redirect.go
---

`retryCall.retry` (`source/httpclient/retry.go:342-375`) excludes only refusals, config errors and
over-ceiling statuses; a `*url.Error` wrapping `*RedirectHostError` falls to `default: return true`.
The redirect is followed (and refused) by the Engine beneath the Filter.

Probe: httptest server answering 302 to another host, client with RetryFilter(MaxAttempts 3), GET:
the server saw 3 hits, then `redirect from host ... refused`.
