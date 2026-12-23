package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"go.vipengele.org/commons/execctx"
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

// attrMap returns the attributes of span by key.
func attrMap(span sdktrace.ReadOnlySpan) map[string]attribute.Value {
	m := make(map[string]attribute.Value)
	for _, kv := range span.Attributes() {
		m[string(kv.Key)] = kv.Value
	}

	return m
}

// startAttrs records the attributes a span carries when its start is observed.
type startAttrs struct {
	mu    sync.Mutex
	attrs map[string]attribute.Value
}

func (s *startAttrs) OnStart(_ context.Context, span sdktrace.ReadWriteSpan) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.attrs = attrMap(span)
}

func (*startAttrs) OnEnd(sdktrace.ReadOnlySpan)      {}
func (*startAttrs) Shutdown(context.Context) error   { return nil }
func (*startAttrs) ForceFlush(context.Context) error { return nil }

func TestStartCarriesExecutionContext(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	propCtx, end := Start(ctx, "op")
	if !trace.SpanFromContext(propCtx).IsRecording() {
		t.Fatal("returned context holds no recording span")
	}

	end(nil)

	got := attrMap(onlySpan(t, rec))
	if got["execution_context.id"].AsString() != execctx.ID(ctx) {
		t.Errorf("execution_context.id = %v, want %q", got["execution_context.id"], execctx.ID(ctx))
	}

	if got["execution_context.chain"].AsString() == "" || got["execution_context.entry_point"].AsString() == "" {
		t.Errorf("chain or entry_point missing: %v", got)
	}
}

func TestStartIsChildOfContextSpan(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, parent := parentContext(t, tel)

	inner, end := Start(ctx, "child")
	end(nil)

	span := onlySpan(t, rec)
	if span.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("parent span ID = %s, want %s", span.Parent().SpanID(), parent.SpanContext().SpanID())
	}

	if trace.SpanContextFromContext(inner).SpanID() != span.SpanContext().SpanID() {
		t.Error("returned context does not hold the new span")
	}
}

func TestStartCarriesProperties(t *testing.T) {
	t.Parallel()

	type named string

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	before := execctx.NewKey[string]("before")
	live := execctx.NewKey[int64]("live")
	flag := execctx.NewKey[bool]("flag")
	ratio := execctx.NewKey[float64]("ratio")
	unsigned := execctx.NewKey[uint64]("unsigned")
	typed := execctx.NewKey[named]("typed")
	before.Set(ctx, "b")
	flag.Set(ctx, true)
	ratio.Set(ctx, 1.5)
	unsigned.Set(ctx, 3)
	typed.Set(ctx, "x")

	_, end := Start(ctx, "op")

	live.Set(ctx, 7)
	end(nil)

	got := attrMap(onlySpan(t, rec))
	if got["before"].AsString() != "b" || got["live"].AsInt64() != 7 || !got["flag"].AsBool() || got["ratio"].AsFloat64() != 1.5 {
		t.Errorf("attributes = %v", got)
	}

	for _, k := range []string{"unsigned", "typed"} {
		if _, ok := got[k]; ok {
			t.Errorf("unsupported property %q is an attribute", k)
		}
	}
}

func TestStartWithoutExecutionContextAddsNothing(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)

	_, end := Start(NewContext(context.Background(), tel), "op")
	end(nil)

	if got := attrMap(onlySpan(t, rec)); len(got) != 0 {
		t.Errorf("attributes = %v, want none", got)
	}
}

func TestStartCallerAttributeWinsAtStart(t *testing.T) {
	t.Parallel()

	obs := &startAttrs{}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(obs))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	ctx, endNode := execctx.Child(NewContext(context.Background(), &Telemetry{tracerProvider: tp}))
	defer endNode()

	execctx.NewKey[string]("k").Set(ctx, "property")

	_, end := Start(ctx, "op", trace.WithAttributes(attribute.String("k", "caller")))
	defer end(nil)

	obs.mu.Lock()
	defer obs.mu.Unlock()

	if got := obs.attrs["k"].AsString(); got != "caller" {
		t.Errorf("k at start = %q, want caller", got)
	}

	if obs.attrs["execution_context.id"].AsString() == "" {
		t.Error("execution context is not visible at start")
	}
}

func TestStartCallerAttributeIsExported(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	key := execctx.NewKey[string]("k")
	key.Set(ctx, "property")

	_, end := Start(ctx, "op", trace.WithAttributes(attribute.String("k", "caller")))

	key.Set(ctx, "changed")
	end(nil)

	if got := attrMap(onlySpan(t, rec))["k"].AsString(); got != "caller" {
		t.Errorf("k = %q, want caller", got)
	}
}

func TestSpanAttributeSetOnUnchangedPropertyIsExported(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	execctx.NewKey[string]("k").Set(ctx, "property")

	err := Span(ctx, "op", func(ctx context.Context) error {
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("k", "fn"))

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := attrMap(onlySpan(t, rec))["k"].AsString(); got != "fn" {
		t.Errorf("k = %q, want fn", got)
	}
}

func TestSpanAttributeSetOnUnchangedNaNPropertyIsExported(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	ratio := execctx.NewKey[float64]("ratio")
	ratio.Set(ctx, math.NaN())

	err := Span(ctx, "op", func(ctx context.Context) error {
		trace.SpanFromContext(ctx).SetAttributes(attribute.Float64("ratio", 0.5))
		ratio.Set(ctx, math.Float64frombits(0xFFF8000000000000))

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := attrMap(onlySpan(t, rec))["ratio"].AsFloat64(); got != 0.5 {
		t.Errorf("ratio = %v, want 0.5", got)
	}
}

func TestSameValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		a, b attribute.Value
		want bool
	}{
		{"equal strings", attribute.StringValue("x"), attribute.StringValue("x"), true},
		{"differing types", attribute.StringValue("1"), attribute.Int64Value(1), false},
		{"NaNs of different payloads", attribute.Float64Value(math.NaN()), attribute.Float64Value(math.Float64frombits(0xFFF8000000000000)), true},
		{"NaN and number", attribute.Float64Value(math.NaN()), attribute.Float64Value(1.0), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := sameValue(tt.a, tt.b); got != tt.want {
				t.Errorf("sameValue = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStartLaterAttributeOfSharedNameWins(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	execctx.NewKey[string]("shared").Set(ctx, "s")
	execctx.NewKey[int64]("shared").Set(ctx, 4)

	_, end := Start(ctx, "op")
	end(nil)

	if got := attrMap(onlySpan(t, rec))["shared"]; got.Type() != attribute.STRING || got.AsString() != "s" {
		t.Errorf("shared = %v, want the string, which sorts after the int64", got)
	}
}

func TestStartEndActsOnce(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)

	_, end := Start(NewContext(context.Background(), tel), "op")

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			end(errors.New("boom"))
		}()
	}

	wg.Wait()
	end(nil)

	span := onlySpan(t, rec)
	if span.Status().Code != codes.Error || span.Status().Description != "boom" {
		t.Errorf("status = %v", span.Status())
	}

	events := 0

	for _, e := range span.Events() {
		if e.Name == "exception" {
			events++
		}
	}

	if events != 1 {
		t.Errorf("exception events = %d, want 1", events)
	}
}

func TestStartEndStatus(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)

	_, end := Start(NewContext(context.Background(), tel), "ok")
	end(nil)

	if span := onlySpan(t, rec); span.Status().Code != codes.Unset || hasException(span) {
		t.Errorf("end(nil): status = %v, exception = %v", span.Status(), hasException(span))
	}
}

func TestStartMatchesSpanAttributes(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	execctx.NewKey[string]("p").Set(ctx, "v")

	_, end := Start(ctx, "start")
	end(nil)

	if err := Span(ctx, "span", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}

	ended := rec.Ended()
	if len(ended) != 2 {
		t.Fatalf("ended spans = %d, want 2", len(ended))
	}

	a, b := attrMap(ended[0]), attrMap(ended[1])
	if len(a) != len(b) || len(a) == 0 {
		t.Fatalf("attributes differ: %v vs %v", a, b)
	}

	for k, v := range a {
		if b[k] != v {
			t.Errorf("attribute %q = %v vs %v", k, v, b[k])
		}
	}
}

func TestGoSpanCarriesExecutionContext(t *testing.T) {
	t.Parallel()

	tel, rec := recording(t)
	ctx, endNode := execctx.Child(NewContext(context.Background(), tel))
	defer endNode()

	if err := <-Go(ctx, "go", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}

	if got := attrMap(onlySpan(t, rec)); got["execution_context.id"].AsString() != execctx.ID(ctx) {
		t.Errorf("attributes = %v", got)
	}
}

func TestStartWithDisabledTelemetryIsNoop(t *testing.T) {
	t.Parallel()

	ctx, endNode := execctx.Child(NewContext(context.Background(), disabled()))
	defer endNode()

	got, end := Start(ctx, "op")
	if trace.SpanFromContext(got).IsRecording() {
		t.Error("span is recording, want a no-op span")
	}

	end(errors.New("boom"))
	end(nil)
}

func TestStartUnsampledSpanIsNotRecorded(t *testing.T) {
	t.Parallel()

	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()), sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	ctx, endNode := execctx.Child(NewContext(context.Background(), &Telemetry{tracerProvider: tp}))
	defer endNode()

	execctx.NewKey[string]("k").Set(ctx, slog.LevelInfo.String())

	got, end := Start(ctx, "op")
	if trace.SpanFromContext(got).IsRecording() {
		t.Error("unsampled span is recording")
	}

	end(errors.New("boom"))

	if n := len(rec.Ended()); n != 0 {
		t.Errorf("ended spans = %d, want 0", n)
	}
}
