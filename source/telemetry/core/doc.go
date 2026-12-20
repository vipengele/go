// Package telemetry wires OpenTelemetry for a vipengele service.
//
// A Config is a plain value naming the service and the exporter. New builds a Telemetry from it:
// the tracer, meter and logger providers, each over the configured exporter. Shutdown flushes
// every provider before the process exits. A span helper runs a function inside a span and records
// its error, and a slog handler bridges log records to the logger provider.
//
// WithSpanErrorText passes the error text of every span the tracer provider exports, child spans
// Span starts included, through a function the caller supplies: the description of an Error status
// and the exception.message of every exception event. Without it, spans are exported unchanged. The
// package holds no redaction rules of its own.
//
// The OTLP log exporters, otlploggrpc and otlploghttp, are pre-1.0 releases in OpenTelemetry's
// experimental-logs module set, whose API may change between minor versions; the logs API, the
// logs SDK and every other exporter used here are stable.
package telemetry
