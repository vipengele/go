// Package telemetry wires OpenTelemetry for a vipengele service.
//
// A Config is a plain value naming the service and the exporter. New builds a Telemetry from it:
// the tracer, meter and logger providers, each over the configured exporter. Shutdown flushes
// every provider before the process exits. A span helper runs a function inside a span and records
// its error: Span and Go take the function, and Start returns the context and an end function for a
// span that does not fit one. A slog handler bridges log records to the logger provider.
//
// WithResourceAttributes can set service.version and other resource attributes on all three signals.
// Values set in code take precedence over OTEL_RESOURCE_ATTRIBUTES. Config.ServiceName takes
// precedence over every other source of service.name.
//
// Span, Go and Start copy the execution context node of the context
// (go.vipengele.org/commons/execctx) onto the span as the attributes execution_context.id,
// execution_context.chain and execution_context.entry_point, and each property under its key's
// name. Only properties whose slog kind is string, bool, int64 or float64 are carried, which includes
// int and float32; every other kind is dropped.
// The properties are read again when the span ends, so one set or changed during the span is
// carried. A value the caller gave the span, in its start options or by setting it while the span
// ran, is not overwritten by an unchanged property. Values are copied unredacted, since a property
// never holds a secret.
//
// WithSpanErrorText passes the error text of every span the tracer provider exports, child spans
// Span starts included, through a function the caller supplies: the description of an Error status
// and the exception.message of every exception event. Without it, spans are exported unchanged. The
// package holds no redaction rules of its own.
//
// RedactingSpan and RedactingTracerProvider rewrite the same error text as a span is written, for
// the spans an adapter hands to code it does not control, such as the server span of an HTTP
// handler or the client span of an HTTP client: through a function the caller supplies, and dropped,
// keeping the error's type, when the function is nil.
//
// The OTLP log exporters, otlploggrpc and otlploghttp, are pre-1.0 releases in OpenTelemetry's
// experimental-logs module set, whose API may change between minor versions; the logs API, the
// logs SDK and every other exporter used here are stable.
package telemetry
