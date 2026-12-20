# httpclient/telemetry

Module `go.vipengele.org/httpclient/telemetry`, directory `source/httpclient/telemetry`, tag
`source/httpclient/telemetry/vX.Y.Z`: a project nested inside `httpclient` (ADR-0060), whose module
leaves this directory out. The package is named `telemetry`, like the core it adapts to; it imports
`go.vipengele.org/telemetry/core` under that same name, and an importer that needs both aliases the
core. It adapts a vipengele HTTP client to `go.vipengele.org/telemetry/core` through `otelhttp`,
using the core's providers, and its propagator only with `WithBaggage`.

It requires `go.vipengele.org/httpclient`, `go.vipengele.org/telemetry/core` and
`go.vipengele.org/commons` at their tags, built against their directories through `go.work`; none of
them requires it, so `httpclient` stays free of the OpenTelemetry SDK.

## Commands

Run from `source/httpclient/telemetry`: `go build ./...`, `go vet ./...`,
`go test -race -shuffle=on ./...`, `golangci-lint run`.

## Layout

- `doc.go` — the package documentation, the contract of the adapter.
- `filter.go` — `Filter` returns the `httpclient.Filter` (named `FilterName`, at
  `httpclient.OrderObservability`, outside the retry band) that sends each request through
  `otelhttp.NewTransport` with the `Telemetry`'s providers and the W3C TraceContext propagator
  (the `Telemetry`'s propagator, baggage included, with `WithBaggage`), and returns `nil, false`
  for a disabled or nil `Telemetry`. `Option`s: `WithRedaction`, `WithBaggage`. `sendStripped` and `sendOriginal`
  are the URL-stripping shim pair: the first hands `otelhttp` a request whose URL has no userinfo,
  query, fragment or opaque text and keeps the original request in the request context, the second restores
  its URL and its `Trailer` map (`otelhttp` clones the request, and a body writes trailer values into
  the caller's map) for the wrapped `Transport`. `otelhttp` gets the `Telemetry`'s tracer provider
  wrapped by the core's `telemetry.RedactingTracerProvider`, so the error text of `SetStatus`,
  `RecordError` and `AddEvent` on the client span, and on that span as an inner Filter finds it in
  the request context, is redacted by the `Redaction` given, and reduced to the error type without
  one.
- `filter_test.go` — the client span and the `traceparent` it sends, the `baggage` header sent only
  with `WithBaggage`, one span for a retried request,
  the disabled case and the URL the wrapped `Transport` sends, against a recorder that exports spans
  as JSON.
- `redaction_test.go` — guards that no span carries a query value or userinfo, for a sent and a
  failed request, and that error text is redacted for every `Redaction` case.

## Gotchas

- A disabled or nil `Telemetry` returns no Filter; httpclient refuses a nil Filter, so a caller adds
  it only when `Filter` reports true.
- A request carries the `traceparent` and no `baggage` header unless the Filter is built with
  `WithBaggage`. Baggage can carry internal identifiers and values an inbound caller chose, and the
  Filter sends to every host the client calls, so `WithBaggage` is only for a client whose hosts are
  all inside the trust boundary.
- The client span carries error text only with `WithRedaction`; without it, the error's type alone.
  The text is that of the error the wrapped `Transport` returns: httpclient's `Engine` cuts a
  `*url.Error`'s URL to scheme, host and path, and another engine's error text reaches the
  `Redaction` as written.
- The tests' retry policy is a hand-written `resilience.Policy`: `depguard` allows no import of
  `go.vipengele.org/resilience`.

- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint.
