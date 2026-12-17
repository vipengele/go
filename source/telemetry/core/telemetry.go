package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// Telemetry holds the tracer, meter and logger providers New builds from a Config. A disabled
// Telemetry, and a nil one, holds no-op providers.
type Telemetry struct {
	enabled bool

	tracerProvider trace.TracerProvider
	meterProvider  metric.MeterProvider
	loggerProvider log.LoggerProvider

	errorHandler func(error)

	// exportErrors receives the errors of the exporter wrappers; nil in a disabled Telemetry.
	exportErrors *exportErrors

	// shutdowns runs in order: traces, then metrics, then logs.
	shutdowns []shutdownStep

	// httpClients holds the transports of the OTLP/HTTP exporters, whose idle connections the
	// shutdown closes after its steps; nil for every other exporter.
	httpClients *httpClients

	// shutdownOnce starts the shutdown, which sets shutdownErr and then closes shutdownDone.
	shutdownOnce sync.Once
	shutdownDone chan struct{}
	shutdownErr  error
}

// shutdownStep flushes and shuts down the provider of one signal.
type shutdownStep struct {
	signal string
	fn     func(context.Context) error
}

// WithErrorHandler sets the sink of export errors. The SDK exports in the background, so an export
// that fails, such as one to a collector that is down, never fails the caller: its error goes to
// handler, and is discarded when no handler is set. handler is called from the SDK's goroutines and
// must be safe for concurrent use. It must not write to a logger whose records reach this
// Telemetry's exporter: a failing export would then produce a log record that fails to export in
// turn. A nil handler keeps the default.
//
// Every non-empty header value given with WithHeaders or set by OTEL_EXPORTER_OTLP_HEADERS or a
// per-signal OTEL_EXPORTER_OTLP_*_HEADERS variable is replaced by [REDACTED] in the text of the
// error handler receives, since a collector's response, which the error carries, can echo a
// credential. The errors it wraps, which errors.Unwrap returns, keep their own text.
func WithErrorHandler(handler func(error)) Option {
	return func(o *options) {
		if handler != nil {
			o.errorHandler = handler
		}
	}
}

// New builds the Telemetry cfg describes. A disabled cfg is not validated and returns a Telemetry of
// no-op providers, building no SDK and starting no goroutine. An enabled cfg is validated, then each
// signal it switches on gets an SDK provider over the configured exporter, and each signal it
// switches off a no-op provider. ExporterNone gives a switched-on signal an SDK provider that records
// and exports nothing. OTLP exporters connect lazily, so a collector that is down does not fail New.
//
// New sets no OpenTelemetry global; SetGlobal does. The caller calls Shutdown before the process
// exits.
func New(ctx context.Context, cfg Config, opts ...Option) (*Telemetry, error) {
	if !cfg.Enabled {
		return disabled(), nil
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	o := newOptions(opts)

	sink := &exportErrors{handler: o.errorHandler, redact: newRedactor(o.headers)}

	// The service name overrides the one OTEL_SERVICE_NAME or OTEL_RESOURCE_ATTRIBUTES sets.
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(semconv.ServiceName(cfg.ServiceName)))
	if err != nil {
		return nil, fmt.Errorf("telemetry: resource: %w", err)
	}

	e, err := buildExporters(ctx, cfg, o, defaultConstructors())
	if err != nil {
		return nil, err
	}

	t := disabled()
	t.enabled = true
	t.errorHandler = o.errorHandler
	t.exportErrors = sink
	t.httpClients = e.httpClients

	// The SDK bounds an OTLP/HTTP export only per request when it is given a client, so the wrappers
	// bound the whole export, retries and their backoff included.
	var timeout time.Duration
	if cfg.Exporter == ExporterOTLPHTTP {
		timeout = otlpHTTPTimeout
	}

	if cfg.Traces {
		tpOpts := []sdktrace.TracerProviderOption{
			sdktrace.WithResource(res),
			sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))),
		}
		if e.span != nil {
			tpOpts = append(tpOpts, sdktrace.WithBatcher(spanExporter{e.span, sink, timeout}))
		}

		tp := sdktrace.NewTracerProvider(tpOpts...)
		t.tracerProvider = tp
		t.shutdowns = append(t.shutdowns, shutdownStep{"traces", tp.Shutdown})
	}

	if cfg.Metrics {
		mpOpts := []sdkmetric.Option{sdkmetric.WithResource(res)}
		if e.metric != nil {
			mpOpts = append(mpOpts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(
				metricExporter{e.metric, sink, timeout}, sdkmetric.WithInterval(cfg.MetricsInterval))))
		}

		mp := sdkmetric.NewMeterProvider(mpOpts...)
		t.meterProvider = mp
		t.shutdowns = append(t.shutdowns, shutdownStep{"metrics", mp.Shutdown})
	}

	if cfg.Logs {
		lpOpts := []sdklog.LoggerProviderOption{sdklog.WithResource(res)}
		if e.log != nil {
			lpOpts = append(lpOpts, sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter{e.log, sink, timeout})))
		}

		lp := sdklog.NewLoggerProvider(lpOpts...)
		t.loggerProvider = lp
		t.shutdowns = append(t.shutdowns, shutdownStep{"logs", lp.Shutdown})
	}

	return t, nil
}

// disabled returns a Telemetry of no-op providers.
func disabled() *Telemetry {
	return &Telemetry{
		tracerProvider: tracenoop.NewTracerProvider(),
		meterProvider:  metricnoop.NewMeterProvider(),
		loggerProvider: lognoop.NewLoggerProvider(),
	}
}

// Enabled reports whether t was built from an enabled Config.
func (t *Telemetry) Enabled() bool {
	return t != nil && t.enabled
}

// TracerProvider returns the tracer provider, a no-op one when traces are off.
func (t *Telemetry) TracerProvider() trace.TracerProvider {
	if t == nil {
		return tracenoop.NewTracerProvider()
	}

	return t.tracerProvider
}

// MeterProvider returns the meter provider, a no-op one when metrics are off.
func (t *Telemetry) MeterProvider() metric.MeterProvider {
	if t == nil {
		return metricnoop.NewMeterProvider()
	}

	return t.meterProvider
}

// LoggerProvider returns the logger provider, a no-op one when logs are off.
func (t *Telemetry) LoggerProvider() log.LoggerProvider {
	if t == nil {
		return lognoop.NewLoggerProvider()
	}

	return t.loggerProvider
}

// Shutdown flushes and shuts down the providers: traces, then metrics, then logs. It returns the
// errors of every provider and of every export that fails while they flush, joined.
//
// The first call starts the shutdown, which runs in the background to its end, bounded only by the
// SDK's own export timeouts; a writer or exporter that blocks forever holds it forever. ctx bounds
// only how long a caller waits: when ctx ends first, Shutdown returns its error and the shutdown
// carries on. Every call, the first and any later or concurrent one, waits for the same shutdown and
// returns its result. A disabled or nil Telemetry has nothing to shut down and returns nil at once.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil || len(t.shutdowns) == 0 {
		return nil
	}

	t.shutdownOnce.Do(func() {
		done := make(chan struct{})
		t.shutdownDone = done

		go func() {
			defer close(done)

			t.shutdownErr = t.shutdown(context.WithoutCancel(ctx))
		}()
	})

	select {
	case <-t.shutdownDone:
		return t.shutdownErr
	default:
	}

	select {
	case <-t.shutdownDone:
		return t.shutdownErr
	case <-ctx.Done():
		return fmt.Errorf("telemetry: shut down: %w", ctx.Err())
	}
}

// shutdown runs every shutdown step and collects the export errors of the final flush.
func (t *Telemetry) shutdown(ctx context.Context) error {
	if t.exportErrors != nil {
		t.exportErrors.collect()
	}

	var errs []error
	for _, s := range t.shutdowns {
		if err := s.fn(ctx); err != nil {
			errs = append(errs, fmt.Errorf("telemetry: shut down %s: %w", s.signal, err))
		}
	}

	t.httpClients.closeIdleConnections()

	if t.exportErrors != nil {
		errs = append(errs, t.exportErrors.collected())
	}

	return errors.Join(errs...)
}

// SetGlobal sets the OpenTelemetry global tracer, meter and logger providers to t's and the global
// propagator to W3C trace context and baggage, for libraries that read the globals. When
// WithErrorHandler set a handler, it also becomes the global error handler, which receives the SDK's
// errors that are not export errors. A tool calls SetGlobal at most once per process.
func (t *Telemetry) SetGlobal() {
	otel.SetTracerProvider(t.TracerProvider())
	otel.SetMeterProvider(t.MeterProvider())
	otel.SetLoggerProvider(t.LoggerProvider())
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}))

	if t != nil && t.errorHandler != nil {
		otel.SetErrorHandler(otel.ErrorHandlerFunc(t.errorHandler))
	}
}

// spanExporter sends the errors of ExportSpans to sink instead of the SDK, which would pass them to
// the global error handler.
type spanExporter struct {
	sdktrace.SpanExporter

	sink *exportErrors

	// timeout bounds each export when non-zero.
	timeout time.Duration
}

func (e spanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	ctx, cancel := withTimeout(ctx, e.timeout)
	defer cancel()

	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		e.sink.report("traces", err)
	}

	return nil
}

// metricExporter sends the errors of Export to sink instead of the SDK, which would pass them to the
// global error handler.
type metricExporter struct {
	sdkmetric.Exporter

	sink *exportErrors

	// timeout bounds each export when non-zero.
	timeout time.Duration
}

func (e metricExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	ctx, cancel := withTimeout(ctx, e.timeout)
	defer cancel()

	if err := e.Exporter.Export(ctx, rm); err != nil {
		e.sink.report("metrics", err)
	}

	return nil
}

// logExporter sends the errors of Export to sink instead of the SDK, which would pass them to the
// global error handler.
type logExporter struct {
	sdklog.Exporter

	sink *exportErrors

	// timeout bounds each export when non-zero.
	timeout time.Duration
}

func (e logExporter) Export(ctx context.Context, records []sdklog.Record) error {
	ctx, cancel := withTimeout(ctx, e.timeout)
	defer cancel()

	if err := e.Exporter.Export(ctx, records); err != nil {
		e.sink.report("logs", err)
	}

	return nil
}

// withTimeout returns ctx bounded by timeout, or ctx unchanged when timeout is zero.
func withTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout == 0 {
		return ctx, func() {}
	}

	return context.WithTimeout(ctx, timeout)
}

// exportErrors is where the exporter wrappers send export errors. Each goes, redacted, to handler, and
// also to the collected errors once collect has been called, so that Shutdown reports a final flush
// that fails.
type exportErrors struct {
	handler func(error)
	redact  *strings.Replacer

	mu         sync.Mutex
	collecting bool
	errs       []error
}

// report hands the error of exporting signal to the handler, and keeps it while collecting.
func (s *exportErrors) report(signal string, err error) {
	err = fmt.Errorf("telemetry: export %s: %w", signal, err)
	if s.redact != nil {
		err = exportError{msg: s.redact.Replace(err.Error()), err: err}
	}

	if s.handler != nil {
		s.handler(err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.collecting {
		s.errs = append(s.errs, err)
	}
}

// collect makes report keep every later error.
func (s *exportErrors) collect() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.collecting = true
}

// collected returns the errors kept since collect, joined.
func (s *exportErrors) collected() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return errors.Join(s.errs...)
}

// exportError is an export error whose text has its header values redacted. Unwrap returns the
// error unredacted, so errors.Is and errors.As see the exporter's error.
type exportError struct {
	msg string
	err error
}

func (e exportError) Error() string { return e.msg }

func (e exportError) Unwrap() error { return e.err }

// headerVariables are the environment variables the OTLP exporters read headers from.
func headerVariables() []string {
	return []string{
		"OTEL_EXPORTER_OTLP_HEADERS",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS",
		"OTEL_EXPORTER_OTLP_METRICS_HEADERS",
		"OTEL_EXPORTER_OTLP_LOGS_HEADERS",
	}
}

// newRedactor returns a Replacer of every non-empty value of headers and of the headers the
// environment sets with [REDACTED], or nil when there is none. An environment value is
// comma-separated key=value pairs whose values are URL-escaped; both the escaped and the unescaped
// form are redacted. Longer values are matched first, so a value that contains another is redacted
// whole.
func newRedactor(headers map[string]string) *strings.Replacer {
	values := make([]string, 0, len(headers))
	for _, v := range headers {
		values = append(values, v)
	}

	for _, name := range headerVariables() {
		for pair := range strings.SplitSeq(os.Getenv(name), ",") {
			_, v, ok := strings.Cut(pair, "=")
			if !ok {
				continue
			}

			v = strings.TrimSpace(v)
			values = append(values, v)

			if u, err := url.QueryUnescape(v); err == nil {
				values = append(values, u)
			}
		}
	}

	values = slices.DeleteFunc(values, func(v string) bool { return v == "" })
	if len(values) == 0 {
		return nil
	}

	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })

	oldnew := []string{}
	for _, v := range values {
		oldnew = append(oldnew, v, "[REDACTED]")
	}

	return strings.NewReplacer(oldnew...)
}
