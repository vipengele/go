package telemetry

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// RedactingTracerProvider returns tp with the spans of its tracers redacting their error text, as
// RedactingSpan describes. A tracer's Start returns the redacting span and puts it in the returned
// context, so code that finds the span there, such as an instrumented handler or an inner HTTP
// client filter, has its error text redacted too.
//
// It rewrites the text as the span is written, before any span processor sees it, and only on the
// spans of tp's tracers; WithSpanErrorText rewrites the text of every span at export.
func RedactingTracerProvider(tp trace.TracerProvider, redact func(string) string) trace.TracerProvider {
	return redactingTracerProvider{TracerProvider: tp, redact: redact}
}

// RedactingSpan returns span with its error text going through redact: the description of an Error
// status and the exception.message of an error RecordError records or of an event named exception.
// A nil redact drops the text: the description is empty and exception.message is removed. A
// recorded error is an exception event carrying exception.type, which names the error's type and
// never its text, so the type is kept either way; RecordError never writes exception.stacktrace,
// and one an exception event carries is dropped. Other events and attributes keep their text as
// written.
//
// redact is called from the goroutines that write to the span, so it must be safe for concurrent
// use.
func RedactingSpan(span trace.Span, redact func(string) string) trace.Span {
	return redactingSpan{Span: span, redact: redact}
}

// redactingTracerProvider hands out tracers whose spans redact error text with redact.
type redactingTracerProvider struct {
	trace.TracerProvider

	redact func(string) string
}

// Tracer returns the named tracer of the provider, its spans redacting error text.
func (p redactingTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return redactingTracer{Tracer: p.TracerProvider.Tracer(name, opts...), redact: p.redact}
}

// redactingTracer starts spans that redact error text with redact.
type redactingTracer struct {
	trace.Tracer

	redact func(string) string
}

// Start starts a span and returns it as a redactingSpan, in the returned context too.
func (t redactingTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := t.Tracer.Start(ctx, name, opts...)
	redacting := redactingSpan{Span: span, redact: t.redact}

	return trace.ContextWithSpan(ctx, redacting), redacting
}

// redactingSpan is a span whose Error status description and exception.message go through redact,
// and are dropped when it is nil.
type redactingSpan struct {
	trace.Span

	redact func(string) string
}

// SetStatus sets the status, with an Error description redacted.
func (s redactingSpan) SetStatus(code codes.Code, description string) {
	if code == codes.Error {
		description = s.text(description)
	}
	s.Span.SetStatus(code, description)
}

// RecordError records err as an exception event carrying errType(err) and its redacted text.
func (s redactingSpan) RecordError(err error, opts ...trace.EventOption) {
	if err == nil {
		return
	}
	attrs := []attribute.KeyValue{semconv.ExceptionTypeKey.String(errType(err))}
	if s.redact != nil {
		attrs = append(attrs, semconv.ExceptionMessageKey.String(s.redact(err.Error())))
	}
	s.Span.AddEvent(semconv.ExceptionEventName, s.eventOptions(opts, attrs)...)
}

// AddEvent adds the event, with the exception.message of an exception event redacted.
func (s redactingSpan) AddEvent(name string, opts ...trace.EventOption) {
	if name != semconv.ExceptionEventName {
		s.Span.AddEvent(name, opts...)
		return
	}
	s.Span.AddEvent(name, s.eventOptions(opts, nil)...)
}

// eventOptions returns opts as one timestamp and the attributes of opts followed by extra, with
// every exception.message redacted and the exception.stacktrace AddEvent never writes dropped.
func (s redactingSpan) eventOptions(opts []trace.EventOption, extra []attribute.KeyValue) []trace.EventOption {
	cfg := trace.NewEventConfig(opts...)
	attrs := make([]attribute.KeyValue, 0, len(cfg.Attributes())+len(extra))
	for _, kv := range append(cfg.Attributes(), extra...) {
		switch kv.Key {
		case semconv.ExceptionStacktraceKey:
		case semconv.ExceptionMessageKey:
			if s.redact != nil {
				attrs = append(attrs, semconv.ExceptionMessageKey.String(s.redact(kv.Value.String())))
			}
		default:
			attrs = append(attrs, kv)
		}
	}
	return []trace.EventOption{trace.WithTimestamp(cfg.Timestamp()), trace.WithAttributes(attrs...)}
}

// text returns str redacted by the span's redact, or "" when it has none.
func (s redactingSpan) text(str string) string {
	if s.redact == nil {
		return ""
	}
	return s.redact(str)
}

// errType names err without its text: context.DeadlineExceeded or context.Canceled when err wraps
// one, else the type of the first error in the chain that is not a generic wrapper (errors.New,
// fmt.Errorf and errors.Join results), following a joined or multiply wrapped error through its
// first error only. A chain of generic errors only is named by the type of err itself.
func errType(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "context.DeadlineExceeded"
	}
	if errors.Is(err, context.Canceled) {
		return "context.Canceled"
	}
	for e := err; e != nil; {
		switch name := fmt.Sprintf("%T", e); name {
		case "*errors.errorString", "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError":
		default:
			return name
		}
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			e = u.Unwrap()
		case interface{ Unwrap() []error }:
			e = nil
			if errs := u.Unwrap(); len(errs) > 0 {
				e = errs[0]
			}
		default:
			e = nil
		}
	}
	return fmt.Sprintf("%T", err)
}
