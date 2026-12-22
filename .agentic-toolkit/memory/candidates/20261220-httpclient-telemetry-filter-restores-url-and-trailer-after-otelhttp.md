---
about: "otelhttp clones the request it sends, so the httpclient telemetry Filter hands it a URL-stripped copy and restores the caller's URL and Trailer map inside it"
saw:
  - source/httpclient/telemetry/filter.go
  - source/httpclient/retry.go
---

`otelhttp.NewTransport` records `url.full` from the request's URL, redacting only a few known query keys, and it calls `Request.Clone`, which deep-copies `Trailer`. The Filter in `source/httpclient/telemetry/filter.go` therefore sends otelhttp a copy whose URL has no userinfo, query, fragment or opaque text (`sendStripped`), and `sendOriginal`, inside otelhttp, puts back the caller's URL and the caller's `Trailer` map before the request goes on. Without the Trailer line a body that sets trailer values at EOF writes them into a map nobody sends, and the trailers go out empty with no error; `source/httpclient/retry.go` shares the map with each attempt for the same reason.

The Filter propagates trace context only. Baggage carries values an inbound caller chose, and the Filter would send it to every host the client calls, so it is opt-in through `WithBaggage`.
