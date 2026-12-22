# telemetry/core

Module `go.vipengele.org/telemetry/core`, directory `source/telemetry/core`. The package is named
`telemetry`, not `core`: importers write `telemetry "go.vipengele.org/telemetry/core"` or rely on the
package name. It wires OpenTelemetry (traces, metrics, logs) for a vipengele service.

## Commands

Run from `source/telemetry/core`: `go build ./...`, `go vet ./...`, `go test -race -shuffle=on ./...`,
`golangci-lint run`.

## Layout

- `config.go` — `Config` (the `config:`/`doc:`-tagged section a service embeds), `DefaultConfig`,
  `Validate`. `Config` holds no credential; collector headers go through `WithHeaders`.
- `exporter.go` — `Option`s (`WithHeaders`, `WithWriter`, `WithSpanErrorText`) and the per-signal
  exporter builders for `otlp_grpc`, `otlp_http`, `stdout` and `none`.
- `telemetry.go` — `New`, `Telemetry` (the three providers and the propagator), `Shutdown`, `SetGlobal`,
  `WithErrorHandler`. A disabled `Config` yields a `Telemetry` with no SDK.
- `spanredact.go` — the span wrapper through which `WithSpanErrorText` rewrites, at export, the
  description of an Error status and the `exception.message` of every `exception` event, copying the
  events so the SDK snapshot other processors share is never written. Without the option, spans are
  exported unchanged and nothing is allocated. Core holds no redaction rules and imports from
  `go.vipengele.org/commons` only `commons/execctx`; the caller passes the redaction function, such
  as one from `commons/redaction`.
- `spanerrortext.go` — `RedactingSpan` and `RedactingTracerProvider`, through which the HTTP
  adapters (`httpserver/telemetry`, `httpclient/telemetry`) redact the error text of their spans as it
  is written: the Error status description and the `exception.message` of `RecordError` and of an
  `exception` event go through the `func(string) string` given, and a nil one drops the text while
  `RecordError` keeps `exception.type` (`errType`, the type of the first non-generic error of the
  chain). A tracer's `Start` puts the redacting span in the returned context. Like `spanredact.go`,
  it takes the function rather than importing `commons/redaction`.
- `span.go` — `Span` and `Go` run a function in a span and record its error, and `Start` returns the
  context and an end function for the same span; all three copy the execution context node onto it
  as `execution_context.id`, `.chain` and `.entry_point` and one attribute per string, bool, int64 or
  float64 property, re-read at span end. `NewContext` and `FromContext` carry a `Telemetry` in a
  context.
- `logbridge.go` — `NewLogHandler`, an `slog.Handler` that emits to the logger provider.

## Gotchas

- `.golangci.yml` enables `depguard` in strict mode and `gochecknoglobals`: a new import outside
  the allow list, or a package-level variable, fails lint.
- The OTLP log exporters (`otlploggrpc`, `otlploghttp`) are pre-1.0; every other OpenTelemetry
  dependency is stable. Keep their versions aligned when bumping.
- `Insecure` sends headers unencrypted; keep that warning on the field.
