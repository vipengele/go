---
name: update-github-token-stays-on-the-api-host
kind: rationale
description: update's GitHub token rides a derived per-Latest API client whose transport adds it only for the APIURL host, because one injected HTTPClient also serves downloads that redirect to a CDN.
anchors:
  - path: source/update/githubauth.go
    blob: b0c84b04da9a
  - path: source/update/github.go
    blob: f5897b81e3ce
  - path: source/update/config.go
    blob: 68da61105f87
  - path: source/update/download.go
    blob: b309173176dd
  - path: docs/adr/0028-github-api-requests-carry-a-token-kept-to-the-api-host-and-revalidate-with-etags.md
    blob: 590849fb7d3b
confidence: verified
---

`Config.resolve` builds the default `GitHubSource` over the same `HTTPClient` that `Config.get` (`source/update/download.go:278`) uses for asset downloads, and GitHub asset URLs redirect to a CDN, so a client-level credential would follow them. `GitHubSource.apiClient` (`githubauth.go:54`) therefore copies the injected client per `Latest`: `tokenTransport` (`:102`) adds `Authorization: Bearer` on a request clone only when the host equals the `APIURL` host, and `CheckRedirect` returns `*CrossHostRedirectError` (`:73`) for any other host. The token is read once per `Latest`, only on the REST path (`latestByAPI`, `highestListed`); the web redirect probe never calls `Token`. Tests build `GitHubSource` by struct literal, so nothing is precomputed in `NewGitHubSource`. The ETag cache is a separate file (`NewFileResponseCache`, `githubcache.go:46`), not part of `State`, since a custom `StateStore` would not carry new fields.
