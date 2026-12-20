---
about: "otelhttp v0.73.0 records url.query on a server span and redacts only sig and X-Amz-/X-Goog- keys, and sets http.route only from a Request.Pattern present when the span starts"
saw:
  - source/httpserver/telemetry/wrap.go
  - source/httpserver/telemetry/redaction_test.go
---

`Wrap` hands otelhttp a copy of the request whose URL has no userinfo, query or fragment
(`serveStripped`), because otelhttp would otherwise export `url.query` with every value but those few
keys, so `?token=` would reach the collector. otelhttp v0.73.0 records no `url.full` on a server span.
It sets `http.route` only from a Pattern the request already carries at span start, so a wrapper
outside the mux (and outside `httpserver.Build`, whose middlewares copy the request) never gets the
attribute; the span name carries the route only when a mux behind the wrapper sets `Request.Pattern`
on the request the wrapper hands on (`serveOriginal` copies it back). `httpclient` has no importable URL
helper for this rule; its own is the unexported `redactURLError` in `source/httpclient/engine.go`.
