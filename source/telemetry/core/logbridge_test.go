package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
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

type panickingLogError struct{}

func (*panickingLogError) Error() string { panic("cannot render") }

type formattedLogError struct{}

func (formattedLogError) Error() string { return "message" }

func (formattedLogError) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("formatted")) }

func TestLogHandlerErrorAttributes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"typed nil", (*panickingLogError)(nil), "<nil>"},
		{"panic", &panickingLogError{}, "!PANIC: cannot render"},
		{"formatter", formattedLogError{}, "message"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tel, exp := recordingLogs(t)
			logger := slog.New(NewLogHandler(tel)).With("bound", tc.err)
			logger.Error("msg", "record", tc.err)

			if len(exp.records) != 1 {
				t.Fatalf("records = %d, want 1", len(exp.records))
			}

			attrs := attrsOf(exp.records[0])
			for _, key := range []string{"bound", "record"} {
				if got := attrs[key].AsString(); got != tc.want {
					t.Errorf("%s = %q, want %q", key, got, tc.want)
				}
			}
		})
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

func TestLogHandlerOmitsAGroupWhoseAttributesAllDrop(t *testing.T) {
	t.Parallel()

	empty := slog.Group("none", slog.Attr{})
	want := map[string]any{"a": attribute.Int64Value(1)}

	for name, logger := range map[string]func(*slog.Logger) *slog.Logger{
		"record": func(l *slog.Logger) *slog.Logger { return l },
		"bound":  func(l *slog.Logger) *slog.Logger { return l.With(empty) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tel, exp := recordingLogs(t)
			l := logger(slog.New(NewLogHandler(tel)).With("a", 1).WithGroup("g"))

			if name == "record" {
				l.Info("msg", empty)
			} else {
				l.Info("msg")
			}

			if got := attrTree(exp.records[0]); !reflect.DeepEqual(got, want) {
				t.Errorf("attributes = %v, want %v", got, want)
			}
		})
	}
}

func TestMergeKeysReturnsTheSliceItselfWhenNoKeyRepeats(t *testing.T) {
	t.Parallel()

	for _, n := range []int{smallKeySet, smallKeySet + 1} {
		kvs := make([]attribute.KeyValue, n)
		for i := range kvs {
			kvs[i] = attribute.Int("k"+strconv.Itoa(i), i)
		}

		if got := mergeKeys(kvs); &got[0] != &kvs[0] {
			t.Errorf("mergeKeys(%d distinct keys) is a copy, want the slice itself", n)
		}

		repeated := append(slices.Clone(kvs), attribute.Int("k0", -1))
		if got := mergeKeys(repeated); len(got) != n || got[0] != attribute.Int("k0", -1) {
			t.Errorf("mergeKeys(%d keys, k0 repeated last) = %v, want %d keys with k0 = -1", n+1, got, n)
		}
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

// attrTree renders the attributes of r as nested maps.
func attrTree(r sdklog.Record) map[string]any {
	var kvs []attribute.KeyValue

	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		kvs = append(kvs, kv)

		return true
	})

	return tree(kvs)
}

func TestLogHandlerJoinsAttributesSharingAKey(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		log  func(*slog.Logger)
		want map[string]any
	}{
		{
			name: "scalar and group",
			log: func(l *slog.Logger) {
				l.With("request", "incoming").WithGroup("request").Info("msg", "id", 7)
			},
			want: map[string]any{
				"request": map[string]any{
					"_value": attribute.StringValue("incoming"),
					"id":     attribute.Int64Value(7),
				},
			},
		},
		{
			name: "scalar and group with no record attributes",
			log: func(l *slog.Logger) {
				l.With("request", "incoming").WithGroup("request").With("id", 7).Info("msg")
			},
			want: map[string]any{
				"request": map[string]any{
					"_value": attribute.StringValue("incoming"),
					"id":     attribute.Int64Value(7),
				},
			},
		},
		{
			name: "bound group and record group",
			log: func(l *slog.Logger) {
				l.With(slog.Group("request", slog.String("id", "a1"))).
					Info("msg", slog.Group("request", slog.String("method", "GET")))
			},
			want: map[string]any{
				"request": map[string]any{
					"id":     attribute.StringValue("a1"),
					"method": attribute.StringValue("GET"),
				},
			},
		},
		{
			name: "two record groups, nested",
			log: func(l *slog.Logger) {
				l.Info("msg",
					slog.Group("request", slog.String("id", "a1"), slog.Group("h", slog.String("x", "1"))),
					slog.Group("request", slog.String("method", "GET"), slog.Group("h", slog.String("y", "2"))),
				)
			},
			want: map[string]any{
				"request": map[string]any{
					"id":     attribute.StringValue("a1"),
					"method": attribute.StringValue("GET"),
					"h": map[string]any{
						"x": attribute.StringValue("1"),
						"y": attribute.StringValue("2"),
					},
				},
			},
		},
		{
			name: "leaf clash keeps the later",
			log: func(l *slog.Logger) {
				l.With("k", 1, slog.Group("g", slog.Int("x", 1))).
					Info("msg", "k", 2, slog.Group("g", slog.Int("x", 2)))
			},
			want: map[string]any{
				"k": attribute.Int64Value(2),
				"g": map[string]any{"x": attribute.Int64Value(2)},
			},
		},
		{
			name: "group inside a group",
			log: func(l *slog.Logger) {
				l.WithGroup("outer").With(slog.Group("request", slog.String("id", "a1"))).
					Info("msg", slog.Group("request", slog.String("method", "GET")))
			},
			want: map[string]any{
				"outer": map[string]any{
					"request": map[string]any{
						"id":     attribute.StringValue("a1"),
						"method": attribute.StringValue("GET"),
					},
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tel, exp := recordingLogs(t)
			tt.log(slog.New(NewLogHandler(tel)))

			if got := attrTree(exp.records[0]); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("attributes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLogHandlerJoinsAttributesAboveTheSmallSliceLimit(t *testing.T) {
	t.Parallel()

	bound := make([]any, 0, 50)
	want := map[string]any{}

	for i := range 48 {
		k := "k" + strconv.Itoa(i)
		bound = append(bound, slog.Int(k, i))
		want[k] = attribute.Int64Value(int64(i))
	}

	bound = append(bound, slog.Group("g", slog.Int("a", 1)), slog.Group("h", slog.Int("x", 1)))

	tel, exp := recordingLogs(t)
	slog.New(NewLogHandler(tel)).With(bound...).Info("msg",
		"k0", 100,
		slog.Group("g", slog.Int("b", 2)),
		"r", "x",
	)

	want["k0"] = attribute.Int64Value(100)
	want["g"] = map[string]any{"a": attribute.Int64Value(1), "b": attribute.Int64Value(2)}
	want["h"] = map[string]any{"x": attribute.Int64Value(1)}
	want["r"] = attribute.StringValue("x")

	if got := attrTree(exp.records[0]); !reflect.DeepEqual(got, want) {
		t.Errorf("attributes = %v, want %v", got, want)
	}
}

func BenchmarkLogHandlerHandle(b *testing.B) {
	bound := make([]any, 0, 50)
	for i := range 50 {
		bound = append(bound, slog.Int("k"+strconv.Itoa(i), i))
	}

	h := NewLogHandler(&Telemetry{loggerProvider: lognoop.NewLoggerProvider()}).
		WithAttrs(slogAttrs(bound))
	r := slog.NewRecord(time.Now(), slog.LevelInfo, "msg", 3)
	r.AddAttrs(slog.Int("a", 1), slog.Int("k5", 2), slog.String("c", "x"))

	ctx := context.Background()

	b.ReportAllocs()

	for b.Loop() {
		_ = h.Handle(ctx, r)
	}
}

func slogAttrs(args []any) []slog.Attr {
	attrs := make([]slog.Attr, 0, len(args))
	for _, a := range args {
		attrs = append(attrs, a.(slog.Attr))
	}

	return attrs
}

func TestLogHandlerWithoutRecordAttributesDoesNotAllocate(t *testing.T) {
	h := NewLogHandler(&Telemetry{loggerProvider: lognoop.NewLoggerProvider()}).
		WithAttrs([]slog.Attr{slog.Int("a", 1)}).WithGroup("g").WithAttrs([]slog.Attr{slog.Bool("b", true)})
	r := slog.NewRecord(time.Now(), slog.LevelInfo, "msg", 0)
	ctx := context.Background()

	allocs := testing.AllocsPerRun(100, func() {
		_ = h.Handle(ctx, r)
	})
	if allocs != 0 {
		t.Errorf("Handle() allocates %v times per record, want 0", allocs)
	}
}

// nestedLeaf logs "k" inside depth named groups and reports whether the exported record holds it.
func nestedLeaf(t *testing.T, depth int) bool {
	t.Helper()

	tel, exp := recordingLogs(t)

	logger := slog.New(NewLogHandler(tel))
	for range depth {
		logger = logger.WithGroup("g")
	}

	logger.Info("msg", "k", "v")

	var kvs []attribute.KeyValue

	exp.records[0].WalkAttributes(func(kv attribute.KeyValue) bool {
		kvs = append(kvs, kv)

		return true
	})

	for range depth {
		if len(kvs) != 1 || kvs[0].Value.Type() != attribute.MAP {
			return false
		}

		kvs = kvs[0].Value.AsMap()
	}

	return len(kvs) == 1 && kvs[0].Key == "k" && kvs[0].Value.AsString() == "v"
}

func TestLogHandlerNestsUpToTheSDKDepthLimit(t *testing.T) {
	t.Parallel()

	if !nestedLeaf(t, 64) {
		t.Error("64 nested groups lost their attribute, want it kept")
	}

	if nestedLeaf(t, 65) {
		t.Error("65 nested groups kept their attribute, want the SDK depth limit to empty the deepest map")
	}
}
