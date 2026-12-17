package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

// memoryLogExporter keeps the records it exports.
type memoryLogExporter struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (e *memoryLogExporter) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	for _, r := range records {
		e.records = append(e.records, r.Clone())
	}

	return nil
}

func (*memoryLogExporter) Shutdown(context.Context) error   { return nil }
func (*memoryLogExporter) ForceFlush(context.Context) error { return nil }

// recordingLogs returns a Telemetry whose logger provider exports every record to the exporter.
func recordingLogs(t *testing.T) (*Telemetry, *memoryLogExporter) {
	t.Helper()

	exp := &memoryLogExporter{}
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(exp)))
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })

	return &Telemetry{loggerProvider: lp}, exp
}

func attrsOf(r sdklog.Record) map[string]attribute.Value {
	m := map[string]attribute.Value{}

	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		m[string(kv.Key)] = kv.Value

		return true
	})

	return m
}

func TestLogHandlerCorrelatesWithSpan(t *testing.T) {
	t.Parallel()

	logs, exp := recordingLogs(t)
	spans, rec := recording(t)
	spans.loggerProvider = logs.loggerProvider
	logger := slog.New(NewLogHandler(spans))

	ctx := NewContext(context.Background(), spans)

	err := Span(ctx, "op", func(ctx context.Context) error {
		logger.InfoContext(ctx, "inside", "k", "v")

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	logger.WarnContext(context.Background(), "outside")

	span := onlySpan(t, rec)

	if len(exp.records) != 2 {
		t.Fatalf("records = %d, want 2", len(exp.records))
	}

	in, out := exp.records[0], exp.records[1]
	if in.TraceID() != span.SpanContext().TraceID() || in.SpanID() != span.SpanContext().SpanID() {
		t.Errorf("IDs = %s/%s, want %s/%s", in.TraceID(), in.SpanID(),
			span.SpanContext().TraceID(), span.SpanContext().SpanID())
	}

	if in.Severity() != log.SeverityInfo || in.Body().AsString() != "inside" {
		t.Errorf("severity, body = %v, %q", in.Severity(), in.Body().AsString())
	}

	if got := attrsOf(in)["k"]; got.AsString() != "v" {
		t.Errorf("k = %v, want v", got)
	}

	if out.TraceID().IsValid() || out.SpanID().IsValid() {
		t.Errorf("IDs outside a span = %s/%s, want zero", out.TraceID(), out.SpanID())
	}

	if out.Severity() != log.SeverityWarn {
		t.Errorf("severity = %v, want warn", out.Severity())
	}
}

// tree renders attributes as nested maps, so a map attribute compares by its entries.
func tree(kvs []attribute.KeyValue) map[string]any {
	m := map[string]any{}

	for _, kv := range kvs {
		if kv.Value.Type() == attribute.MAP {
			m[string(kv.Key)] = tree(kv.Value.AsMap())

			continue
		}

		m[string(kv.Key)] = kv.Value
	}

	return m
}

func TestLogHandlerAttributesAndGroups(t *testing.T) {
	t.Parallel()

	tel, exp := recordingLogs(t)
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	logger := slog.New(NewLogHandler(tel)).With("a", 1).WithGroup("g").With("b", true).WithGroup("h")
	logger.Error("msg",
		"c", 2.5,
		"d", time.Second,
		"e", errors.New("boom"),
		"t", when,
		slog.Group("n", slog.String("x", "y"), slog.Group("", slog.Int("z", 3)), slog.Group("empty")),
	)

	if len(exp.records) != 1 {
		t.Fatalf("records = %d, want 1", len(exp.records))
	}

	r := exp.records[0]
	if r.Severity() != log.SeverityError {
		t.Errorf("severity = %v, want error", r.Severity())
	}

	want := map[string]any{
		"a": attribute.Int64Value(1),
		"g": map[string]any{
			"b": attribute.BoolValue(true),
			"h": map[string]any{
				"c": attribute.Float64Value(2.5),
				"d": attribute.Int64Value(int64(time.Second)),
				"e": attribute.StringValue("boom"),
				"t": attribute.StringValue("2026-01-02T03:04:05Z"),
				"n": map[string]any{
					"x": attribute.StringValue("y"),
					"z": attribute.Int64Value(3),
				},
			},
		},
	}

	var kvs []attribute.KeyValue

	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		kvs = append(kvs, kv)

		return true
	})

	if got := tree(kvs); !reflect.DeepEqual(got, want) {
		t.Errorf("attributes = %v, want %v", got, want)
	}
}

func TestLogHandlerKeepsLiteralDottedKeyApartFromGroup(t *testing.T) {
	t.Parallel()

	tel, exp := recordingLogs(t)

	slog.New(NewLogHandler(tel)).Info("msg", "request.id", "literal", slog.Group("request", slog.String("id", "grouped")))

	var kvs []attribute.KeyValue

	exp.records[0].WalkAttributes(func(kv attribute.KeyValue) bool {
		kvs = append(kvs, kv)

		return true
	})

	want := map[string]any{
		"request.id": attribute.StringValue("literal"),
		"request":    map[string]any{"id": attribute.StringValue("grouped")},
	}

	if got := tree(kvs); !reflect.DeepEqual(got, want) {
		t.Errorf("attributes = %v, want %v", got, want)
	}
}

func TestLogHandlerOmitsEmptyGroups(t *testing.T) {
	t.Parallel()

	tel, exp := recordingLogs(t)

	slog.New(NewLogHandler(tel)).WithGroup("outer").WithGroup("inner").Info("msg", slog.Group("none"))

	if n := len(attrsOf(exp.records[0])); n != 0 {
		t.Errorf("attributes = %d, want 0", n)
	}
}

func TestLogHandlerDisabled(t *testing.T) {
	t.Parallel()

	for _, tel := range []*Telemetry{disabled(), nil} {
		h := NewLogHandler(tel)
		if h.Enabled(context.Background(), slog.LevelError) {
			t.Error("Enabled() = true, want false")
		}

		slog.New(h).With("a", 1).WithGroup("g").Error("msg", "k", "v")
	}
}

func TestLogHandlerExportsTimeAndLevel(t *testing.T) {
	t.Parallel()

	when := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)

	tests := []struct {
		level slog.Level
		want  log.Severity
	}{
		{slog.LevelDebug - 1, log.SeverityTrace},
		{slog.LevelDebug, log.SeverityDebug},
		{slog.LevelInfo - 1, log.SeverityDebug},
		{slog.LevelInfo, log.SeverityInfo},
		{slog.LevelWarn - 1, log.SeverityInfo},
		{slog.LevelWarn, log.SeverityWarn},
		{slog.LevelError - 1, log.SeverityWarn},
		{slog.LevelError, log.SeverityError},
		{slog.LevelError + 4, log.SeverityError},
	}
	for _, tt := range tests {
		tel, exp := recordingLogs(t)

		if err := NewLogHandler(tel).Handle(context.Background(), slog.NewRecord(when, tt.level, "m", 0)); err != nil {
			t.Fatalf("Handle() = %v", err)
		}

		r := exp.records[0]
		if r.Severity() != tt.want || r.SeverityText() != tt.level.String() || !r.Timestamp().Equal(when) {
			t.Errorf("level %v: severity %v %q, timestamp %v; want %v %q, %v",
				tt.level, r.Severity(), r.SeverityText(), r.Timestamp(), tt.want, tt.level.String(), when)
		}
	}
}
