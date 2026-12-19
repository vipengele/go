# telemetry/daemon

Module `go.vipengele.org/telemetry/daemon`, directory `source/telemetry/daemon`. The package is
named `daemon`, not `telemetry/daemon`: importers alias it, `telemetrydaemon
"go.vipengele.org/telemetry/daemon"`, beside `go.vipengele.org/daemon`. It adapts a vipengele daemon
to `go.vipengele.org/telemetry/core`: spans for the Supervisor's events, runtime and host metrics,
and log export.

## Commands

Run from `source/telemetry/daemon`: `go build ./...`, `go vet ./...`, `go test -race -shuffle=on ./...`,
`golangci-lint run`.

## Layout

- `settings.go` — `Settings`, the telemetry section a daemon's configuration holds (the keys of
  core's `Config`), `DefaultSettings`, `Config`, `Validate`.
- `setup.go` — `Setup` builds the `Telemetry` and returns a `Result` whose `Runners()` and
  `Options()` a tool appends to its daemon; both are empty when telemetry is disabled. `Option`s:
  `WithErrorHandler`, `WithTelemetryOptions`. When enabled, `Setup` sets the OpenTelemetry global
  and sends the records of the tool's `Redacting` logger to the exporter.
- `runner.go` — the Runner `Setup` returns: `Order()` is `math.MinInt`, so it starts first and
  stops last. `Start` begins the process metrics; `Stop` flushes every signal and shuts the
  `Telemetry` down within what remains of the grace period.
- `observer.go` — the `daemon.Observer` the Options install: one span per Runner, reload and update
  event sequence. A span carries `error.type` and never error text.
- `metrics.go` — `startProcessMetrics`, the runtime and host instrumentation.

## Gotchas

- A run that ends before any Runner starts (instance lock held, update guard rollback, `Boot`
  failure) has no stop phase to flush in; the tool calls `Result.Telemetry().Shutdown` after `Run`
  returns. `Shutdown` is idempotent, so the call is safe after a normal run too.
- Error text never reaches a span, since it can hold secrets; label failures with the daemon
  sentinel or the innermost error type (`errType`). `redaction_test.go` guards this.
- A collector that is down never fails the daemon: its errors go to the `WithErrorHandler` sink.
- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint.
- The Observer is called synchronously and from more than one goroutine; `observer` guards its span
  map accordingly.
