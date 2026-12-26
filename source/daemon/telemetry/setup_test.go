package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.vipengele.org/commons/logging"
	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
	telemetry "go.vipengele.org/telemetry/core"
)

func TestSetupDisabledAddsNoMember(t *testing.T) {
	res, err := Setup(t.Context(), DefaultSettings(), logging.Discard())
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	h, err := host.New(host.Secondary())
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	res.Use(h)
	if n := len(h.Members()); n != 0 {
		t.Errorf("Use added %d members, want 0", n)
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

// Settings that validate can still name exporters that cannot be built, such as a TLS certificate
// file that does not exist.
func TestSetupReturnsTheErrorOfTelemetryNew(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", filepath.Join(t.TempDir(), "missing.pem"))
	s := stdoutSettings()
	s.Exporter = telemetry.ExporterOTLPHTTP
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	_, want := telemetry.New(t.Context(), s.Config())
	if want == nil {
		t.Fatal("telemetry.New = nil error, want one")
	}

	res, err := Setup(t.Context(), s, logging.Discard())
	if res != nil {
		t.Errorf("Setup Result = %v, want nil", res)
	}
	if err == nil || err.Error() != want.Error() {
		t.Errorf("Setup error = %v, want %v", err, want)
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

// recordingObserver is a member that records the kind and Member of every Event, in order, and
// closes ready at host.EventReady.
type recordingObserver struct {
	host.Service
	ready chan struct{}

	mu     sync.Mutex
	events []observed
}

type observed struct {
	kind   host.EventKind
	member string
}

func (r *recordingObserver) Observe(_ context.Context, e host.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, observed{e.Kind, e.Member})
	if e.Kind == host.EventReady {
		close(r.ready)
	}
}

func (r *recordingObserver) index(kind host.EventKind, member string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Index(r.events, observed{kind, member})
}

// idle returns a Service that does nothing until it is stopped.
func idle(name string) host.Service {
	return host.NewService(name, func(ctx context.Context, report func(host.Status)) error {
		report(host.Running())
		<-ctx.Done()
		return ctx.Err()
	})
}

// exported is what the stdout exporter wrote, sorted by signal.
type exported struct {
	spans   []stdoutSpan
	metrics map[string]bool
	logs    []string
	// stopped is the member attribute of each "member stopped" log record.
	stopped []any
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
				if s == "member stopped" {
					var record stdoutSpan
					if err := json.Unmarshal(raw, &record); err != nil {
						t.Fatalf("decode log record %s: %v", raw, err)
					}
					out.stopped = append(out.stopped, record.attr("member"))
				}
			}
		}
	}
}

func (e exported) hasSpan(name, member string) bool {
	return slices.ContainsFunc(e.spans, func(s stdoutSpan) bool {
		return s.Name == name && s.attr(attrMember) == member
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

func TestHostExportsLifecycleSpansAndProcessMetricsAndFlushesLast(t *testing.T) {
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
	ready := make(chan struct{})
	rec := &recordingObserver{Service: idle("watch"), ready: ready}

	h, err := host.New(host.Secondary(), host.WithLogger(logger))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	// The telemetry member is added last, so only its Order places it first. The Group holds a member
	// with the name of one beside it.
	h.Add(idle("work"), host.NewGroup("group", idle("work")), rec)
	res.Use(h)
	daemon.UseLifecycleLog(h)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.Run(ctx) }()

	select {
	case <-ready:
	case err := <-errc:
		t.Fatalf("Run returned before ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("host not ready after 10s")
	}
	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("Run: %v", err)
	}

	if s, w := rec.index(host.EventMemberStarting, memberName), rec.index(host.EventMemberStarting, "work"); s < 0 || w < 0 || s > w {
		t.Errorf("telemetry starting at %d, work starting at %d; want telemetry first", s, w)
	}
	workStopped := rec.index(host.EventMemberStopped, "work")
	telemetryStopping := rec.index(host.EventMemberStopping, memberName)
	if workStopped < 0 || telemetryStopping < 0 || workStopped > telemetryStopping {
		t.Errorf("work stopped at %d, telemetry stopping at %d; want the telemetry member stopped after work", workStopped, telemetryStopping)
	}

	got := decodeStdout(t, out.Bytes())
	for _, want := range []struct{ name, member string }{
		{spanMemberStart, memberName},
		{spanMemberStart, "work"},
		{spanMemberStart, "group"},
		// Exported only by a flush that runs after work has stopped.
		{spanMemberStop, "work"},
	} {
		if !got.hasSpan(want.name, want.member) {
			t.Errorf("no span %s for member %q among %d spans", want.name, want.member, len(got.spans))
		}
	}
	// One start and one stop span for each of the two members called work.
	for _, name := range []string{spanMemberStart, spanMemberStop} {
		n := 0
		for _, s := range got.spans {
			if s.Name == name && s.attr(attrMember) == "work" {
				n++
			}
		}
		if n != 2 {
			t.Errorf("%d spans %s for the members called work, want 2", n, name)
		}
	}
	for _, name := range []string{"go.memory.used", "go.goroutine.count", "process.cpu.time", "system.memory.usage"} {
		if !got.metrics[name] {
			t.Errorf("metric %s not exported; got %v", name, got.metrics)
		}
	}
	// The record of the member of the Group too.
	if n := len(slices.DeleteFunc(slices.Clone(got.stopped), func(m any) bool { return m != "work" })); n != 2 {
		t.Errorf("%d \"member stopped\" records exported for the members called work, want 2; got %v", n, got.stopped)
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
func (rollbackGuard) UncountBoot(context.Context) error  { return nil }

// A Run that ends in the update guard's Boot has started the telemetry member, and the tool's own
// Shutdown after it is safe and leaves the update span exported.
func TestShutdownAfterARolledBackRunExportsTheUpdateSpan(t *testing.T) {
	out := &lockedBuffer{}
	res, err := Setup(t.Context(), stdoutSettings(), nil,
		WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	h, err := host.New(host.Secondary(), host.WithLogger(logging.Discard()))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	res.Use(h)
	daemon.UseUpdateGuard(h, rollbackGuard{})
	if err := h.Run(t.Context()); !errors.Is(err, daemon.ErrRestartRequired) {
		t.Fatalf("Run = %v, want ErrRestartRequired", err)
	}

	got := shutdownAndDecode(t, res, out)
	if !slices.ContainsFunc(got.spans, func(s stdoutSpan) bool { return s.Name == spanUpdate }) {
		t.Errorf("no span %s among %d spans", spanUpdate, len(got.spans))
	}
}

// A Run that ends before the telemetry member starts has no stop phase to flush in: the events are
// observed all the same, and the tool's own Shutdown exports their spans.
func TestShutdownAfterARunThatEndsBeforeTheMemberStartsExportsTheFailureSpan(t *testing.T) {
	out := &lockedBuffer{}
	res, err := Setup(t.Context(), stdoutSettings(), nil,
		WithTelemetryOptions(telemetry.WithWriter(out)))
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	h, err := host.New(host.Secondary(), host.WithLogger(logging.Discard()))
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	boom := errors.New("boom")
	h.Add(&refusing{Service: idle("lock"), err: boom})
	res.Use(h)
	if err := h.Run(t.Context()); !errors.Is(err, boom) {
		t.Fatalf("Run = %v, want %v", err, boom)
	}

	got := shutdownAndDecode(t, res, out)
	if !got.hasSpan(spanMemberStart, "lock") {
		t.Errorf("no span %s of the failed member among %d spans", spanMemberStart, len(got.spans))
	}
	if got.hasSpan(spanMemberStart, memberName) {
		t.Error("the telemetry member started, want it not to")
	}
}

// refusing is a member with host.OrderFirst whose Start fails with err.
type refusing struct {
	host.Service
	err error
}

func (r *refusing) Order() int                  { return host.OrderFirst }
func (r *refusing) Start(context.Context) error { return r.err }

// shutdownAndDecode shuts res's Telemetry down and returns what out holds.
func shutdownAndDecode(t *testing.T, res *Result, out *lockedBuffer) exported {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := res.Telemetry().Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	return decodeStdout(t, out.Bytes())
}
