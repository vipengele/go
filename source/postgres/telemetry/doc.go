// Package telemetry adapts go.vipengele.org/postgres to telemetry.
//
// It wires a postgres pool to a core *telemetry.Telemetry built with the core's providers: the
// query tracer option Options returns, which a tool passes to postgres.Connect, records a span
// through the Telemetry's tracer provider for each statement run under a recording span, and
// RecordStats exports the pool's statistics through its meter provider. A disabled Telemetry
// returns no option, so the pool runs untraced.
//
// A span this package records is named by the statement's command keyword when it is one the
// tracer recognises, and UNKNOWN otherwise, so a statement run by its prepared statement name is
// UNKNOWN unless the name is itself a recognised keyword, which then names it; a COPY span is named
// COPY and carries no table name. It
// carries no statement text, no arguments and no error text. otelpgx's connection details stay on:
// a span carries server.address, server.port, the user name and the database name; no password is
// included. The pool metrics' db.client.connection.pool.name is the pool's host:port/database,
// the same server address, port and database the spans carry, with no user or password, and their
// postgres.role is the String of the role the caller passes to RecordStats. Only pools of the same
// role to the same host, port and database share a series, and then they collide in one series that
// describes neither. The span a caller runs the query under is
// the caller's own: telemetry.Span records the text of any error its fn returns, and a database
// error quotes the value it rejects, so a caller that must keep arguments out of the collector does
// not return the raw database error from a telemetry.Span.
package telemetry
