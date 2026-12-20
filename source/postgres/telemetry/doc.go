// Package telemetry adapts go.vipengele.org/postgres to telemetry.
//
// It wires a postgres pool to a core *telemetry.Telemetry built with the core's providers: the
// query tracer option a tool passes to postgres.Connect records one span per statement through the
// Telemetry's tracer provider, and RecordStats exports the pool's statistics through its meter
// provider. A disabled Telemetry returns no option, so the pool runs untraced.
//
// A span carries the operation and no statement text: the SQL and its arguments stay out of every
// span, so a literal in a query never reaches the collector.
package telemetry
