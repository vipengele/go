---
about: "httpclient caps every response body, Response on a status of 400 or above included, and cappedBody probes one byte past the limit without computing limit+1"
saw:
  - source/httpclient/terminals.go
  - source/httpclient/client.go
---

`Request.Response` wraps the body in `cappedBody` for every status, so a caller reading a hostile
error stream with `io.ReadAll` is bounded by `MaxResponseBytes`. Only the `Content-Length`
refusal is limited to statuses below 400 (`source/httpclient/terminals.go`, `Response`, `capped`),
and `JSON`, `Text` and `Do` keep the smaller `MaxResponseErrorBytes` for the body a `*StatusError`
carries (`statusError`). A review of the first version flagged the unwrapped error body as an
unbounded read.

`cappedBody.Read` compares `len(p)-1 > limit-read` instead of computing `limit+1-read`: a cap of
`math.MaxInt64` is accepted by `resolveCap` (`source/httpclient/client.go`) and `limit+1` would
overflow into a negative slice bound and panic on the first read
(`TestTerminalsReadABodyUnderAnUnboundedCapOfMaxInt64`).
