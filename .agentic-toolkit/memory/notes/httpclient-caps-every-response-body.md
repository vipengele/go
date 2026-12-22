---
name: httpclient-caps-every-response-body
kind: gotcha
description: httpclient's Request.Response caps the body of every status, 4xx/5xx included; only the Content-Length refusal is limited to status < 400 with a body, and cappedBody avoids limit+1 overflow under a MaxInt64 cap.
anchors:
  - path: source/httpclient/terminals.go
    blob: 9e3eed0c1013
  - path: source/httpclient/client.go
    blob: 313e4bdf32da
confidence: verified
---

`Request.Response` wraps a status >= 400 body in `capBody` with `MaxResponseBytes` too (`source/httpclient/terminals.go:132-138`), so a caller reading a hostile error stream with `io.ReadAll` is bounded. Only the up-front `Content-Length` refusal (`capped`, `terminals.go:185-200`) is limited: it runs below status 400, and is skipped for a response that carries no body — HEAD, 204, 304 (`bodyless`, `terminals.go:285-289`). `JSON`, `Text` and `Do` turn a status >= 400 into a `*StatusError` (`receive`, `terminals.go:173-175`) holding at most the smaller `MaxResponseErrorBytes` (`statusError`, `terminals.go:217-282`).

`cappedBody.Read` computes `remaining+1` only when `remaining < len(p)` (`terminals.go:357-361`): a cap of `math.MaxInt64` is accepted by `resolveCap` (`source/httpclient/client.go:123`) and an unconditional `limit+1` would overflow into a negative slice bound and panic on the first read (`TestTerminalsReadABodyUnderAnUnboundedCapOfMaxInt64`, `terminals_test.go:290`). Same trap as [[download-read-bound-saturates-at-maxint64]] in update.
