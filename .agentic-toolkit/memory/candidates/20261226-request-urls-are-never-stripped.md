---
about: "nothing strips, masks or withholds a part of a request URL, on purpose: the threat model assumes a request URL carries nothing private, so do not add URL redaction to an error, a log or a span"
saw:
  - docs/THREAT_MODEL.md
  - source/httpclient/engine.go
  - source/httpclient/telemetry/filter.go
  - source/httpserver/telemetry/wrap.go
---

`docs/THREAT_MODEL.md` ("Logs, errors and telemetry") states the assumption. A rule that recognised a
credential inside error text was tried and abandoned: each version missed another form of URL (a raw `/`
or `@` in a userinfo, punycode, a flattened error), and withholding whole messages hid harmless ones.

Supersedes the URL half of `httpclient-telemetry-restores-url-and-trailer-inside-otelhttp`: the Filter
gives `otelhttp` the request as it is. The trailer half holds: `otelhttp` clones the request and its
`Trailer` map, and `TestFilterSendsTheCallersTrailerMap` fails when `trailerKey` in
`source/httpclient/telemetry/filter.go` does not hand the caller's map past it.
