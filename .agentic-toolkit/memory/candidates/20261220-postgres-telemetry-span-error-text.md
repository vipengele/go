---
about: "postgres/telemetry strips error text from the spans otelpgx records because Postgres and pgx errors quote the rejected argument, but telemetry.Span on the caller's own span still records the raw error text"
saw:
  - source/postgres/telemetry/tracer.go
  - source/telemetry/core/span.go
---

`spanError` in `source/postgres/telemetry/tracer.go` replaces every error before otelpgx records it:
a `*pgconn.PgError` keeps only severity and SQLSTATE, the sentinels `pgx.ErrNoRows`,
`context.Canceled` and `context.DeadlineExceeded` pass through, anything else becomes its type name.
`WithDisableSQLStatementInAttributes` alone is not enough: otelpgx records `err.Error()` as the span
status and exception event, and a Postgres error quotes the value it rejects
(`invalid input syntax for type integer: "<arg>"`). The prepared statement name is also dropped,
since pgx derives `stmtcache_<hash>` from the statement text, and the span name is cut to the
leading letters of the first word because `SELECT'x'` would otherwise put a literal in it.

The guarantee covers only the spans the tracer records. `telemetry.Span`
(`source/telemetry/core/span.go`) records the text of any error its fn returns on the caller's own
span, so returning a raw pgx error from it exports the quoted argument; the DB tests
(`source/postgres/telemetry/dbtest_test.go`) return nil from that span for this reason. otelpgx also
creates a span only when the context already holds a recording span.
