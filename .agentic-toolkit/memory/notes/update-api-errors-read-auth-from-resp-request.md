---
name: update-api-errors-read-auth-from-resp-request
kind: gotcha
description: apiStatusError decides 'authenticated' from resp.Request's Authorization header, so the token transport must hand the header-carrying request to its base transport.
anchors:
  - path: source/update/github.go
    blob: f5897b81e3ce
  - path: source/update/githubauth.go
    blob: b0c84b04da9a
  - path: source/update/github_test.go
    blob: f6bbd23d9dd3
confidence: verified
---

`apiStatusError` (`source/update/github.go:576`) computes `authenticated := resp.Request != nil && resp.Request.Header.Get("Authorization") != ""`. A 401 becomes `*TokenRejectedError` only when that holds (`github.go:580`), and `RateLimitError.Authenticated`, which decides whether the text mentions the 60-per-hour anonymous limit, comes from it too (`github.go:584`, `:594`). The header is added by the token transport that `apiClient` installs (`source/update/githubauth.go:70`); `resp.Request` is the request that transport's base received, so a transport that set the header on some other request, or stripped it before the base, would turn every 401 into a plain `*StatusError` and every rate-limit error into an unauthenticated one, with no compile error. Tests fake the header with `authTransport` (`github_test.go:1905`), which sets it on a clone. Classification lives only at the REST API call sites; download 429s stay `*StatusError`.
