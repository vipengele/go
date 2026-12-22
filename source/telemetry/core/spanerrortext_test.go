package telemetry

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// recordingProvider returns a tracer provider handing every ended span to the recorder it returns.
func recordingProvider(t *testing.T) (*sdktrace.TracerProvider, *tracetest.SpanRecorder) {
	t.Helper()

	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	return tp, rec
}

func TestRedactingSpanRedactsTheErrorText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		redact  func(string) string
		wantMsg string
		present bool
	}{
		{"a redact function rewrites the text", maskSecret, "token [REDACTED]", true},
		{"a nil redact function drops the text", nil, "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tp, rec := recordingProvider(t)
			_, raw := tp.Tracer("test").Start(context.Background(), "s")
			span := RedactingSpan(raw, tt.redact)

			span.SetStatus(codes.Error, "token secret")
			span.RecordError(customError{})
			span.AddEvent(semconv.ExceptionEventName, trace.WithAttributes(
				semconv.ExceptionMessageKey.String("token secret"),
				semconv.ExceptionStacktraceKey.String("secret stack"),
			))
			span.AddEvent("other", trace.WithAttributes(semconv.ExceptionMessageKey.String("other secret")))
			span.End()

			got := onlySpan(t, rec)
			if got.Status().Code != codes.Error || got.Status().Description != tt.wantMsg {
				t.Errorf("status = %+v, want Error %q", got.Status(), tt.wantMsg)
			}

			events := got.Events()
			if len(events) != 3 {
				t.Fatalf("events = %d, want 3", len(events))
			}

			for i := range 2 {
				msg, ok := eventAttr(events[i:i+1], semconv.ExceptionEventName, semconv.ExceptionMessageKey)
				if ok != tt.present || msg != tt.wantMsg {
					t.Errorf("event %d exception.message = %q (present %v), want %q (present %v)", i, msg, ok, tt.wantMsg, tt.present)
				}
			}

			if typ, _ := eventAttr(events[:1], semconv.ExceptionEventName, semconv.ExceptionTypeKey); typ != "telemetry.customError" {
				t.Errorf("exception.type = %q, want %q", typ, "telemetry.customError")
			}

			if st, ok := eventAttr(events[1:2], semconv.ExceptionEventName, semconv.ExceptionStacktraceKey); ok {
				t.Errorf("exception.stacktrace = %q, want it dropped", st)
			}

			if msg, _ := eventAttr(events[2:], "other", semconv.ExceptionMessageKey); msg != "other secret" {
				t.Errorf("other event exception.message = %q, want %q", msg, "other secret")
			}
		})
	}
}

func TestRedactingSpanKeepsTheDescriptionOfAnotherStatus(t *testing.T) {
	t.Parallel()

	tp, rec := recordingProvider(t)
	_, raw := tp.Tracer("test").Start(context.Background(), "s")
	span := RedactingSpan(raw, nil)

	span.SetStatus(codes.Ok, "")
	span.RecordError(nil)
	span.End()

	got := onlySpan(t, rec)
	if got.Status().Code != codes.Ok {
		t.Errorf("status = %+v, want Ok", got.Status())
	}

	if n := len(got.Events()); n != 0 {
		t.Errorf("events = %d, want 0 for a nil error", n)
	}
}

func TestRedactingTracerProviderPutsTheRedactingSpanInTheContext(t *testing.T) {
	t.Parallel()

	tp, rec := recordingProvider(t)
	ctx, span := RedactingTracerProvider(tp, maskSecret).Tracer("test").Start(context.Background(), "s")

	trace.SpanFromContext(ctx).SetStatus(codes.Error, "secret")
	span.End()

	if got := onlySpan(t, rec).Status().Description; got != "[REDACTED]" {
		t.Errorf("description = %q, want %q", got, "[REDACTED]")
	}
}

// customError is an error type of its own, not a generic wrapper.
type customError struct{}

func (customError) Error() string { return "token secret" }

func TestErrTypeNamesTheFirstNonGenericErrorOfTheChain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"a generic error", errors.New("secret"), "*errors.errorString"},
		{"a wrapped custom error", fmt.Errorf("wrap: %w", customError{}), "telemetry.customError"},
		{"a joined error through its first error", errors.Join(customError{}, errors.New("x")), "telemetry.customError"},
		{"a multiply wrapped error through its first error", fmt.Errorf("%w %w", errors.New("x"), customError{}), "*fmt.wrapErrors"},
		{"a multiply wrapped error with no wrapped errors", fmt.Errorf("%w %w", nil, nil), "*fmt.wrapErrors"},
		{"a deadline", fmt.Errorf("wrap: %w", context.DeadlineExceeded), "context.DeadlineExceeded"},
		{"a cancellation", fmt.Errorf("wrap: %w", context.Canceled), "context.Canceled"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := errType(tt.err); got != tt.want {
				t.Errorf("errType() = %q, want %q", got, tt.want)
			}
		})
	}
}
