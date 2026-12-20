package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon"
	telemetry "go.vipengele.org/telemetry/core"
)

func TestSetupDisabledReturnsNoRunnerAndNoOption(t *testing.T) {
	res, err := Setup(t.Context(), DefaultSettings(), logging.Discard())
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if n := len(res.Runners()); n != 0 {
		t.Errorf("Runners() has %d entries, want 0", n)
	}
	if n := len(res.Options()); n != 0 {
		t.Errorf("Options() has %d entries, want 0", n)
	}
	if res.Telemetry().Enabled() {
		t.Error("Telemetry().Enabled() = true, want false")
	}
}

func TestSetupRejectsInvalidSettings(t *testing.T) {
	enabledNoName := DefaultSettings()
	enabledNoName.Enabled = true

	disabledBadExporter := DefaultSettings()
	disabledBadExporter.Exporter = "carrier-pigeon"

	for name, s := range map[string]Settings{
		"enabled without service_name":   enabledNoName,
		"disabled with unknown exporter": disabledBadExporter,
	} {
		t.Run(name, func(t *testing.T) {
			res, err := Setup(t.Context(), s, logging.Discard())
			if err == nil {
				t.Fatalf("Setup = %v, nil; want an error", res)
			}
			if want := s.Config().Validate(); want == nil || err.Error() != want.Error() {
				t.Errorf("Setup error = %q, want the Validate error %v", err, want)
			}
		})
	}
}

// An enabled Setup makes its Telemetry's providers the OpenTelemetry globals and the WithErrorHandler
// handler the global error handler, which receives the SDK errors that are not export errors.
func TestSetupSetsTheGlobalsAndTheGlobalErrorHandler(t *testing.T) {
	prevTracer, prevMeter := otel.GetTracerProvider(), otel.GetMeterProvider()
	prevPropagator, prevHandler := otel.GetTextMapPropagator(), otel.GetErrorHandler()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTracer)
		otel.SetMeterProvider(prevMeter)
		otel.SetTextMapPropagator(prevPropagator)
		otel.SetErrorHandler(prevHandler)
	})

	handled := make(chan error, 16)
	res, err := Setup(t.Context(), stdoutSettings(), nil,
		WithTelemetryOptions(telemetry.WithWriter(io.Discard)),
		WithErrorHandler(func(err error) {
			select {
			case handled <- err:
			default:
			}
		}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	t.Cleanup(func() {
		if err := res.Telemetry().Shutdown(t.Context()); err != nil {
			t.Logf("Shutdown: %v", err)
		}
	})

	if otel.GetTracerProvider() != res.Telemetry().TracerProvider() {
		t.Error("global tracer provider is not the Telemetry's")
	}
	if otel.GetMeterProvider() != res.Telemetry().MeterProvider() {
		t.Error("global meter provider is not the Telemetry's")
	}

	sdkErr := errors.New("sdk failure")
	otel.Handle(sdkErr)
	select {
	case got := <-handled:
		if !errors.Is(got, sdkErr) {
			t.Errorf("error handler received %v, want %v", got, sdkErr)
		}
	default:
		t.Error("error handler received nothing from the global error handler")
	}
}

// lockedBuffer is a bytes.Buffer safe for concurrent use.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.buf.Bytes())
}

// recordingObserver records the kind and Runner of every Event, in order.
type recordingObserver struct {
	mu     sync.Mutex
	events []observed
}

type observed struct {
	kind   daemon.EventKind
	runner string
}

func (r *recordingObserver) Observe(_ context.Context, e daemon.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, observed{e.Kind, e.Runner})
}

func (r *recordingObserver) index(kind daemon.EventKind, runner string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Index(r.events, observed{kind, runner})
}

// exported is what the stdout exporter wrote, sorted by signal.
type exported struct {
	spans   []stdoutSpan
	metrics map[string]bool
	logs    []string
}

// stdoutSpan is a span as the stdout exporter writes it, each attribute an object of one key.
type stdoutSpan struct {
	Name       string
	Attributes []map[string]any
	Status     struct{ Code, Description string }
}

func (s stdoutSpan) attr(key string) any {
	for _, a := range s.Attributes {
		if v, ok := a[key]; ok {
			return v
		}
	}
	return nil
}

// decodeStdout splits the JSON stream of the stdout exporters into spans, metric names and log
// bodies.
func decodeStdout(t *testing.T, data []byte) exported {
	t.Helper()
	out := exported{metrics: map[string]bool{}}
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); errors.Is(err, io.EOF) {
			return out
		} else if err != nil {
			t.Fatalf("decode stdout exporter output: %v", err)
		}
		var probe struct {
			SpanContext  json.RawMessage
			ScopeMetrics []struct{ Metrics []struct{ Name string } }
			Body         any
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		switch {
		case probe.SpanContext != nil:
			var s stdoutSpan
			if err := json.Unmarshal(raw, &s); err != nil {
				t.Fatalf("decode span %s: %v", raw, err)
			}
			out.spans = append(out.spans, s)
		case probe.ScopeMetrics != nil:
			for _, sm := range probe.ScopeMetrics {
				for _, m := range sm.Metrics {
					out.metrics[m.Name] = true
				}
			}
		case probe.Body != nil:
			if s, ok := probe.Body.(string); ok {
				out.logs = append(out.logs, s)
			}
		}
	}
}

func (e exported) hasSpan(name, runner string) bool {
	return slices.ContainsFunc(e.spans, func(s stdoutSpan) bool {
		return s.Name == name && s.attr(attrRunner) == runner
	})
}

func stdoutSettings() Settings {
	s := DefaultSettings()
	s.Enabled = true
	s.ServiceName = "telemetry-daemon-test"
	s.Exporter = telemetry.ExporterStdout
	s.MetricsInterval = time.Hour
	return s
}

func TestSupervisorExportsLifecycleSpansAndProcessMetricsAndFlushesLast(t *testing.T) {
	out := &lockedBuffer{}
	var sinkMu sync.Mutex
	var sunk []error

	logger, err := logging.New(logging.Options{Writer: io.Discard})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}

	res, err := Setup(t.Context(), stdoutSettings(), logger,
		WithTelemetryOptions(telemetry.WithWriter(out)),
		WithErrorHandler(func(err error) {
			sinkMu.Lock()
			defer sinkMu.Unlock()
			sunk = append(sunk, err)
		}))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if len(res.Runners()) != 1 || len(res.Options()) != 1 {
		t.Fatalf("Setup gave %d Runners and %d Options, want 1 and 1", len(res.Runners()), len(res.Options()))
	}

	work := daemon.Func("work", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	rec := &recordingObserver{}
	ready := make(chan struct{})

	// The telemetry Runner is given last, so only its Order places it first.
	sup, err := daemon.New(append([]daemon.Runner{work}, res.Runners()...),
		append(res.Options(),
			daemon.WithObserver(rec),
			daemon.WithLogger(logger),
			daemon.WithReady(func() { close(ready) }))...)
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- sup.Run(ctx) }()

	select {
	case <-ready:
	case err := <-errc:
		t.Fatalf("Run returned before ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("daemon not ready after 10s")
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("Run: %v", err)
	}

	if s, w := rec.index(daemon.EventRunnerStarting, runnerName), rec.index(daemon.EventRunnerStarting, "work"); s < 0 || w < 0 || s > w {
		t.Errorf("telemetry starting at %d, work starting at %d; want telemetry first", s, w)
	}
	workStopped := rec.index(daemon.EventRunnerStopped, "work")
	telemetryStopping := rec.index(daemon.EventRunnerStopping, runnerName)
	if workStopped < 0 || telemetryStopping < 0 || workStopped > telemetryStopping {
		t.Errorf("work stopped at %d, telemetry stopping at %d; want the telemetry Runner stopped after work", workStopped, telemetryStopping)
	}

	got := decodeStdout(t, out.Bytes())
	for _, want := range []struct{ name, runner string }{
		{spanRunnerStart, runnerName},
		{spanRunnerStart, "work"},
		// Exported only by a flush that runs after work has stopped.
		{spanRunnerStop, "work"},
	} {
		if !got.hasSpan(want.name, want.runner) {
			t.Errorf("no span %s for runner %q among %d spans", want.name, want.runner, len(got.spans))
		}
	}
	for _, name := range []string{"go.memory.used", "go.goroutine.count", "process.cpu.time", "system.memory.usage"} {
		if !got.metrics[name] {
			t.Errorf("metric %s not exported; got %v", name, got.metrics)
		}
	}
	if !slices.Contains(got.logs, "runner stopped") {
		t.Errorf("log record %q not exported; got %q", "runner stopped", got.logs)
	}

	sinkMu.Lock()
	defer sinkMu.Unlock()
	if len(sunk) != 0 {
		t.Errorf("error handler received %v, want nothing", sunk)
	}
}

// rollbackGuard is an UpdateGuard whose Boot rolls the update back.
type rollbackGuard struct{}

func (rollbackGuard) Boot(context.Context) (bool, error) { return true, nil }
func (rollbackGuard) Confirm(context.Context) error      { return nil }

func TestShutdownAfterARunThatEndsBeforeAnyRunnerStartsExportsTheUpdateSpan(t *testing.T) {
	out := &lockedBuffer{}
	res, err := Setup(t.Context(), stdoutSettings(), nil,
		WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	sup, err := daemon.New(res.Runners(),
		append(res.Options(), daemon.WithUpdateGuard(rollbackGuard{}))...)
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	if err := sup.Run(t.Context()); !errors.Is(err, daemon.ErrRestartRequired) {
		t.Fatalf("Run = %v, want ErrRestartRequired", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := res.Telemetry().Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	got := decodeStdout(t, out.Bytes())
	if !slices.ContainsFunc(got.spans, func(s stdoutSpan) bool { return s.Name == spanUpdate }) {
		t.Errorf("no span %s among %d spans", spanUpdate, len(got.spans))
	}
}
