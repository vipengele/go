// Package telemetry adapts go.vipengele.org/postgres to telemetry.
//
// It wires a postgres pool to a core *telemetry.Telemetry built with the core's providers: the
// query tracer option Options returns, which a tool passes to postgres.Connect, records a span
// through the Telemetry's tracer provider for each statement run under a recording span, and
// RecordStats exports the pool's statistics through its meter provider. A disabled Telemetry
// returns no option, so the pool runs untraced.
//
// A span carries the operation and no statement text: the SQL, its arguments and the text of its
// error stay out of every span, so a literal in a query never reaches the collector.
package telemetry
