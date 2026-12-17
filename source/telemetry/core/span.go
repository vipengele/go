package telemetry

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// tracerName is the instrumentation scope of the spans Span and Go start.
const tracerName = "go.vipengele.org/telemetry/core"

// contextKey is the key of the Telemetry in a context.
type contextKey struct{}

// NewContext returns a copy of ctx carrying t, which Span, Go and FromContext read.
func NewContext(ctx context.Context, t *Telemetry) context.Context {
	return context.WithValue(ctx, contextKey{}, t)
}

// FromContext returns the Telemetry ctx carries, or nil when it carries none.
func FromContext(ctx context.Context) *Telemetry {
	t, _ := ctx.Value(contextKey{}).(*Telemetry)

	return t
}

// Span runs fn in a new span named name, a child of the span ctx holds, and passes fn the context
// holding the new span. The span comes from the tracer provider of the Telemetry in ctx; without
// one, from the provider of the span ctx holds, which is a no-op provider when ctx holds no span.
//
// An error fn returns is recorded on the span, sets its status to Error and is returned unchanged.
// A nil error leaves the status unset. A panic in fn is recorded on the span as an error, sets its
// status to Error, and is re-raised with the same value once the span has ended. The span always
// ends before Span returns or re-panics.
func Span(ctx context.Context, name string, fn func(context.Context) error, opts ...trace.SpanStartOption) (err error) {
	ctx, span := tracerProvider(ctx).Tracer(tracerName).Start(ctx, name, opts...)

	defer func() {
		if r := recover(); r != nil {
			perr, ok := r.(error)
			if !ok {
				perr = fmt.Errorf("%v", r)
			}

			perr = fmt.Errorf("panic: %w", perr)
			span.RecordError(perr, trace.WithStackTrace(true))
			span.SetStatus(codes.Error, perr.Error())
			span.End()

			panic(r)
		}

		span.End()
	}()

	err = fn(ctx)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}

	return err
}

// Go runs fn in a new goroutine, inside a span named name that Span starts there as a child of the
// span ctx holds, so it shares the caller's trace ID. fn's context derives from ctx: it carries the
// caller's Telemetry and is cancelled when ctx is.
//
// The returned channel, buffered, receives fn's error once the span has ended, nil included, and
// is never closed. A panic in fn is recorded on the span and re-raised in the goroutine once the
// span has ended, which crashes the process like any unrecovered goroutine panic; the channel
// then receives nothing.
func Go(ctx context.Context, name string, fn func(context.Context) error) <-chan error {
	done := make(chan error, 1)

	go func() {
		done <- Span(ctx, name, fn)
	}()

	return done
}

// tracerProvider returns the tracer provider of the Telemetry in ctx, or else the provider of the
// span ctx holds; trace.SpanFromContext returns a no-op span, whose provider is a no-op one, when
// ctx holds no span.
func tracerProvider(ctx context.Context) trace.TracerProvider {
	if t := FromContext(ctx); t != nil {
		return t.TracerProvider()
	}

	return trace.SpanFromContext(ctx).TracerProvider()
}
