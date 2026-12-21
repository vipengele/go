# httpserver/telemetry

Module `go.vipengele.org/httpserver/telemetry`, directory `source/httpserver/telemetry`, tag
`source/httpserver/telemetry/vX.Y.Z`: a project nested inside `httpserver` (ADR-0060), whose module
leaves this directory out. The package is named `telemetry`, like the core it adapts to; it imports
`go.vipengele.org/telemetry/core` under that same name, and an importer that needs both aliases the
core. It adapts a vipengele HTTP server to `go.vipengele.org/telemetry/core`: it wraps the handler of
the `*http.Server` that `httpserver.Build` returns with `otelhttp`, using the core's providers and
propagator.

It requires `go.vipengele.org/httpserver` and `go.vipengele.org/telemetry/core` at their tags, built
against their directories through `go.work`; neither requires it, so `httpserver` stays free of the
OpenTelemetry SDK.

## Commands

Run from `source/httpserver/telemetry`: `go build ./...`, `go vet ./...`,
`go test -race -shuffle=on ./...`, `golangci-lint run`.

## Layout

- `doc.go` — the package documentation, the contract of the adapter.
- `wrap.go` — `Wrap` instruments the `Handler` of the `*http.Server` that `httpserver.Build`
  returns with `otelhttp`, using the `Telemetry`'s providers and propagator, and leaves it unchanged
  when telemetry is disabled. `Option`s: `WithRedaction`, `WithPublicEndpoint`, `WithPublicEndpointFn`. `serveStripped` and `serveOriginal` are
  the URL-stripping shim pair: the first hands `otelhttp` a request whose URL has no query values or
  userinfo and keeps the original in the request context, the second restores the original request
  for the wrapped handler, the server span in its context wrapped by the core's
  `telemetry.RedactingSpan`, so the error text of `SetStatus`, `RecordError` and `AddEvent` is
  redacted by the `Redaction` it is given, and is reduced to the error type without one. It covers
  the server span only.
- `wrap_test.go` — the server span, its route name, trace context continuation and its link on a public endpoint, a `recover` 500,
  the disabled case and the request the handler receives, against a recorder that exports spans as
  JSON.
- `redaction_test.go` — guards that no span carries a query value or userinfo, and that error text
  is redacted for every `Redaction` case.
- `childspan_test.go` — guards that a span a handler starts through `telemetry.Span` is redacted when
  the core is built with `WithSpanErrorText`.

## Gotchas

- A disabled `Telemetry` leaves the server's `Handler` unchanged.
- The server span carries error text only with `WithRedaction`, redacted by the `Redaction` it is
  given; without it, the error's type alone. A span a handler starts itself (`telemetry.Span` or any
  tracer) is redacted only when the service builds `telemetry/core` with
  `telemetry.WithSpanErrorText(redaction.New(red).Text)` over the same `Redaction`; without it that
  span exports its error text as written.
- An incoming `traceparent` and baggage are trusted by default: a client's sampled flag decides
  sampling under the core's `ParentBased` sampler and it chooses the trace ID, as any client may claim
  an `X-Correlation-Id`. `WithPublicEndpoint` and `WithPublicEndpointFn` make a request's trace
  context a link on a new root span instead; baggage stays in the request context even then, so a
  service that propagates outbound carries it on.
- A URL in a span attribute never carries a query value or userinfo.
- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint.
