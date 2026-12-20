package telemetry

import (
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// redactedSpan is a span as the exporter sees it once its error text has gone through redact: the
// description of an Error status and the exception.message attribute of every exception event. It
// never writes to the span it wraps, a snapshot the SDK hands to every span processor.
type redactedSpan struct {
	sdktrace.ReadOnlySpan

	redact func(string) string
}

// redactSpans returns spans with each one's error text going through redact.
func redactSpans(spans []sdktrace.ReadOnlySpan, redact func(string) string) []sdktrace.ReadOnlySpan {
	out := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		out[i] = redactedSpan{ReadOnlySpan: s, redact: redact}
	}

	return out
}

// Status returns the span's status with the description of an Error status redacted. The SDK keeps
// a description only on an Error status, so other codes are returned as they are.
func (s redactedSpan) Status() sdktrace.Status {
	st := s.ReadOnlySpan.Status()
	if st.Code == codes.Error {
		st.Description = s.redact(st.Description)
	}

	return st
}

// Events returns copies of the span's events in which the exception.message of each exception event
// is redacted, and removed when redaction leaves it empty. Every other event and attribute,
// exception.type and exception.stacktrace included, is copied unchanged.
func (s redactedSpan) Events() []sdktrace.Event {
	events := s.ReadOnlySpan.Events()
	if len(events) == 0 {
		return events
	}

	out := make([]sdktrace.Event, len(events))
	for i, e := range events {
		out[i] = e
		if e.Name != semconv.ExceptionEventName {
			continue
		}

		attrs := make([]attribute.KeyValue, 0, len(e.Attributes))
		for _, kv := range e.Attributes {
			if kv.Key == semconv.ExceptionMessageKey {
				msg := s.redact(kv.Value.String())
				if msg == "" {
					continue
				}

				kv = semconv.ExceptionMessageKey.String(msg)
			}

			attrs = append(attrs, kv)
		}

		out[i].Attributes = attrs
	}

	return out
}
