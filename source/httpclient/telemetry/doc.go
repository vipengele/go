// Package telemetry adapts a vipengele HTTP client to telemetry.
//
// It is the nested project go.vipengele.org/httpclient/telemetry: it adapts go.vipengele.org/httpclient
// to go.vipengele.org/telemetry/core through otelhttp, so httpclient itself stays free of the
// OpenTelemetry SDK.
package telemetry
