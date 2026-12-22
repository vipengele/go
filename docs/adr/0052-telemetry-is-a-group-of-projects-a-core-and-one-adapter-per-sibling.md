# Telemetry is a group of projects: a core and one adapter per sibling

Status: accepted, partly superseded by ADR-0060
(`0060-an-adapter-lives-with-the-project-it-adapts-as-a-nested-module.md`), which places each
adapter with the project it adapts, as the nested project `<project>/telemetry`, and leaves
`source/telemetry` holding only `telemetry/core`. Superseded: the rule "A grouping directory" as it
lists the adapters, and the `telemetry/<sibling>` names of the adapters throughout. The rest stands.
It applies ADR-0001, ADR-0004 and the reasoning of
`0048-httpclient-is-a-project-of-its-own.md` and
`0050-postgres-is-a-project-of-its-own-on-pgx-with-pooled-and-direct-endpoints-and-a-forward-migration-runner.md`:
a dependency that only some consumers want belongs in a project of its own.

A service wants tracing, metrics and logs sent to a collector chosen by configuration, and wants its
HTTP server, HTTP client, database and daemon wired to them. The OpenTelemetry SDK and its OTLP
exporters pull grpc and protobuf. `httpserver` and `httpclient` require nothing outside the standard
library, `postgres` requires pgx alone, and `daemon` must not carry an SDK for a tool that never turns
telemetry on.

## The rule

- **A grouping directory.** `source/telemetry/` holds projects and no `go.mod` (ADR-0004): `core`,
  the module `go.vipengele.org/telemetry/core`, tagged `source/telemetry/core/vX.Y.Z`. Each adapter
  is the nested project `<sibling>/telemetry` of the sibling it adapts (ADR-0060):
  `httpserver/telemetry`, `httpclient/telemetry`, `postgres/telemetry` and `daemon/telemetry`. An
  adapter requires the core, and the sibling it adapts when it uses that sibling's API.
- **The core builds a Telemetry.** `telemetry/core` requires the OpenTelemetry SDK and exporters and no
  sibling but `commons`, the foundation every library may require (the core uses
  `commons/execctx`). It exports a plain `Config` struct with `config` and `doc` tags and a
  `Validate`, and does not
  require `config`; a tool embeds it as a section of its configuration. `enabled` is false by
  default. The **Exporter** is `otlp_grpc`, `otlp_http`, `stdout` or `none`, one for all three signals,
  with the endpoint, `insecure`, a sampling ratio, a metrics interval and a per-signal switch.
  Credentials for a collector come from the environment provider or an option and are never written to
  a default file or logged. The SDK's own `OTEL_*` variables stay in force for what the configuration
  leaves unset; the configuration wins.
- **Disabled does nothing.** A disabled configuration builds no SDK and starts no goroutine, and
  returns no-op providers that every adapter accepts unchanged.
- **No process globals by default.** The core returns its providers and sets neither the OpenTelemetry
  globals nor `slog`'s default. Adapters take providers and the propagator explicitly. `SetGlobal` is an
  opt-in for a tool whose third-party instrumented libraries read the globals, and the daemon adapter
  calls it when enabled, because a daemon is one per process.
- **A collector that is down never fails the service.** Export is asynchronous and its errors are
  logged.
- **Shutdown.** `Shutdown(ctx)` flushes traces, then metrics, then logs, within a context that is not
  the cancelled run context. A standalone service calls it after `Serve` returns.
- **A span helper.** The Telemetry travels in the `context.Context`. `Span(ctx, name, fn)` runs `fn` in
  a child span of the span the context holds, records the error and status, ends the span, and records a
  panic before re-raising it. `Go(ctx, name, fn)` starts a goroutine whose span is a child of the
  caller's and which inherits the caller's cancellation. Without a Telemetry in the context both use
  the parent span's provider, then a no-op.
- **Logs go through the Redacting logger.** The core supplies an OpenTelemetry `slog` bridge as a
  downstream handler of a Redacting logger (ADR-0051), so the exporter receives only redacted records.
  The core has no redaction rules.
- **Use the OpenTelemetry instrumentation.** The adapters call `otelhttp` for the server and the client
  and a pgx tracer for `postgres`, and write no instrumentation of their own. `httpclient/telemetry`
  is an `httpclient` Filter in the observability slot; `httpserver/telemetry` wraps the handler of the
  built server so Recover and the request log sit inside the span; `postgres/telemetry` sets the tracer
  on the pgx configuration.
- **The daemon.** `daemon` gains a standard-library-only `WithObserver`, an interface that receives a
  Runner's start, stop and failure, a reload and an update event, in the manner of `resilience`'s
  listeners; it imports no OpenTelemetry module. `daemon/telemetry` exports a `Settings` section that
  holds the core `Config`, whose `enabled` switches telemetry on, and a tool embeds it beside its other
  settings. When it is
  enabled the adapter builds the Telemetry, sets the globals, and returns a Runner and the observer. The
  Runner starts first, with a low order, so it stops last and flushes the spans of the other Runners'
  shutdown. It emits spans for the Runner lifecycle and the process metrics of the contrib `runtime` and
  `host` instrumentation. When disabled it returns neither.

## Considered options

- **One `telemetry` project.** Every consumer would resolve pgx, the pgx tracer, `httpclient`, `daemon`
  and the SDK together, which ADR-0048 and ADR-0050 reject.
- **One adapter project for the HTTP server and client.** A server-only service would resolve
  `httpclient`, and the two would release together though their changes are independent.
- **`daemon` requiring `telemetry/core` and holding the config field.** Every daemon would resolve grpc
  and protobuf with telemetry off.
- **Instrumentation written here.** The contrib packages already instrument HTTP and pgx; a copy would
  have to follow their conventions.
- **The core setting the OpenTelemetry globals.** Tests that set up telemetry could not run in parallel,
  two Telemetries in one process would overwrite each other, and code that reads the globals would
  behave according to who set them first.
- **A Prometheus pull exporter.** The platform pushes to a configured consumer.

## Consequences

- Each adapter item waits for the Feature that builds its sibling, and places the adapter under that
  sibling (ADR-0060): `httpserver` (#331), `httpclient`
  (#235) and `postgres` (#332).
- Each new project needs the entries every project needs (ADR-0047), and its first release waits for its
  vanity registry entry.
- Request logging of the HTTP client and server is the work of their own Features, which wait for the
  logging change of ADR-0051.
