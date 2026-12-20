# postgres/telemetry

Module `go.vipengele.org/postgres/telemetry`, directory `source/postgres/telemetry`, tag
`source/postgres/telemetry/vX.Y.Z`: a project nested inside `postgres` (ADR-0060), whose module
leaves this directory out. The package is named `telemetry`, like the core it adapts to; it imports
`go.vipengele.org/telemetry/core` under that same name, and an importer that needs both aliases the
core. It adapts a `postgres` pool to `go.vipengele.org/telemetry/core`: a query tracer option for
`postgres.Connect` built from a `*telemetry.Telemetry`, and the pool's statistics as metrics.

It requires `go.vipengele.org/postgres` and `go.vipengele.org/telemetry/core` at their tags, built
against their directories through `go.work`; neither requires it, so `postgres` stays free of the
OpenTelemetry SDK.

## Commands

Run from `source/postgres/telemetry`: `go build ./...`, `go vet ./...`, `go test -race -shuffle=on ./...`,
`golangci-lint run`. The database-gated tests, named `TestDB*`, skip unless `POSTGRES_TEST_DIRECT_URL`
and `POSTGRES_TEST_POOLED_URL` are set; `source/postgres/testdata/compose.yaml` starts the services
they need.

## Gotchas

- The tracer takes its tracer provider from the `Telemetry`, never from the OpenTelemetry global.
- The spans this package records carry no statement text, no arguments and no error text: a literal
  in a query is data, and a Postgres error quotes the value it rejects. A span is named by the
  statement's command keyword when it is in `operationName`'s fixed set, and `UNKNOWN` otherwise,
  so a statement run by its prepared statement name is `UNKNOWN` unless the name is itself a
  recognised keyword, which then names it (a query's name is read from the text passed to it,
  before a pgx `QueryRewriter` runs; a batch statement's name is read from the text the rewriter
  returns, since pgx rewrites queued statements before tracing them); a COPY span is named `COPY` and
  carries no table or column name. The span a caller runs the query under is the caller's own, and
  `telemetry.Span` records the text of any error its fn returns, so a caller that must keep
  arguments out of the collector does not return the raw database error from it. otelpgx traces a
  statement only under a recording span in its context.
- otelpgx's connection details stay on: spans carry `server.address`, `server.port`, the user name
  and the database name; no password is included.
- A disabled `Telemetry` returns no option and no tracer; the pool is built as if this package were
  not imported.
- `RecordStats` reads the pool's statistics through the `Telemetry`'s meter provider. Its metrics'
  `db.client.connection.pool.name` is the pool's `host:port/database`, the same server address,
  port and database the spans carry, with no user or password, and `postgres.role` is the
  `postgres.Role` the caller passes, as its `String()`. Only pools of the same role to the same
  host, port and database share a series, and then they collide in one series that describes
  neither (a gauge such as `pgxpool.max_connections` keeps one observation).
- The tracer records the `db.client.operation` duration and error metrics for each query, prepare,
  copy, connect and acquire, and for each batch as a whole with no operation name; a batch
  statement only increments the error count, under its operation name.
- `.golangci.yml` enables `depguard` in strict mode, `gochecknoglobals` and `forbidigo`: a new
  import outside the allow list or a package-level variable fails lint.
