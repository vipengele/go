---
about: "two GitHub rules of update have no test or guard: Remaining 0 beating Retry-After, and an API redirect from https to http on the same host keeping the token"
saw:
  - source/update/github.go
  - source/update/githubauth.go
  - source/update/github_test.go
---

- `rateLimitError` (`github.go:599-608`) takes `X-RateLimit-Reset` when `X-RateLimit-Remaining`
  is 0 and then never reads `Retry-After`, even if Reset does not parse. No case of
  `TestGitHubSource_APIRateLimitErrors` sends both `Remaining: 0` and `Retry-After`. Neither the
  code nor ADR-0085 says why that one wins.
- `apiClient`'s `CheckRedirect` and `tokenTransport` compare `URL.Host` only
  (`githubauth.go:72`, `:110`), never the scheme, so a same-host https to http redirect would
  carry the token in cleartext. Read from the code, not reproduced.
