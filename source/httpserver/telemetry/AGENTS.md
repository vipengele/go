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

## Gotchas

- A disabled `Telemetry` leaves the server's `Handler` unchanged.
- A span carries error text only with `WithRedaction`, redacted by the `Redaction` it is given.
  Without it a span carries the error's type alone, so no text is exported unredacted by default.
- A URL in a span attribute never carries a query value or userinfo.
- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint.
