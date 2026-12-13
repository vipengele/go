---
about: "httpclient caps every response body, Response on a status of 400 or above included, and cappedBody probes one byte past the limit without computing limit+1"
saw:
  - source/httpclient/terminals.go
  - source/httpclient/client.go
---

`Request.Response` wraps the body in `cappedBody` for every status, so a caller reading a hostile
error stream with `io.ReadAll` is bounded by `MaxResponseBytes`. Only the `Content-Length`
refusal is limited: it applies below status 400, and not to a response that carries no body (to a
HEAD request, or of status 204 or 304) (`source/httpclient/terminals.go`, `Response`, `capped`,
`bodyless`). `JSON`, `Text` and `Do` keep the smaller `MaxResponseErrorBytes` for the body a
`*StatusError` carries (`statusError`).

`cappedBody.Read` compares `len(p)-1 > limit-read` instead of computing `limit+1-read`: a cap of
`math.MaxInt64` is accepted by `resolveCap` (`source/httpclient/client.go`) and `limit+1` would
overflow into a negative slice bound and panic on the first read
(`TestTerminalsReadABodyUnderAnUnboundedCapOfMaxInt64`).
