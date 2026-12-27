---
about: "a rate-limit time GitHub names is measured against the answer's Date header, so a test that uses a manual clock must set Date itself"
saw:
  - source/github/internal/rest/ratelimit.go
  - source/github/internal/rest/ratelimit_test.go
---

- `waitUntil` (`source/github/internal/rest/ratelimit.go`) subtracts `Date` from `X-RateLimit-Reset`
  or a `Retry-After` date, and waits at least one second. Compared with the local clock instead, a
  skewed clock either resends at once into the limit or waits past the ceiling.
- `net/http` servers stamp `Date` from the real clock while the client under test runs on a manual
  one, so an answer that names a time sets `Date` in the handler (`ratelimit_test.go`).
