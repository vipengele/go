---
about: "a zero-config httpclient.Client cannot serve update's GitHub traffic: it logs every call to the default logger, caps bodies at 10 MiB, refuses the cross-host redirect asset downloads take, and its JSON terminal mishandles a 304"
saw:
  - source/httpclient/client.go
  - source/httpclient/redirect.go
  - source/httpclient/terminals.go
  - source/httpclient/logging.go
  - source/update/github.go
  - source/update/download.go
---

- `build` uses `logging.Default()` without `WithLogger` (`client.go`), and `callLevel` records a
  successful call at Info; update's background check prints nothing but its notice.
- `defaultMaxResponseBytes` is 10 MiB (`client.go`); update reads a 32 MiB list page
  (`github.go`, `maxListResponseBody`) and a 256 MiB archive.
- The zero `RedirectPolicy` refuses another hostname (`redirect.go`, `CheckRedirect`); release
  assets redirect to a CDN. It compares hostnames only, so another port is followed with the
  credential stripped, where update's `apiClient` refuses it. Not following, for the
  `releases/latest` probe, takes a rule through `NewEngineWithRedirects`.
- `receive` treats every status below 400 as success (`terminals.go`), so `JSON` on a 304
  decodes an empty body; conditional requests need `Response`.
