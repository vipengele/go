---
about: "github sends web pages and downloads to other hosts through the Transport of a WithHTTPClient client, so only the documented contract keeps a credential-adding Transport from leaking a token"
saw:
  - source/github/internal/rest/download.go
  - source/github/internal/rest/web.go
  - source/github/options.go
---

`newDownloadEngine` and `newPageEngine` copy the caller's `http.Client`, clearing `Jar` and
`CheckRedirect` and keeping `Transport`, which carries proxy and TLS settings. `WithHTTPClient` in
`source/github/options.go` says the Transport must add no credential.
