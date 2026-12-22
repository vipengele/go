---
name: httpclient-telemetry-restores-url-and-trailer-inside-otelhttp
kind: gotcha
description: The httpclient telemetry Filter gives otelhttp a URL-stripped copy and restores the caller's URL and Trailer map inside it; without the Trailer line, trailers are sent empty with no error.
anchors:
  - path: source/httpclient/telemetry/filter.go
    blob: 4595d78e643e
  - path: source/httpclient/retry.go
    blob: 5550ef0a35cd
confidence: verified
---

otelhttp records the span's URL attributes from the request it is given and redacts only a few known
query keys, so `sendStripped` hands it a copy without userinfo, query, fragment or opaque text
(`source/httpclient/telemetry/filter.go:126-143`). `sendOriginal`, running inside otelhttp, puts back the
caller's URL (`filter.go:149-157`).

The `req.Trailer = orig.Trailer` line there (`filter.go:153`) looks redundant and is not: otelhttp calls
`Request.Clone`, which deep-copies `Trailer`, while the body sets trailer values at EOF on the caller's
map. Sending the clone's map sends empty trailers silently. `source/httpclient/retry.go:287-293` shares
the map with its attempt for the same reason. Any new layer that clones a request must do likewise.

The Filter propagates trace context only (`filter.go:101-104`): baggage can hold values an inbound
caller chose and would go to every host the client calls, so it is opt-in by `WithBaggage`
(`filter.go:27-36`).
