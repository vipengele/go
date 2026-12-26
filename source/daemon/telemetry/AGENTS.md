# daemon/telemetry

Module `go.vipengele.org/daemon/telemetry`, directory `source/daemon/telemetry`, tag
`source/daemon/telemetry/vX.Y.Z`: a project nested inside `daemon` (ADR-0060), whose module leaves
this directory out. The package is named `telemetry`, like the core it adapts to; it imports
`go.vipengele.org/telemetry/core` under that same name, and an importer that needs both aliases the
core. It adapts a vipengele daemon to `go.vipengele.org/telemetry/core`: spans for the Supervisor's
events, runtime and host metrics, and log export.

It requires `go.vipengele.org/daemon` and `go.vipengele.org/telemetry/core` at their tags, built
against their directories through `go.work`; neither requires it, so `daemon` stays free of the
OpenTelemetry SDK.

## Commands

Run from `source/daemon/telemetry`: `go build ./...`, `go vet ./...`, `go test -race -shuffle=on ./...`,
`golangci-lint run`.

## Layout

- `settings.go` — `Settings`, the telemetry section a daemon's configuration holds (the keys of
  core's `Config`), `DefaultSettings`, `Config`, `Validate`.
- `setup.go` — `Setup` builds the `Telemetry` and returns a `Result` whose `Runners()` and
  `Options()` a tool appends to its daemon; both are empty when telemetry is disabled. `Option`s:
  `WithErrorHandler`, `WithTelemetryOptions`, `WithRedaction`. When enabled, `Setup` sets the OpenTelemetry global
  and adds the log bridge to the tool's `Redacting` logger.
- `runner.go` — the Runner `Setup` returns: `Order()` is `math.MinInt`, so it starts first and
  stops last when listed ahead of every other Runner with that Order (a tool lists `Runners()`
  first). `Start` begins the process metrics; `Stop` flushes every signal and shuts the
  `Telemetry` down within what remains of the grace period.
- `observer.go` — the `daemon.Observer` the Options install: one span per Runner, reload and update
  event sequence. A span carries `error.type`, and the error text redacted by the `WithRedaction`
  Redaction as its Error status description, never unredacted text; a rejected reload's span has no
  description.
- `metrics.go` — `startProcessMetrics`, the runtime and host instrumentation.

## Gotchas

- A `daemon.New` error, and a run that ends before any Runner starts (instance lock held, update
  guard rollback, `Boot` failure), have no stop phase to flush in; the tool defers a bounded
  `Result.Telemetry().Shutdown` right after `Setup` succeeds. `Shutdown` is idempotent, so the call
  is safe after a normal run too. After a grace period that ran out it can itself start the shutdown
  and hold the process up to its timeout past `Run` (`Stop` may not have begun); the tool fits the
  grace period and that timeout within its service manager's stop window.
- The exporter receives every record the logger's redacting handler emits, redacted by the logger's
  `Redaction` and nothing more. The bridge decides its own level, so a record below the logger's
  local level is exported though never written. What only the `RedactingWriter` redacts in the
  written line (the object of a `WithGroup` group under a sensitive key name) is exported
  unredacted; a secret is logged as an attribute whose key the `Redaction` names. Error text the
  Supervisor logs under `"err"` has the query values, fragment and userinfo password of every
  `*url.Error` stripped by the Supervisor; any other credential the `Redaction` does not match
  reaches the collector, and the tool adds a `Pattern` rule, since `Keys` never matches a
  `name=value` parameter inside a string. `redaction_test.go` guards the query case with the HTTP
  preset and no `Pattern` rule. A nil logger attaches no bridge,
  but the global logger provider still exports what an OpenTelemetry log emitter writes;
  `Settings.Logs` false disables all log export. Every record reaching the logger's handler is exported,
  including `logging.Default` records of libraries when `slog.Default` writes through
  `logger.Handler()` (cli core's `WithLogging`); a tool keeps those off the collector by passing
  `Setup` a Logger that is not the slog default. Records written before `Setup` are not exported.
- A span carries error text only with `WithRedaction`, as the Error status description, redacted
  by the Redaction the tool builds its logger with (one `redaction.Redactor`, never one reached
  through a logger). Without it a failure is labelled by the daemon sentinel or the innermost error
  type (`errType`) alone, so no text is exported unredacted by default. The zero Redaction redacts
  nothing: passing it exports error text as written. The observer's error is the Supervisor's
  unstripped one, so a URL query token reaches the span description unless a `Pattern` rule of
  that Redaction matches it. `redaction_test.go` guards this. The span of an `EventReloadRejected`
  never carries the text, with any Redaction: it may quote a configuration value no rule
  recognises. `observer_test.go` guards this.
- A collector that is down never fails the daemon: its errors go to the `WithErrorHandler` sink.
- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint.
- The Observer is called synchronously and from more than one goroutine; `observer` guards its span
  map accordingly.
