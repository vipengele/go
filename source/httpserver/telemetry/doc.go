// Package telemetry adapts a vipengele HTTP server to telemetry.
//
// It wraps the handler of the *http.Server that httpserver.Build returns with otelhttp, using the
// tracer and meter providers and the propagator of a go.vipengele.org/telemetry/core Telemetry, so
// each request is a server span and a set of HTTP server metrics. By default the traceparent and
// baggage of an incoming request are trusted: its span continues the incoming trace, and a client's
// sampled flag decides sampling under the core's ParentBased sampler. WithPublicEndpoint and
// WithPublicEndpointFn make a request's trace context a link on a new root span, which the core's
// sampler decides and which has its own trace ID. Baggage stays in the request context even then, so
// a service that propagates outbound carries it on. A disabled Telemetry leaves the server's Handler
// unchanged.
//
// WithRedaction gives the adapter the Redaction that redacts the error text of the server span.
// Without it that span carries the error's type alone. The error text of a span a handler starts
// itself, through telemetry.Span or any tracer, is redacted only when the service builds the core
// Telemetry with telemetry.WithSpanErrorText over the same Redaction, as
// telemetry.WithSpanErrorText(redaction.New(red).Text) beside WithRedaction(red); without it those
// spans export their error text as written. The URL attributes of a span never carry a query value or the userinfo of a URL.
package telemetry
