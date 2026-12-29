---
about: "net/http fails a 3xx whose Location does not parse before CheckRedirect runs, and its error quotes the Location whole, userinfo and signed query included"
saw:
  - source/github/internal/rest/download.go
  - source/github/releases_web.go
---

`withoutQueries` in `source/github/internal/rest/download.go` keeps the text only of causes known
not to quote a Location; a pattern that scrubs userinfo out of the free text misses a space, a slash
or a `?` in it. `LatestReleaseTag` in `source/github/releases_web.go` gets such a redirect as a plain
error rather than a response.
