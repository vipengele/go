package telemetry

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// maskSecret replaces every "secret" with "[REDACTED]".
func maskSecret(s string) string { return strings.ReplaceAll(s, "secret", "[REDACTED]") }

// dropAll drops every error text.
func dropAll(string) string { return "" }

// redactingTelemetry returns a Telemetry whose provider exports through a spanExporter with redact
// to an in-memory exporter, and also hands every ended span, unexported, to a recorder.
func redactingTelemetry(t *testing.T, redact func(string) string) (*Telemetry, *tracetest.InMemoryExporter, *tracetest.SpanRecorder) {
	t.Helper()

	exp := tracetest.NewInMemoryExporter()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(sdktrace.NewSimpleSpanProcessor(spanExporter{exp, &exportErrors{}, 0, redact})),
		sdktrace.WithSpanProcessor(rec),
	)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	return &Telemetry{tracerProvider: tp}, exp, rec
}

// onlyExported returns the one span exp holds.
func onlyExported(t *testing.T, exp *tracetest.InMemoryExporter) tracetest.SpanStub {
	t.Helper()

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("exported spans = %d, want 1", len(spans))
	}

	return spans[0]
}

// eventAttr returns the value of key on the first event named name, and whether it is present.
func eventAttr(events []sdktrace.Event, name string, key attribute.Key) (string, bool) {
	for _, e := range events {
		if e.Name != name {
			continue
		}

		for _, kv := range e.Attributes {
			if kv.Key == key {
				return kv.Value.String(), true
			}
		}

		return "", false
	}

	return "", false
}

func TestSpanErrorTextRedactsAChildSpan(t *testing.T) {
	t.Parallel()

	tel, exp, _ := redactingTelemetry(t, maskSecret)
	ctx, _ := parentContext(t, tel)

	_ = Span(ctx, "child", func(context.Context) error { return errors.New("token secret leaked") })

	span := onlyExported(t, exp)
	if span.Status.Code != codes.Error || span.Status.Description != "token [REDACTED] leaked" {
		t.Errorf("status = %+v, want Error %q", span.Status, "token [REDACTED] leaked")
	}

	msg, _ := eventAttr(span.Events, semconv.ExceptionEventName, semconv.ExceptionMessageKey)
	if msg != "token [REDACTED] leaked" {
		t.Errorf("exception.message = %q, want %q", msg, "token [REDACTED] leaked")
	}
}

func TestSpanErrorTextRedactsRecordErrorAndAnExceptionEvent(t *testing.T) {
	t.Parallel()

	tel, exp, _ := redactingTelemetry(t, maskSecret)

	_, span := tel.TracerProvider().Tracer("test").Start(context.Background(), "s")
	span.RecordError(errors.New("first secret"))
	span.AddEvent(semconv.ExceptionEventName, trace.WithAttributes(
		semconv.ExceptionMessageKey.String("second secret"),
		semconv.ExceptionTypeKey.String("custom"),
	))
	span.AddEvent("other", trace.WithAttributes(semconv.ExceptionMessageKey.String("third secret")))
	span.End()

	got := onlyExported(t, exp).Events
	if len(got) != 3 {
		t.Fatalf("events = %d, want 3", len(got))
	}

	for i, want := range []string{"first [REDACTED]", "second [REDACTED]", "third secret"} {
		msg, _ := eventAttr(got[i:i+1], got[i].Name, semconv.ExceptionMessageKey)
		if msg != want {
			t.Errorf("event %d %q exception.message = %q, want %q", i, got[i].Name, msg, want)
		}
	}

	if typ, _ := eventAttr(got[1:2], semconv.ExceptionEventName, semconv.ExceptionTypeKey); typ != "custom" {
		t.Errorf("exception.type = %q, want %q", typ, "custom")
	}
}

func TestSpanErrorTextRedactsOnlyAnErrorStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		code codes.Code
		want string
	}{
		{"ok keeps the description", codes.Ok, "secret"},
		{"unset keeps the description", codes.Unset, "secret"},
		{"error redacts the description", codes.Error, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			snap := tracetest.SpanStub{
				Name:   "s",
				Status: sdktrace.Status{Code: tt.code, Description: "secret"},
			}.Snapshot()
			span := redactSpans([]sdktrace.ReadOnlySpan{snap}, dropAll)[0]

			got := span.Status()
			if got.Code != tt.code || got.Description != tt.want {
				t.Errorf("status = %+v, want %v with description %q", got, tt.code, tt.want)
			}
		})
	}
}

func TestSpanErrorTextNilExportsRawText(t *testing.T) {
	t.Parallel()

	tel, exp, _ := redactingTelemetry(t, nil)
	ctx, _ := parentContext(t, tel)

	_ = Span(ctx, "child", func(context.Context) error { return errors.New("secret") })

	span := onlyExported(t, exp)
	if span.Status.Description != "secret" {
		t.Errorf("description = %q, want %q", span.Status.Description, "secret")
	}

	if msg, _ := eventAttr(span.Events, semconv.ExceptionEventName, semconv.ExceptionMessageKey); msg != "secret" {
		t.Errorf("exception.message = %q, want %q", msg, "secret")
	}
}

func TestSpanErrorTextDropsTextWhenRedactionIsEmpty(t *testing.T) {
	t.Parallel()

	tel, exp, _ := redactingTelemetry(t, dropAll)
	ctx, _ := parentContext(t, tel)

	_ = Span(ctx, "child", func(context.Context) error { return errors.New("secret") })

	span := onlyExported(t, exp)
	if span.Status.Code != codes.Error || span.Status.Description != "" {
		t.Errorf("status = %+v, want Error with no description", span.Status)
	}

	if msg, ok := eventAttr(span.Events, semconv.ExceptionEventName, semconv.ExceptionMessageKey); ok {
		t.Errorf("exception.message = %q, want it removed", msg)
	}

	if _, ok := eventAttr(span.Events, semconv.ExceptionEventName, semconv.ExceptionTypeKey); !ok {
		t.Error("exception.type removed, want it kept")
	}
}

func TestSpanErrorTextLeavesTheSnapshotOtherProcessorsSee(t *testing.T) {
	t.Parallel()

	tel, exp, rec := redactingTelemetry(t, maskSecret)
	ctx, _ := parentContext(t, tel)

	_ = Span(ctx, "child", func(context.Context) error { return errors.New("secret") })

	if got := onlyExported(t, exp).Status.Description; got != "[REDACTED]" {
		t.Fatalf("exported description = %q, want %q", got, "[REDACTED]")
	}

	raw := onlySpan(t, rec)
	if raw.Status().Description != "secret" {
		t.Errorf("recorded description = %q, want %q", raw.Status().Description, "secret")
	}

	if msg, _ := eventAttr(raw.Events(), semconv.ExceptionEventName, semconv.ExceptionMessageKey); msg != "secret" {
		t.Errorf("recorded exception.message = %q, want %q", msg, "secret")
	}
}

func TestSpanErrorTextRedactsAPanic(t *testing.T) {
	t.Parallel()

	tel, exp, _ := redactingTelemetry(t, maskSecret)
	ctx, _ := parentContext(t, tel)

	func() {
		defer func() { _ = recover() }()

		_ = Span(ctx, "panicking", func(context.Context) error { panic(errors.New("secret")) })
	}()

	span := onlyExported(t, exp)
	if span.Status.Description != "panic: [REDACTED]" {
		t.Errorf("description = %q, want %q", span.Status.Description, "panic: [REDACTED]")
	}

	if msg, _ := eventAttr(span.Events, semconv.ExceptionEventName, semconv.ExceptionMessageKey); msg != "panic: [REDACTED]" {
		t.Errorf("exception.message = %q, want %q", msg, "panic: [REDACTED]")
	}
}

func TestNewWithSpanErrorTextRedactsConcurrentSpans(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout

	var out lockedBuffer

	tel, err := New(t.Context(), cfg, WithWriter(&out), WithSpanErrorText(maskSecret))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	ctx := NewContext(t.Context(), tel)

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_ = Span(ctx, "child", func(context.Context) error { return errors.New("secret") })
		})
	}

	wg.Wait()

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown() = %v, want nil", err)
	}

	got := out.String()
	if strings.Contains(got, "secret") {
		t.Errorf("stdout output holds the raw text:\n%s", got)
	}

	if n := strings.Count(got, "[REDACTED]"); n < 40 {
		t.Errorf("stdout output holds %d redacted texts, want at least 40 (a description and a message per span)", n)
	}
}
