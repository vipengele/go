package telemetry

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// recording returns a Telemetry whose tracer provider records every span it ends.
func recording(t *testing.T) (*Telemetry, *tracetest.SpanRecorder) {
	t.Helper()

	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	return &Telemetry{tracerProvider: tp}, rec
}

// onlySpan returns the one span rec has recorded as ended.
func onlySpan(t *testing.T, rec *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()

	ended := rec.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(ended))
	}

	return ended[0]
}

// parentContext returns a context carrying tel and a parent span tel started.
func parentContext(t *testing.T, tel *Telemetry) (context.Context, trace.Span) {
	t.Helper()

	ctx, parent := tel.TracerProvider().Tracer("test").Start(NewContext(context.Background(), tel), "parent")
	t.Cleanup(func() { parent.End() })

	return ctx, parent
}

func TestFromContext(t *testing.T) {
	t.Parallel()

	if got := FromContext(context.Background()); got != nil {
		t.Errorf("FromContext(empty) = %v, want nil", got)
	}

	tel := disabled()
	if got := FromContext(NewContext(context.Background(), tel)); got != tel {
		t.Errorf("FromContext() = %p, want %p", got, tel)
	}
}

func TestSpanIsChildOfContextSpan(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, parent := parentContext(t, tel)

	var inner trace.SpanContext

	err := Span(ctx, "child", func(ctx context.Context) error {
		inner = trace.SpanContextFromContext(ctx)

		if FromContext(ctx) != tel {
			t.Error("fn's context does not carry the Telemetry")
		}

		return nil
	})
	if err != nil {
		t.Fatalf("Span() = %v, want nil", err)
	}

	span := onlySpan(t, rec)
	if span.Name() != "child" {
		t.Errorf("name = %q, want %q", span.Name(), "child")
	}

	if span.SpanContext().TraceID() != parent.SpanContext().TraceID() {
		t.Errorf("trace ID = %s, want the parent's %s", span.SpanContext().TraceID(), parent.SpanContext().TraceID())
	}

	if span.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("parent span ID = %s, want %s", span.Parent().SpanID(), parent.SpanContext().SpanID())
	}

	if inner.SpanID() != span.SpanContext().SpanID() {
		t.Errorf("fn's span ID = %s, want the child's %s", inner.SpanID(), span.SpanContext().SpanID())
	}

	if span.Status().Code != codes.Unset {
		t.Errorf("status = %v, want Unset", span.Status().Code)
	}
}

func TestSpanRecordsError(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, _ := parentContext(t, tel)

	want := errors.New("boom")

	err := Span(ctx, "failing", func(context.Context) error { return want })
	if !errors.Is(err, want) {
		t.Fatalf("Span() = %v, want %v", err, want)
	}

	span := onlySpan(t, rec)
	if span.Status().Code != codes.Error || span.Status().Description != "boom" {
		t.Errorf("status = %+v, want Error %q", span.Status(), "boom")
	}

	if !hasException(span) {
		t.Errorf("events = %v, want an exception event", span.Events())
	}
}

func TestSpanRecordsPanicAndReraises(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, _ := parentContext(t, tel)

	type sentinel struct{ v int }

	want := sentinel{42}

	got := func() (r any) {
		defer func() { r = recover() }()

		_ = Span(ctx, "panicking", func(context.Context) error { panic(want) })

		return nil
	}()
	if got != want {
		t.Fatalf("recovered %v, want %v", got, want)
	}

	span := onlySpan(t, rec)
	if span.Status().Code != codes.Error {
		t.Errorf("status = %+v, want Error", span.Status())
	}

	if !hasException(span) {
		t.Errorf("events = %v, want an exception event", span.Events())
	}
}

func TestGoIsChildInSameTrace(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, parent := parentContext(t, tel)

	want := errors.New("from goroutine")
	if err := <-Go(ctx, "worker", func(context.Context) error { return want }); !errors.Is(err, want) {
		t.Fatalf("Go() sent %v, want %v", err, want)
	}

	span := onlySpan(t, rec)
	if span.SpanContext().TraceID() != parent.SpanContext().TraceID() {
		t.Errorf("trace ID = %s, want the parent's %s", span.SpanContext().TraceID(), parent.SpanContext().TraceID())
	}

	if span.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("parent span ID = %s, want %s", span.Parent().SpanID(), parent.SpanContext().SpanID())
	}
}

func TestGoInheritsCancellation(t *testing.T) {
	t.Parallel()

	tel, _ := recording(t)
	parentCtx, _ := parentContext(t, tel)

	ctx, cancel := context.WithCancel(parentCtx)
	started := make(chan struct{})

	done := Go(ctx, "waiting", func(ctx context.Context) error {
		close(started)
		<-ctx.Done()

		return ctx.Err()
	})

	<-started
	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Go() sent %v, want %v", err, context.Canceled)
	}
}

func TestSpanWithoutTelemetryUsesParentProvider(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, parent := tel.TracerProvider().Tracer("test").Start(context.Background(), "parent")
	defer parent.End()

	if err := Span(ctx, "child", func(context.Context) error { return nil }); err != nil {
		t.Fatalf("Span() = %v, want nil", err)
	}

	span := onlySpan(t, rec)
	if span.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("parent span ID = %s, want %s", span.Parent().SpanID(), parent.SpanContext().SpanID())
	}
}

func TestSpanWithoutTelemetryOrParentIsNoop(t *testing.T) {
	t.Parallel()

	want := errors.New("still returned")
	ran := false

	err := Span(context.Background(), "orphan", func(ctx context.Context) error {
		ran = true

		if trace.SpanFromContext(ctx).IsRecording() {
			t.Error("span is recording, want a no-op span")
		}

		return want
	})
	if !ran {
		t.Error("fn did not run")
	}

	if !errors.Is(err, want) {
		t.Errorf("Span() = %v, want %v", err, want)
	}
}

func hasException(span sdktrace.ReadOnlySpan) bool {
	for _, e := range span.Events() {
		if e.Name == "exception" {
			return true
		}
	}

	return false
}
