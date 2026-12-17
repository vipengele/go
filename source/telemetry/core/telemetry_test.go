package telemetry

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// lockedBuffer is a bytes.Buffer the exporters of three signals can write to at once.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// emit records a span, a counter increment and a log record through t.
func emit(ctx context.Context, t *Telemetry) {
	_, span := t.TracerProvider().Tracer("test").Start(ctx, "test-span")
	span.End()

	counter, _ := t.MeterProvider().Meter("test").Int64Counter("test.counter")
	counter.Add(ctx, 1)

	var rec log.Record
	rec.SetBody(attribute.StringValue("test-log-body"))
	t.LoggerProvider().Logger("test").Emit(ctx, rec)
}

func assertNoop(t *testing.T, tel *Telemetry) {
	t.Helper()

	if _, ok := tel.TracerProvider().(tracenoop.TracerProvider); !ok {
		t.Errorf("TracerProvider() = %T, want a no-op provider", tel.TracerProvider())
	}

	if _, ok := tel.MeterProvider().(metricnoop.MeterProvider); !ok {
		t.Errorf("MeterProvider() = %T, want a no-op provider", tel.MeterProvider())
	}

	if _, ok := tel.LoggerProvider().(lognoop.LoggerProvider); !ok {
		t.Errorf("LoggerProvider() = %T, want a no-op provider", tel.LoggerProvider())
	}
}

// TestNewDisabledBuildsNoSDK counts goroutines, so it does not run in parallel. Parallel tests start
// only once every sequential one has finished.
func TestNewDisabledBuildsNoSDK(t *testing.T) {
	invalid := DefaultConfig()
	invalid.Exporter = "jaeger"

	for name, cfg := range map[string]Config{"zero": {}, "default": DefaultConfig(), "invalid": invalid} {
		before := runtime.NumGoroutine()

		tel, err := New(t.Context(), cfg)
		if err != nil {
			t.Fatalf("New(%s) = %v, want nil", name, err)
		}

		if after := runtime.NumGoroutine(); after > before {
			t.Errorf("New(%s) started %d goroutines, want none", name, after-before)
		}

		if tel.Enabled() {
			t.Errorf("New(%s).Enabled() = true, want false", name)
		}

		assertNoop(t, tel)

		if err := tel.Shutdown(t.Context()); err != nil {
			t.Errorf("Shutdown() = %v, want nil", err)
		}
	}
}

func TestNilTelemetry(t *testing.T) {
	t.Parallel()

	var tel *Telemetry
	if tel.Enabled() {
		t.Error("nil Enabled() = true")
	}

	assertNoop(t, tel)

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Errorf("nil Shutdown() = %v, want nil", err)
	}
}

func TestNewValidatesAnEnabledConfig(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.Enabled = true

	if _, err := New(t.Context(), cfg); err == nil {
		t.Error("New(enabled, no service_name) = nil, want an error")
	}
}

func TestNewStdoutExportsEverySignal(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout

	var out lockedBuffer

	tel, err := New(t.Context(), cfg, WithWriter(&out))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	if !tel.Enabled() {
		t.Error("Enabled() = false, want true")
	}

	emit(t.Context(), tel)

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown() = %v, want nil", err)
	}

	got := out.String()
	for _, want := range []string{"test-span", "test.counter", "test-log-body", cfg.ServiceName} {
		if !strings.Contains(got, want) {
			t.Errorf("stdout output lacks %q:\n%s", want, got)
		}
	}
}

func TestNewSignalOffIsNoop(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout
	cfg.Traces, cfg.Metrics, cfg.Logs = false, false, false

	tel, err := New(t.Context(), cfg, WithWriter(&lockedBuffer{}))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	assertNoop(t, tel)

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown() = %v, want nil", err)
	}
}

func TestNewExporterNoneRecordsAndDrops(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterNone

	tel, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	if _, ok := tel.TracerProvider().(*sdktrace.TracerProvider); !ok {
		t.Errorf("TracerProvider() = %T, want the SDK provider", tel.TracerProvider())
	}

	if _, ok := tel.MeterProvider().(*sdkmetric.MeterProvider); !ok {
		t.Errorf("MeterProvider() = %T, want the SDK provider", tel.MeterProvider())
	}

	if _, ok := tel.LoggerProvider().(*sdklog.LoggerProvider); !ok {
		t.Errorf("LoggerProvider() = %T, want the SDK provider", tel.LoggerProvider())
	}

	emit(t.Context(), tel)

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown() = %v, want nil", err)
	}
}

func TestUnreachableCollectorDoesNotFailTheCaller(t *testing.T) {
	t.Parallel()

	for _, kind := range []Exporter{ExporterOTLPGRPC, ExporterOTLPHTTP} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			cfg := validEnabled()
			cfg.Exporter = kind
			cfg.Endpoint = "127.0.0.1:1"
			cfg.Insecure = true

			tel, err := New(t.Context(), cfg, WithErrorHandler(func(error) {}))
			if err != nil {
				t.Fatalf("New() = %v, want nil", err)
			}

			start := time.Now()

			emit(t.Context(), tel)

			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()

			// Shutdown may report the deadline; it must not outlast it.
			_ = tel.Shutdown(ctx)

			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Errorf("emit and Shutdown took %v, want them bounded by the 500ms Shutdown context", elapsed)
			}
		})
	}
}

func TestShutdownRunsTracesMetricsLogsOnce(t *testing.T) {
	t.Parallel()

	var ran []string

	step := func(signal string, err error) shutdownStep {
		return shutdownStep{signal, func(context.Context) error {
			ran = append(ran, signal)
			return err
		}}
	}

	errMetrics, errLogs := errors.New("metrics failed"), errors.New("logs failed")
	tel := &Telemetry{shutdowns: []shutdownStep{
		step("traces", nil), step("metrics", errMetrics), step("logs", errLogs),
	}}

	first := tel.Shutdown(t.Context())
	if !errors.Is(first, errMetrics) || !errors.Is(first, errLogs) {
		t.Errorf("Shutdown() = %v, want the metrics and logs errors joined", first)
	}

	if want := []string{"traces", "metrics", "logs"}; !slices.Equal(ran, want) {
		t.Errorf("Shutdown ran %v, want %v", ran, want)
	}

	if second := tel.Shutdown(t.Context()); !errors.Is(second, errMetrics) || len(ran) != 3 {
		t.Errorf("second Shutdown() = %v after running %v, want the first result and no step rerun", second, ran)
	}
}

var errExport = errors.New("collector down")

// failingSpanExporter, failingMetricExporter and failingLogExporter fail every export.
type failingSpanExporter struct{ sdktrace.SpanExporter }

func (failingSpanExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error {
	return errExport
}

type failingMetricExporter struct{ sdkmetric.Exporter }

func (failingMetricExporter) Export(context.Context, *metricdata.ResourceMetrics) error {
	return errExport
}

type failingLogExporter struct{ sdklog.Exporter }

func (failingLogExporter) Export(context.Context, []sdklog.Record) error { return errExport }

func TestExportErrorsGoToTheSink(t *testing.T) {
	t.Parallel()

	var got []error

	sink := func(err error) { got = append(got, err) }

	results := []error{
		spanExporter{failingSpanExporter{}, sink}.ExportSpans(t.Context(), nil),
		metricExporter{failingMetricExporter{}, sink}.Export(t.Context(), &metricdata.ResourceMetrics{}),
		logExporter{failingLogExporter{}, sink}.Export(t.Context(), nil),
	}
	for i, err := range results {
		if err != nil {
			t.Errorf("export %d = %v, want nil", i, err)
		}
	}

	if len(got) != 3 {
		t.Fatalf("sink received %d errors, want 3", len(got))
	}

	for _, err := range got {
		if !errors.Is(err, errExport) {
			t.Errorf("sink received %v, want it to wrap %v", err, errExport)
		}
	}
}

// TestNewSetsNoGlobal reads the OpenTelemetry globals, so it does not run in parallel.
func TestNewSetsNoGlobal(t *testing.T) {
	tp, mp, lp := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetLoggerProvider()
	prop, handler := otel.GetTextMapPropagator(), otel.GetErrorHandler()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout

	tel, err := New(t.Context(), cfg, WithWriter(&lockedBuffer{}), WithErrorHandler(func(error) {}))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp || otel.GetLoggerProvider() != lp ||
		otel.GetTextMapPropagator() != prop || otel.GetErrorHandler() != handler {
		t.Error("New changed an OpenTelemetry global")
	}
}

// TestSetGlobal sets the OpenTelemetry globals, so it does not run in parallel; it restores them.
func TestSetGlobal(t *testing.T) {
	tp, mp, lp := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetLoggerProvider()
	prop, handler := otel.GetTextMapPropagator(), otel.GetErrorHandler()

	t.Cleanup(func() {
		otel.SetTracerProvider(tp)
		otel.SetMeterProvider(mp)
		otel.SetLoggerProvider(lp)
		otel.SetTextMapPropagator(prop)
		otel.SetErrorHandler(handler)
	})

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout

	var handled []error

	tel, err := New(t.Context(), cfg, WithWriter(&lockedBuffer{}),
		WithErrorHandler(func(err error) { handled = append(handled, err) }))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })

	tel.SetGlobal()

	if otel.GetTracerProvider() != tel.TracerProvider() || otel.GetMeterProvider() != tel.MeterProvider() ||
		otel.GetLoggerProvider() != tel.LoggerProvider() {
		t.Error("SetGlobal did not set the global providers to the Telemetry's")
	}

	if fields := otel.GetTextMapPropagator().Fields(); !slices.Contains(fields, "traceparent") ||
		!slices.Contains(fields, "baggage") {
		t.Errorf("global propagator fields = %v, want traceparent and baggage", fields)
	}

	errSDK := errors.New("sdk error")
	otel.Handle(errSDK)

	if len(handled) != 1 || !errors.Is(handled[0], errSDK) {
		t.Errorf("WithErrorHandler handler received %v, want %v", handled, errSDK)
	}
}
