package telemetry

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"go.vipengele.org/commons/execctx"
)

// tracerName is the instrumentation scope of the spans Span, Go and Start start.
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
	ctx, span := startSpan(ctx, name, opts)

	defer func() {
		if r := recover(); r != nil {
			perr, ok := r.(error)
			if !ok {
				perr = fmt.Errorf("%v", r)
			}

			finishSpan(ctx, span, fmt.Errorf("panic: %w", perr), trace.WithStackTrace(true))

			panic(r)
		}

		finishSpan(ctx, span, err)
	}()

	return fn(ctx)
}

// Start starts a span named name, a child of the span ctx holds, and returns a context holding the
// new span with a function that ends it: the start/end form of Span, for a span whose extent is not
// one function call. The span comes from the same tracer provider as Span's.
//
// end(err) with a non-nil err records it on the span and sets its status to Error; end(nil) leaves
// the status unset. The span ends on the first call to end, which is safe from several goroutines;
// later calls do nothing. A span whose end is never called is never exported. Start handles no
// panic: the caller ends the span, with an error of its own, if it recovers one.
//
// While the span records, it carries the execution context ctx holds as attributes: the ID, chain
// and entry point of the commons/execctx node as execution_context.id, execution_context.chain and
// execution_context.entry_point, and each of its properties of a string, bool, int64 or float64
// value under its key's name. Properties of any other type are not carried. The properties are
// read again when the span ends, so one set while the span runs is carried.
func Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, func(error)) {
	ctx, span := startSpan(ctx, name, opts)

	var once sync.Once

	return ctx, func(err error) {
		once.Do(func() { finishSpan(ctx, span, err) })
	}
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

// startSpan starts the span of Span and Start from the tracer provider of ctx. The execution
// context attributes precede opts, so an attribute of opts with the same key wins, and reach the
// sampler and span processors at start. A no-op provider records nothing, so they are not read for
// it.
func startSpan(ctx context.Context, name string, opts []trace.SpanStartOption) (context.Context, trace.Span) {
	tp := tracerProvider(ctx)

	if _, isNoop := tp.(tracenoop.TracerProvider); !isNoop {
		if attrs := executionAttributes(ctx); len(attrs) > 0 {
			opts = append([]trace.SpanStartOption{trace.WithAttributes(attrs...)}, opts...)
		}
	}

	return tp.Tracer(tracerName).Start(ctx, name, opts...)
}

// finishSpan records err on span, when non-nil, with recordOpts and sets the status to Error, then
// ends it. A recording span carries the execution context ctx holds as it is at the end.
func finishSpan(ctx context.Context, span trace.Span, err error, recordOpts ...trace.EventOption) {
	if span.IsRecording() {
		span.SetAttributes(executionAttributes(ctx)...)
	}

	if err != nil {
		span.RecordError(err, recordOpts...)
		span.SetStatus(codes.Error, err.Error())
	}

	span.End()
}

// executionAttributes returns the attributes of the execctx node ctx holds. Group attributes are
// flattened with a dot; only the string, bool, int64 and float64 kinds are carried, since any other
// is not an unambiguous typed value. Of two attributes with one key the later wins.
func executionAttributes(ctx context.Context) []attribute.KeyValue {
	var out []attribute.KeyValue

	var add func(prefix string, a slog.Attr)

	add = func(prefix string, a slog.Attr) {
		key := prefix + a.Key

		switch a.Value.Kind() {
		case slog.KindString:
			out = append(out, attribute.String(key, a.Value.String()))
		case slog.KindBool:
			out = append(out, attribute.Bool(key, a.Value.Bool()))
		case slog.KindInt64:
			out = append(out, attribute.Int64(key, a.Value.Int64()))
		case slog.KindFloat64:
			out = append(out, attribute.Float64(key, a.Value.Float64()))
		case slog.KindGroup:
			for _, g := range a.Value.Group() {
				add(key+".", g)
			}
		default:
		}
	}

	for _, a := range execctx.Attrs(ctx) {
		add("", a)
	}

	return out
}
