---
about: "update's token-stays-on-the-API-host rationale holds after config.go and ADR-0085 moved"
saw:
  - source/update/githubauth.go
  - source/update/config.go
  - source/update/download.go
targets: update-github-token-stays-on-the-api-host
verdict: still-true
---

`Config.resolve` builds the default `GitHubSource` over `r.HTTPClient`
(`source/update/config.go`, the `r.Source == nil` block), which `Config.get` in `download.go`
also uses. `apiClient` (`githubauth.go:54`), `tokenTransport.RoundTrip` (`:109`) and the
`CrossHostRedirectError` return (`:73`) are as the note says.
