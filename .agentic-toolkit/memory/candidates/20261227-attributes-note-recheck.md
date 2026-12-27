---
about: "attributes are still shared per context; the ai/anthropic half of the note was not re-checked"
saw:
  - source/httpclient/attributes.go
  - source/httpclient/request.go
  - source/httpclient/oauth2.go
targets: httpclient-attributes-are-shared-per-context
verdict: still-true
---

`WithAttributes` returns a context that already has a set (`attributes.go:105-111`); `boundOrigin`
reads `requestBaseURLKey{}` from the request context (`oauth2.go`), set in `Request.send`.
`source/ai/anthropic/doer.go` was not read.
