# httpclient/telemetry

Module `go.vipengele.org/httpclient/telemetry`, directory `source/httpclient/telemetry`, tag
`source/httpclient/telemetry/vX.Y.Z`: a project nested inside `httpclient` (ADR-0060), whose module
leaves this directory out. The package is named `telemetry`, like the core it adapts to; it imports
`go.vipengele.org/telemetry/core` under that same name, and an importer that needs both aliases the
core. It adapts a vipengele HTTP client to `go.vipengele.org/telemetry/core` through `otelhttp`,
using the core's providers and propagator.

It requires `go.vipengele.org/httpclient`, `go.vipengele.org/telemetry/core` and
`go.vipengele.org/commons` at their tags, built against their directories through `go.work`; none of
them requires it, so `httpclient` stays free of the OpenTelemetry SDK.

## Commands

Run from `source/httpclient/telemetry`: `go build ./...`, `go vet ./...`,
`go test -race -shuffle=on ./...`, `golangci-lint run`.

## Layout

- `doc.go` — the package documentation, the contract of the adapter.

## Gotchas

- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint.
