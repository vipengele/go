package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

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

func TestNewResourceAttributesOnEverySignal(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Exporter = ExporterStdout

	attrs := []attribute.KeyValue{attribute.String("service.version", "old"), attribute.Int("workers", 5)}
	first := WithResourceAttributes(attrs...)
	attrs[1] = attribute.Int("workers", 9)

	var out lockedBuffer
	tel, err := New(t.Context(), cfg, WithWriter(&out), first,
		WithResourceAttributes(attribute.String("service.version", "v1.2.3"), attribute.String("service.name", "ignored")),
	)
	if err != nil {
		t.Fatal(err)
	}

	emit(t.Context(), tel)
	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	want := map[string]any{"service.name": cfg.ServiceName, "service.version": "v1.2.3", "workers": float64(5)}
	var signals int
	for line := range strings.Lines(out.String()) {
		var signal struct {
			Resource map[string]any
		}
		if err := json.Unmarshal([]byte(line), &signal); err != nil {
			t.Fatal(err)
		}
		signals++
		for key, value := range want {
			if got := signal.Resource[key]; got != value {
				t.Errorf("resource %s = %v, want %v", key, got, value)
			}
		}
	}
	if signals != 3 {
		t.Errorf("got %d signals, want one span, metric and log record", signals)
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

// deadlineStep returns a shutdown step that records the deadline of its context into deadlines.
func deadlineStep(signal string, deadlines map[string]time.Time) shutdownStep {
	return shutdownStep{signal, func(ctx context.Context) error {
		d, _ := ctx.Deadline()
		deadlines[signal] = d

		return nil
	}}
}

func TestShutdownGivesEachStepAShareOfTheDeadline(t *testing.T) {
	t.Parallel()

	deadlines := map[string]time.Time{}
	tel := &Telemetry{shutdowns: []shutdownStep{
		{"traces", func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}},
		deadlineStep("metrics", deadlines), deadlineStep("logs", deadlines),
	}}

	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()

	callerDeadline, _ := ctx.Deadline()
	_ = tel.Shutdown(ctx)

	// A later call waits for the same shutdown and returns its result whatever ctx did.
	err := tel.Shutdown(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "shut down traces") {
		t.Errorf("Shutdown() = %v, want the traces step's deadline error", err)
	}

	for _, signal := range []string{"metrics", "logs"} {
		d, ok := deadlines[signal]
		if !ok {
			t.Errorf("the %s step did not run after the traces step stalled", signal)
			continue
		}

		if d.IsZero() || d.After(callerDeadline) {
			t.Errorf("the %s step's deadline = %v, want one within the caller's %v", signal, d, callerDeadline)
		}
	}

	// The last step's share is all the time left.
	if d := deadlines["logs"]; d.Before(callerDeadline.Add(-50 * time.Millisecond)) {
		t.Errorf("the logs step's deadline = %v, want the caller's %v", d, callerDeadline)
	}
}

func TestShutdownWithoutADeadlineLeavesTheStepsUnbounded(t *testing.T) {
	t.Parallel()

	deadlines := map[string]time.Time{}
	tel := &Telemetry{shutdowns: []shutdownStep{
		deadlineStep("traces", deadlines), deadlineStep("metrics", deadlines), deadlineStep("logs", deadlines),
	}}

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatalf("Shutdown() = %v, want nil", err)
	}

	for _, signal := range []string{"traces", "metrics", "logs"} {
		if d, ok := deadlines[signal]; !ok || !d.IsZero() {
			t.Errorf("the %s step ran = %t with deadline %v, want it run with none", signal, ok, d)
		}
	}
}

func TestShutdownGivesEveryStepTheFloorAfterAnExpiredDeadline(t *testing.T) {
	t.Parallel()

	deadlines := map[string]time.Time{}
	tel := &Telemetry{shutdowns: []shutdownStep{
		deadlineStep("traces", deadlines), deadlineStep("metrics", deadlines), deadlineStep("logs", deadlines),
	}}

	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	start := time.Now()
	_ = tel.Shutdown(expired)

	if err := tel.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() = %v, want nil once every step has run", err)
	}

	for _, signal := range []string{"traces", "metrics", "logs"} {
		d, ok := deadlines[signal]
		if !ok || d.Before(start) || d.After(time.Now().Add(shutdownStepFloor)) {
			t.Errorf("the %s step ran = %t with deadline %v, want it run with about %v from %v",
				signal, ok, d, shutdownStepFloor, start)
		}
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

	sink := &exportErrors{handler: func(err error) { got = append(got, err) }}

	results := []error{
		spanExporter{failingSpanExporter{}, sink, 0, nil}.ExportSpans(t.Context(), nil),
		metricExporter{failingMetricExporter{}, sink, 0}.Export(t.Context(), &metricdata.ResourceMetrics{}),
		logExporter{failingLogExporter{}, sink, 0}.Export(t.Context(), nil),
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

func TestPropagatorValidWhenNilOrDisabled(t *testing.T) {
	t.Parallel()

	var nilTel *Telemetry

	disabled, err := New(t.Context(), DefaultConfig())
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	for name, tel := range map[string]*Telemetry{"nil": nilTel, "disabled": disabled} {
		fields := tel.Propagator().Fields()
		if !slices.Contains(fields, "traceparent") || !slices.Contains(fields, "baggage") {
			t.Errorf("%s Propagator() fields = %v, want traceparent and baggage", name, fields)
		}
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

	// A composite propagator's Fields order is not deterministic.
	got := slices.Sorted(slices.Values(otel.GetTextMapPropagator().Fields()))
	want := slices.Sorted(slices.Values(tel.Propagator().Fields()))
	if !slices.Equal(got, want) {
		t.Errorf("global propagator fields = %v, want Propagator() fields %v", got, want)
	}

	errSDK := errors.New("sdk error")
	otel.Handle(errSDK)

	if len(handled) != 1 || !errors.Is(handled[0], errSDK) {
		t.Errorf("WithErrorHandler handler received %v, want %v", handled, errSDK)
	}
}

// gatedWriter holds every write until open is called, then writes to out. entered is closed when
// the first write starts.
type gatedWriter struct {
	gate      chan struct{}
	once      sync.Once
	entered   chan struct{}
	enterOnce sync.Once
	out       lockedBuffer
}

func (w *gatedWriter) open() { w.once.Do(func() { close(w.gate) }) }

func (w *gatedWriter) Write(p []byte) (int, error) {
	w.enterOnce.Do(func() { close(w.entered) })
	<-w.gate
	return w.out.Write(p)
}

// newGated returns a stdout Telemetry of the signals cfg switches on, writing through a gatedWriter.
// At cleanup the gate opens and the shutdown is waited for, so no write outlives the test.
func newGated(t *testing.T, cfg Config) (*Telemetry, *gatedWriter) {
	t.Helper()

	cfg.Exporter = ExporterStdout
	w := &gatedWriter{gate: make(chan struct{}), entered: make(chan struct{})}

	tel, err := New(t.Context(), cfg, WithWriter(w))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	t.Cleanup(func() {
		w.open()

		_ = tel.Shutdown(context.Background())
	})

	return tel, w
}

func metricsOnly() Config {
	cfg := validEnabled()
	cfg.Traces, cfg.Logs = false, false
	cfg.MetricsInterval = time.Hour

	return cfg
}

func addCounter(ctx context.Context, tel *Telemetry) {
	counter, _ := tel.MeterProvider().Meter("test").Int64Counter("test.counter")
	counter.Add(ctx, 1)
}

func TestShutdownReturnsWhenItsContextEndsDuringABlockedWrite(t *testing.T) {
	t.Parallel()

	tel, _ := newGated(t, metricsOnly())
	addCounter(t.Context(), tel)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()

	err := tel.Shutdown(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown() = %v, want %v", err, context.DeadlineExceeded)
	}

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Shutdown took %v, want it bounded by its 50ms context", elapsed)
	}
}

func TestShutdownConcurrentCallerHonoursItsOwnContext(t *testing.T) {
	t.Parallel()

	tel, w := newGated(t, metricsOnly())
	addCounter(t.Context(), tel)

	long, cancelLong := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancelLong()

	first := make(chan error, 1)

	go func() { first <- tel.Shutdown(long) }()

	// The second Shutdown starts only once the first holds the blocked write.
	select {
	case <-w.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first Shutdown did not start its write")
	}

	short, cancelShort := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancelShort()

	start := time.Now()

	if err := tel.Shutdown(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("second Shutdown() = %v, want %v", err, context.DeadlineExceeded)
	}

	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("second Shutdown took %v, want it bounded by its 50ms context", elapsed)
	}

	w.open()

	select {
	case err := <-first:
		if err != nil {
			t.Errorf("first Shutdown() = %v, want nil once the write completes", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first Shutdown did not return once the write completed")
	}
}

func TestShutdownCompletesAfterAnExpiredContext(t *testing.T) {
	t.Parallel()

	cfg := validEnabled()
	cfg.Metrics, cfg.Logs = false, false

	tel, w := newGated(t, cfg)

	_, span := tel.TracerProvider().Tracer("test").Start(t.Context(), "test-span")
	span.End()

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	if err := tel.Shutdown(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("Shutdown(cancelled) = %v, want %v", err, context.Canceled)
	}

	w.open()

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown() after the cancelled call = %v, want nil", err)
	}

	if got := w.out.String(); !strings.Contains(got, "test-span") {
		t.Errorf("stdout output lacks the span flushed at shutdown:\n%s", got)
	}

	_, late := tel.TracerProvider().Tracer("test").Start(t.Context(), "late-span")
	if late.IsRecording() {
		t.Error("a span started after Shutdown records, want the tracer provider shut down")
	}
}

var errWrite = errors.New("disk full")

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestShutdownReportsAFailedFinalFlush(t *testing.T) {
	t.Parallel()

	cfg := metricsOnly()
	cfg.Exporter = ExporterStdout

	tel, err := New(t.Context(), cfg, WithWriter(failingWriter{}))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	addCounter(t.Context(), tel)

	if err := tel.Shutdown(t.Context()); !errors.Is(err, errWrite) {
		t.Errorf("Shutdown() = %v, want it to wrap %v", err, errWrite)
	}
}

func TestExportErrorsRedactHeaderValues(t *testing.T) {
	t.Parallel()

	const key = "placeholder-value"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, "invalid api key %s", key)
	}))
	t.Cleanup(srv.Close)

	cfg := validEnabled()
	cfg.Exporter = ExporterOTLPHTTP
	cfg.Endpoint = strings.TrimPrefix(srv.URL, "http://")
	cfg.Insecure = true
	cfg.Metrics, cfg.Logs = false, false

	var (
		mu      sync.Mutex
		handled []error
	)

	tel, err := New(t.Context(), cfg, WithHeaders(map[string]string{"X-Api-Key": key}),
		WithErrorHandler(func(err error) {
			mu.Lock()
			defer mu.Unlock()

			handled = append(handled, err)
		}))
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	_, span := tel.TracerProvider().Tracer("test").Start(t.Context(), "test-span")
	span.End()

	shutdownErr := tel.Shutdown(t.Context())
	if shutdownErr == nil || strings.Contains(shutdownErr.Error(), key) {
		t.Errorf("Shutdown() = %v, want the failed export with the key redacted", shutdownErr)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(handled) == 0 {
		t.Fatal("the error handler received no error, want the failed export")
	}

	for _, err := range handled {
		msg := err.Error()
		if strings.Contains(msg, key) || !strings.Contains(msg, "[REDACTED]") || !strings.Contains(msg, "401") {
			t.Errorf("handler received %q, want the 401 response with the key redacted", msg)
		}

		if chainContains(err, key) {
			t.Errorf("the chain of %q holds the key, want no error in it to carry it", msg)
		}
	}

	if chainContains(shutdownErr, key) {
		t.Errorf("the chain of Shutdown() = %q holds the key, want no error in it to carry it", shutdownErr)
	}
}

// chainContains reports whether the text of err or of any error its chain holds contains s.
func chainContains(err error, s string) bool {
	if err == nil {
		return false
	}

	if strings.Contains(err.Error(), s) {
		return true
	}

	switch e := err.(type) {
	case interface{ Unwrap() error }:
		return chainContains(e.Unwrap(), s)
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), func(inner error) bool { return chainContains(inner, s) })
	}

	return false
}

// exportTo401 exports a span over OTLP/HTTP to a collector answering 401 with body, and returns the
// errors the error handler received and Shutdown's. The endpoint is the collector's unless
// endpointPath is non-empty, in which case Config.Endpoint is empty and
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT names the collector with that path, so a test giving one does
// not run in parallel.
func exportTo401(t *testing.T, body, endpointPath string, opts ...Option) ([]error, error) {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	cfg := validEnabled()
	cfg.Exporter = ExporterOTLPHTTP
	cfg.Insecure = true
	cfg.Metrics, cfg.Logs = false, false

	if endpointPath == "" {
		cfg.Endpoint = strings.TrimPrefix(srv.URL, "http://")
	} else {
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", srv.URL+endpointPath)
	}

	var (
		mu      sync.Mutex
		handled []error
	)

	opts = append(opts, WithErrorHandler(func(err error) {
		mu.Lock()
		defer mu.Unlock()

		handled = append(handled, err)
	}))

	tel, err := New(t.Context(), cfg, opts...)
	if err != nil {
		t.Fatalf("New() = %v, want nil", err)
	}

	_, span := tel.TracerProvider().Tracer("test").Start(t.Context(), "test-span")
	span.End()

	shutdownErr := tel.Shutdown(t.Context())

	mu.Lock()
	defer mu.Unlock()

	if len(handled) == 0 {
		t.Fatal("the error handler received no error, want the failed export")
	}

	return slices.Clone(handled), shutdownErr
}

// assertRedacted fails t when the text or the chain of any of errs holds secret.
func assertRedacted(t *testing.T, secret string, errs ...error) {
	t.Helper()

	for _, err := range errs {
		if err == nil {
			t.Error("got a nil error, want the failed export")
			continue
		}

		if chainContains(err, secret) || !strings.Contains(err.Error(), "[REDACTED]") {
			t.Errorf("got %q, want %q redacted from it and its chain", err, secret)
		}
	}
}

// clearOTLPVariables empties the header and endpoint variables, so a test calling it does not run in
// parallel.
func clearOTLPVariables(t *testing.T) {
	t.Helper()

	for _, name := range slices.Concat(headerVariables(), endpointVariables()) {
		t.Setenv(name, "")
	}
}

// TestExportErrorsRedactAPathUnescapedHeaderVariable sets environment variables, so it does not run
// in parallel. The SDK decodes the value as a path, which keeps '+'.
func TestExportErrorsRedactAPathUnescapedHeaderVariable(t *testing.T) {
	clearOTLPVariables(t)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "k=a+b%21")

	handled, shutdownErr := exportTo401(t, "invalid key a+b!", "")
	assertRedacted(t, "a+b!", append(handled, shutdownErr)...)
}

func TestExportErrorsRedactTheTokenOfAnAuthorizationHeader(t *testing.T) {
	t.Parallel()

	const token = "placeholder-value"

	handled, shutdownErr := exportTo401(t, "invalid token "+token, "",
		WithHeaders(map[string]string{"Authorization": "Bearer " + token}))
	assertRedacted(t, token, append(handled, shutdownErr)...)
}

// TestExportErrorsRedactACredentialInTheEndpointVariable sets environment variables, so it does not
// run in parallel.
func TestExportErrorsRedactACredentialInTheEndpointVariable(t *testing.T) {
	clearOTLPVariables(t)

	const token = "path-token-0123456789"

	handled, shutdownErr := exportTo401(t, "unauthorized", "/"+token+"/v1/traces")
	assertRedacted(t, token, append(handled, shutdownErr)...)
}

func TestExportErrorsAreOneLine(t *testing.T) {
	t.Parallel()

	handled, shutdownErr := exportTo401(t, "line one\nline two\r\n\x01", "")

	for _, err := range append(handled, shutdownErr) {
		if err == nil {
			t.Fatal("got a nil error, want the failed export")
		}

		msg := err.Error()
		if strings.ContainsFunc(msg, unicode.IsControl) || !strings.Contains(msg, `line one\nline two\r\n\x01`) {
			t.Errorf("got %q, want the body on one line with its control characters escaped", msg)
		}
	}
}

// blockingMetricExporter blocks its first export until the export's context ends and returns the
// context's error; every later export succeeds.
type blockingMetricExporter struct {
	started chan struct{}
	calls   atomic.Int32
}

func (e *blockingMetricExporter) Export(ctx context.Context, _ *metricdata.ResourceMetrics) error {
	if e.calls.Add(1) > 1 {
		return nil
	}

	close(e.started)
	<-ctx.Done()

	return ctx.Err()
}

func (*blockingMetricExporter) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}

func (*blockingMetricExporter) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}

func (*blockingMetricExporter) ForceFlush(context.Context) error { return nil }

func (*blockingMetricExporter) Shutdown(context.Context) error { return nil }

func TestShutdownIgnoresTheCancelledPeriodicExport(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		handled []error
	)

	sink := &exportErrors{handler: func(err error) {
		mu.Lock()
		defer mu.Unlock()

		handled = append(handled, err)
	}}

	exp := &blockingMetricExporter{started: make(chan struct{})}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(
		metricExporter{exp, sink, 0}, sdkmetric.WithInterval(10*time.Millisecond))))
	tel := &Telemetry{enabled: true, exportErrors: sink, shutdowns: []shutdownStep{{"metrics", mp.Shutdown}}}

	counter, _ := mp.Meter("test").Int64Counter("test.counter")
	counter.Add(t.Context(), 1)

	select {
	case <-exp.started:
	case <-time.After(10 * time.Second):
		t.Fatal("no periodic export started")
	}

	if err := tel.Shutdown(t.Context()); err != nil {
		t.Errorf("Shutdown() = %v, want nil when the final export succeeds", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(handled) != 1 || !errors.Is(handled[0], context.Canceled) {
		t.Errorf("handler received %v, want the cancelled periodic export", handled)
	}
}

func TestExportErrorKeepsItsChain(t *testing.T) {
	t.Parallel()

	var got error

	sink := &exportErrors{
		handler: func(err error) { got = err },
		redact:  newRedactor(map[string]string{"authorization": "Bearer secret"}),
	}
	sink.report(t.Context(), "traces", fmt.Errorf("send with Bearer secret: %w", context.DeadlineExceeded))

	if !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("handler received %v, want it to wrap %v", got, context.DeadlineExceeded)
	}

	if want := "telemetry: export traces: send with [REDACTED]: context deadline exceeded"; got.Error() != want {
		t.Errorf("handler received %q, want %q", got.Error(), want)
	}

	if inner := errors.Unwrap(got); inner != context.DeadlineExceeded {
		t.Errorf("errors.Unwrap(%q) = %v, want only %v", got, inner, context.DeadlineExceeded)
	}
}

func TestExportErrorWithoutCredentialsKeepsTheExportersError(t *testing.T) {
	t.Parallel()

	var got error

	sink := &exportErrors{
		handler: func(err error) { got = err },
		redact:  newRedactor(map[string]string{"authorization": "Bearer secret"}),
	}
	sink.report(t.Context(), "traces", errExport)

	if inner := errors.Unwrap(got); !errors.Is(got, errExport) || inner == nil || inner.Error() != "telemetry: export traces: collector down" {
		t.Errorf("handler received %v unwrapping to %v, want the exporter's error kept", got, inner)
	}
}

// TestNewRedactorReadsTheHeaderVariables sets environment variables, so it does not run in parallel.
func TestNewRedactorReadsTheHeaderVariables(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "api-key=env%20secret, empty=")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "x=traces-secret")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_HEADERS", "x=metrics-secret")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_HEADERS", "x=logs-secret")

	r := newRedactor(map[string]string{"a": "option-secret", "b": "", "c": "option-secret-longer"})

	in := "env secret env%20secret traces-secret metrics-secret logs-secret option-secret-longer option-secret"
	want := "[REDACTED] [REDACTED] [REDACTED] [REDACTED] [REDACTED] [REDACTED] [REDACTED]"

	if got := r.Replace(in); got != want {
		t.Errorf("Replace(%q) = %q, want %q", in, got, want)
	}
}

// TestNewRedactorRedactsTheQueryUnescapedHeaderValue clears the header and endpoint variables, so it
// does not run in parallel.
func TestNewRedactorRedactsTheQueryUnescapedHeaderValue(t *testing.T) {
	clearOTLPVariables(t)

	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "a=x+tok,b=%zz")

	if got := newRedactor(nil).Replace("x tok"); got != "[REDACTED]" {
		t.Errorf("Replace(%q) = %q, want it redacted whole", "x tok", got)
	}
}

func TestEndpointCredentials(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw  string
		want []string
	}{
		{"https://collector:4318", []string{""}},
		{"https://collector:4318/", []string{""}},
		{"https://collector:4318/v1/traces", []string{""}},
		{"https://collector:4318/v1/metrics", []string{""}},
		{"https://collector:4318/v1/logs", []string{""}},
		{"https://user:pass@collector:4318/v1/traces?key=q", []string{"user:pass", "pass", "key=q"}},
		{"https://user@collector:4318", []string{"user", ""}},
		{"https://collector:4318/a%20b/v1/traces", []string{"", "/a b/v1/traces", "/a%20b/v1/traces"}},
		{"://collector", nil},
	}
	for _, tt := range tests {
		if got := endpointCredentials(tt.raw); !slices.Equal(got, tt.want) {
			t.Errorf("endpointCredentials(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}
}

// TestNewRedactorWithoutHeaders clears the header and endpoint variables, so it does not run in parallel.
func TestNewRedactorWithoutHeaders(t *testing.T) {
	clearOTLPVariables(t)

	if r := newRedactor(map[string]string{"a": ""}); r != nil {
		t.Error("newRedactor(no values) is not nil, want nil")
	}
}

// TestNewRedactorRedactsALongerValueWhole sets an environment variable, so it does not run in
// parallel. The variable fixes the order the values are read in, shorter first.
func TestNewRedactorRedactsALongerValueWhole(t *testing.T) {
	clearOTLPVariables(t)

	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "a=tok,b=tok-long")

	if got := newRedactor(nil).Replace("tok-long tok"); got != "[REDACTED] [REDACTED]" {
		t.Errorf("Replace() = %q, want both values redacted whole", got)
	}
}
