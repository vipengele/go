// Package telemetry adapts a vipengele HTTP server to telemetry.
//
// It wraps the handler of the *http.Server that httpserver.Build returns with otelhttp, using the
// tracer and meter providers and the propagator of a go.vipengele.org/telemetry/core Telemetry, so
// each request is a server span and a set of HTTP server metrics, and the trace context of an
// incoming request continues in its span. A disabled Telemetry leaves the server's Handler
// unchanged.
//
// WithRedaction gives the adapter the Redaction that redacts the error text of a span. Without it a
// span carries the error's type alone, so no error text is exported unredacted by default. The URL
// attributes of a span never carry a query value or the userinfo of a URL.
package telemetry
